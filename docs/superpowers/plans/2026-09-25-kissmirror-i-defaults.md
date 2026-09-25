# KissMirror Plan I — Built-in Repos Listed, `init`, `presets`, a Readable Dashboard Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A built-in repo exists on an instance only once its name is listed under `repos:`, so an upgrade never opens a new path to the internet on its own; with no configuration file the mirror still starts as a working demo (pypi and docker); `kissmirror presets` lists what the binary ships with the hosts to open in the firewall, `kissmirror init` writes a first file with every built-in repo on its own line; the dashboard stays readable with 3 repos or 25 (a summary table, idle repos folded, the built-in repos not listed shown with the line to add).

**Architecture:** The embedded defaults move the built-in repo definitions to a `catalogue:` key (each with a one-line `note:`) and keep under `repos:` only the demo set. At load, a user's `repos:` replaces the default map whole, and every listed name that is a catalogue entry is built from the entry with the user's fields merged over it; everything downstream still sees `Config.Repos`, now with `Builtin` and a `Disabled` list. `config.Catalogue()` is the one reader of the catalogue for the commands and the dashboard. The dashboard never queries the index, so a repo's last use travels as the others' figures do: `MAX(last_access)` in the aggregates query, `RepoFigures.LastUsed` in the workers' snapshot, `last_used`/`idle` in `/_status`.

**Tech Stack:** Go 1.26, standard library (`text/tabwriter`, `html/template`), `gopkg.in/yaml.v3` (node-level merge), `modernc.org/sqlite` as before. No new Go dependency.

**Spec:** `docs/superpowers/specs/2026-09-25-kissmirror-defaults-first-run-design.md`, with its §11 (the amendments the drafting and its reviews made, which win over the sections above them). It changes the step-1 spec's §5 (its §8 says how) and the OCI, npm and apt specs' "enabled by default" (each carries an "Amended by" note).

**How this plan was made:** as Plans B to G: the shared signatures were seeded in a scratch copy of main, two drafting agents wrote and tested the code in parallel (configuration and commands; index, workers and dashboard), the lanes were merged and run against the real clients of the quick matrix, reviewed whole by the strongest model with a live probe of the binary, fixed in one wave, re-reviewed, rebased onto main with Plan G (npm joins the catalogue), run again (unit, race on macOS and Linux, the quick matrix, the npm live test), verified task by task on a clean checkout of `7985ec3` (each task's tests fail before its code and pass after; the end state equals the draft), and only then assembled: every code block below is a tested file, byte for byte.

## Global Constraints

- Go `1.26`. Module path `github.com/jonhicks/kissmirror`. **No new dependency.**
- The binary builds with `CGO_ENABLED=0`; only the race-detector run sets `CGO_ENABLED=1`. `gofmt -l .` prints nothing; `go vet` is silent with and without `-tags e2e`, `live`, `crash`, `bench`.
- **A built-in repo exists only when listed** under `repos:` (a bare name takes the catalogue's definition, fields override it). The user's `repos:` replaces the default map whole; a null `repos:` keeps the demo set, `repos: {}` gives none. **No configuration switch enables every built-in repo**: `init --formats all` writes them out.
- `catalogue:` and `builtin_repos` in a user file fail with their own sentences, checked before the unknown-key check; `note:` exists only in catalogue entries.
- **The UI never edits the configuration.** The dashboard shows lines to add; nothing in it writes.
- **Nothing on the dashboard queries the index**: figures come from the aggregates worker's snapshot (dashboard package comment).
- `StatusVersion` stays `1`: `last_used` and `idle` are additions.
- `init` writes to stdout only and never writes a file; its output always loads with `serve`'s validation.
- Errors keep the key-name convention (`repos.<name>: …`). Comments say why, in full sentences, with spec references (`defaults first-run spec §x`); English; no em-dashes.
- Commit after every task with a conventional-commit message.
- **Code blocks introduced by ``Create `path`:`` or ``Replace `path`:`` are complete files.** Write them exactly as given; a replaced file is overwritten whole. `cmd/kissmirror/serve_cmd.go` is replaced twice: Task 2 gives an intermediate version (the start-up line), Task 5 the final one (the catalogue wired into the dashboard).

## Review Focus

The inputs a user will meet that are most likely to bite, each pinned by a test in the task that owns the code:

1. **A mistyped repo name** (`dokcer:`, `Docker:`, `dokcer: { enabled: false }`) or **a list where a map belongs** (`repos: [pypi, docker]`): a readable error naming the fix, never a silent accept or a decoder message. Task 2: `TestCatalogueHint`, `TestReposMustBeAMapping`, `TestValidationFailures`.
2. **An existing file after the upgrade**: a file without `repos:` gets the demo set only, a file with `builtin_repos` fails with the way out, and the start-up line names what is active. Task 2: `TestDemoSet`, `TestRemovedAndReservedKeys`, `TestServe`; Task 5: `TestServeWithoutAConfigurationFile`.
3. **`init`'s output pasted into a file**, for any selection including container registries without `docker`: it loads, with exactly the selection. Task 3: `TestEveryStarterLoads`.
4. **The dashboard's line to add on an instance with no oci repo on**: pasting what the page offers must give a file that loads. Task 5: `TestTheLineToAddNamesTheDefaultRepo`.
5. **The first week and the index rebuild**: nothing folds before a complete pass, a fresh install folds nothing for seven days, a repo gone from the configuration is never folded. Task 5: the idle cases of `status_test.go` and `overview_test.go`.

---

## File Structure

One line per file the plan creates or replaces (tests sit beside their code; the task number says where):

```
internal/index/queries_test.go                       (replaced) Task 1
internal/workers/aggregates_test.go                  (replaced) Task 1
internal/index/queries.go                            (replaced) Task 1
internal/workers/aggregates.go                       (replaced) Task 1
internal/config/catalogue_test.go                    Task 2
internal/config/load_test.go                         (replaced) Task 2
internal/config/merge_test.go                        (replaced) Task 2
internal/config/npm_test.go                          (replaced) Task 2
internal/config/oci_test.go                          (replaced) Task 2
internal/config/resolve_test.go                      (replaced) Task 2
internal/config/show_test.go                         (replaced) Task 2
cmd/kissmirror/client_config_cmd_test.go             (replaced) Task 2
cmd/kissmirror/config_cmd_test.go                    (replaced) Task 2
cmd/kissmirror/serve_cmd_test.go                     (replaced) Task 2
cmd/kissmirror/serve_npm_test.go                     (replaced) Task 2
cmd/kissmirror/serve_oci_test.go                     (replaced) Task 2
internal/config/catalogue.go                         Task 2
internal/config/config.go                            (replaced) Task 2
internal/config/raw.go                               (replaced) Task 2
internal/config/load.go                              (replaced) Task 2
internal/config/resolve.go                           (replaced) Task 2
internal/config/oci.go                               (replaced) Task 2
internal/config/show.go                              (replaced) Task 2
internal/config/defaults.yaml                        (replaced) Task 2
cmd/kissmirror/serve_cmd.go                          (replaced) Task 2 (intermediate)
test/e2e/instance_test.go                            (replaced) Task 2
test/crash/harness_test.go                           (replaced) Task 2
test/bench/loadgen/integration_test.go               (replaced) Task 2
test/bench/local.sh                                  (replaced) Task 2
test/live/live_test.go                               (replaced) Task 2
test/live/npm_test.go                                (replaced) Task 2
bench/scaleway/run.sh                                (replaced) Task 2
demo/kissmirror.yaml                                 (replaced) Task 2
demo/runner/preflight.go                             (replaced) Task 2
contrib/docker/Dockerfile                            (replaced) Task 2
contrib/systemd/kissmirror.service                   (replaced) Task 2
internal/config/starter_test.go                      Task 3
cmd/kissmirror/golden_test.go                        Task 3
cmd/kissmirror/init_cmd_test.go                      Task 3
cmd/kissmirror/testdata/init.golden                  Task 3
internal/config/starter.go                           Task 3
cmd/kissmirror/init_cmd.go                           Task 3
cmd/kissmirror/presets_cmd_test.go                   Task 4
cmd/kissmirror/testdata/presets.golden               Task 4
cmd/kissmirror/presets_cmd.go                        Task 4
internal/dashboard/status_test.go                    (replaced) Task 5
internal/dashboard/overview_test.go                  Task 5
internal/dashboard/style_test.go                     (replaced) Task 5
cmd/kissmirror/serve_defaults_test.go                Task 5
internal/dashboard/status.go                         (replaced) Task 5
internal/dashboard/page.go                           (replaced) Task 5
internal/dashboard/page.tmpl                         (replaced) Task 5
internal/dashboard/style.go                          (replaced) Task 5
cmd/kissmirror/serve_cmd.go                          (replaced) Task 5
```

---

### Task 1: A repo's last use in the index and the workers' snapshot

The dashboard folds idle repos (spec §5.2) and shows when each was last used (§5.1), but it never queries the index: every figure comes from the aggregates worker's snapshot. So the last use travels the way the sizes do. The aggregates query gains `MAX(last_access)` per repo, and `RepoFigures` gains `LastUsed`, filled on a good pass, carried over on a failed one, and zero while the index rebuilds, like the other figures.

**Files:**
- Replace: `internal/index/queries.go`
- Replace: `internal/workers/aggregates.go`
- Test: `internal/index/queries_test.go`
- Test: `internal/workers/aggregates_test.go`

**Interfaces:**
- Consumes: nothing new.
- Produces: `index.Aggregate.LastAccess time.Time` (UTC, from `MAX(last_access)`), `workers.RepoFigures.LastUsed time.Time` (zero while rebuilding). Task 5 reads `LastUsed` through `dashboard.RepoFigures`.

- [ ] **Step 1: Write the failing tests**

Replace `internal/index/queries_test.go`:

```go
package index

import (
	"reflect"
	"testing"
	"time"
)

// seed fills an index with two repos. The access times are t0 plus the
// given number of hours.
func seed(t *testing.T) *Index {
	t.Helper()
	ix := newIndex(t)
	at := func(h int) time.Time { return t0.Add(time.Duration(h) * time.Hour) }
	mustUpsert(t, ix,
		row("pypi", "pypi.org", "simple/requests/page", "page", "requests", 100, at(5)),
		row("pypi", "pypi.org", "files/requests/requests-2.0.whl", "file", "requests", 1000, at(1)),
		row("pypi", "pypi.org", "files/requests/requests-2.1.whl", "file", "requests", 2000, at(3)),
		row("pypi", "internal", "files/acme-lib/acme_lib-1.0.whl", "file", "acme-lib", 300, at(2)),
		row("tools", "up", "dist/Node-v20.tar.gz", "raw", "", 50000, at(4)),
	)
	if err := ix.ApplyAccess([]Access{
		{Repo: "pypi", Upstream: "pypi.org", Key: "files/requests/requests-2.0.whl", At: at(1), Hits: 4},
		{Repo: "pypi", Upstream: "pypi.org", Key: "files/requests/requests-2.1.whl", At: at(3), Hits: 6},
		{Repo: "pypi", Upstream: "internal", Key: "files/acme-lib/acme_lib-1.0.whl", At: at(2), Hits: 3},
		{Repo: "pypi", Upstream: "pypi.org", Key: "simple/requests/page", At: at(5), Hits: 50},
	}); err != nil {
		t.Fatal(err)
	}
	return ix
}

func keysOf(rows []Row) []string {
	keys := make([]string, len(rows))
	for i, r := range rows {
		keys[i] = r.Key
	}
	return keys
}

// Cleanup rule 1 works per repo, because unused_days is a per-repo setting.
func TestUnusedAndLRU(t *testing.T) {
	ix := seed(t)
	unused, err := ix.Unused("pypi", t0.Add(150*time.Minute), 10)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"files/requests/requests-2.0.whl", "files/acme-lib/acme_lib-1.0.whl"}
	if got := keysOf(unused); !reflect.DeepEqual(got, want) {
		t.Errorf("Unused = %v, want %v", got, want)
	}
	if one, _ := ix.Unused("pypi", t0.Add(150*time.Minute), 1); len(one) != 1 {
		t.Errorf("limit: %v", keysOf(one))
	}
	// The other repo has one row, older than every pypi row.
	other, err := ix.Unused("tools", t0.Add(5*time.Hour), 10)
	if err != nil || !reflect.DeepEqual(keysOf(other), []string{"dist/Node-v20.tar.gz"}) {
		t.Errorf("tools: %v, %v", keysOf(other), err)
	}
	if none, _ := ix.Unused("nope", t0.Add(100*time.Hour), 10); len(none) != 0 {
		t.Errorf("an unknown repo: %v", keysOf(none))
	}
	lru, err := ix.LRU(3)
	if err != nil {
		t.Fatal(err)
	}
	want = []string{"files/requests/requests-2.0.whl", "files/acme-lib/acme_lib-1.0.whl", "files/requests/requests-2.1.whl"}
	if got := keysOf(lru); !reflect.DeepEqual(got, want) {
		t.Errorf("LRU = %v, want %v", got, want)
	}
}

func TestTotalsAndAggregates(t *testing.T) {
	ix := seed(t)
	total, err := ix.TotalSize()
	if err != nil || total != 53400 {
		t.Fatalf("TotalSize = %d, %v", total, err)
	}
	got, err := ix.Aggregates()
	if err != nil {
		t.Fatal(err)
	}
	// LastAccess is the latest read of any object of the repo: the page
	// read at t0+5h for pypi, the one row's t0+4h for tools.
	want := []Aggregate{
		{Repo: "pypi", Bytes: 3400, Objects: 4, Packages: 2, LastAccess: t0.Add(5 * time.Hour)},
		{Repo: "tools", Bytes: 50000, Objects: 1, Packages: 0, LastAccess: t0.Add(4 * time.Hour)},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Aggregates = %+v", got)
	}
	empty := newIndex(t)
	if total, err := empty.TotalSize(); err != nil || total != 0 {
		t.Errorf("empty TotalSize = %d, %v", total, err)
	}
}

func TestNames(t *testing.T) {
	ix := seed(t)
	names, err := ix.Names("pypi")
	if err != nil || !reflect.DeepEqual(names, []string{"acme-lib", "requests"}) {
		t.Fatalf("Names = %v, %v", names, err)
	}
	if names, _ := ix.Names("tools"); len(names) != 0 {
		t.Errorf("raw has no names: %v", names)
	}
}

func TestList(t *testing.T) {
	ix := seed(t)
	all, err := ix.List("pypi", "", "", 0)
	if err != nil || len(all) != 4 {
		t.Fatalf("all: %v, %v", keysOf(all), err)
	}
	if all[0].Upstream != "internal" {
		t.Errorf("rows are ordered by upstream, then key: %+v", all[0])
	}
	wheels, _ := ix.List("pypi", "pypi.org", "files/*.whl", 0)
	want := []string{"files/requests/requests-2.0.whl", "files/requests/requests-2.1.whl"}
	if got := keysOf(wheels); !reflect.DeepEqual(got, want) {
		t.Errorf("List = %v, want %v", got, want)
	}
	if one, _ := ix.List("pypi", "", "files/*", 1); len(one) != 1 {
		t.Errorf("limit: %v", keysOf(one))
	}
	if none, _ := ix.List("nope", "", "", 0); len(none) != 0 {
		t.Errorf("unknown repo: %v", keysOf(none))
	}
}

func TestSearch(t *testing.T) {
	ix := seed(t)
	found, err := ix.Search("node-V20", 10)
	if err != nil || len(found) != 1 || found[0].Repo != "tools" {
		t.Fatalf("by key, any case: %v, %v", keysOf(found), err)
	}
	found, _ = ix.Search("acme-lib", 10)
	if len(found) != 1 || found[0].Key != "files/acme-lib/acme_lib-1.0.whl" {
		t.Errorf("by name: %v", keysOf(found))
	}
	if found, _ := ix.Search("requests", 2); len(found) != 2 {
		t.Errorf("limit: %v", keysOf(found))
	}
	if found, _ := ix.Search("100%_nothing", 10); len(found) != 0 {
		t.Errorf("no wildcard characters: %v", keysOf(found))
	}
}

func TestTopPackages(t *testing.T) {
	ix := seed(t)
	top, err := ix.TopPackages("pypi", 10)
	if err != nil {
		t.Fatal(err)
	}
	// Page hits do not count: a download is a file.
	want := []NameHits{{Name: "requests", Hits: 10}, {Name: "acme-lib", Hits: 3}}
	if !reflect.DeepEqual(top, want) {
		t.Fatalf("TopPackages = %+v", top)
	}
	if one, _ := ix.TopPackages("pypi", 1); len(one) != 1 {
		t.Errorf("limit: %+v", one)
	}
}

// TestPageWalksEveryRowOnce is the paging the reconcile worker needs: a scan
// that writes cannot hold a cursor open, so it asks for the rows after the
// last one it saw.
func TestPageWalksEveryRowOnce(t *testing.T) {
	ix := seed(t)
	var seen []string
	var after Row
	for {
		rows, err := ix.Page(after, 2)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) == 0 {
			break
		}
		if len(rows) > 2 {
			t.Fatalf("a page of %d rows, want at most 2", len(rows))
		}
		for _, r := range rows {
			seen = append(seen, r.Repo+"/"+r.Upstream+"/"+r.Key)
		}
		after = rows[len(rows)-1]
	}
	want := []string{
		"pypi/internal/files/acme-lib/acme_lib-1.0.whl",
		"pypi/pypi.org/files/requests/requests-2.0.whl",
		"pypi/pypi.org/files/requests/requests-2.1.whl",
		"pypi/pypi.org/simple/requests/page",
		"tools/up/dist/Node-v20.tar.gz",
	}
	if !reflect.DeepEqual(seen, want) {
		t.Errorf("paging saw\n%v\nwant\n%v", seen, want)
	}
}

// TestPageWithoutALimitReadsEverything covers the call the admin API and the
// tests make when they want the whole table.
func TestPageWithoutALimitReadsEverything(t *testing.T) {
	ix := seed(t)
	rows, err := ix.Page(Row{}, 0)
	if err != nil || len(rows) != 5 {
		t.Fatalf("%d rows, %v", len(rows), err)
	}
}
```

Replace `internal/workers/aggregates_test.go`:

```go
package workers

import (
	"errors"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/metrics"
	"github.com/jonhicks/kissmirror/internal/store"
)

// named commits an object that carries a package name, which is what the top
// packages and the package count are built from.
func (g *rig) named(key, name string, size int, hits int64) store.ID {
	g.t.Helper()
	id := g.put("tools", "up", key, size)
	row := index.Row{
		Repo: id.Repo, Upstream: id.Upstream, Key: id.Key, Kind: string(store.KindFile),
		Name: name, Size: int64(size), SHA256: "", FetchedAt: base, LastAccess: base,
	}
	if err := g.ix.Upsert(row); err != nil {
		g.t.Fatal(err)
	}
	if hits > 0 {
		g.touch(id, base)
		if hits > 1 {
			for i := int64(1); i < hits; i++ {
				g.touch(id, base)
			}
		}
	}
	return id
}

func TestRefreshAggregatesFillsTheSnapshotAndTheGauges(t *testing.T) {
	g := newRig(t)
	g.cfg.Cleanup.MaxSize = 1 << 20
	g.put("tools", "up", "a.txt", 100)
	g.put("tools", "up", "b.txt", 200)
	g.index(base)
	// The rebuild wrote the rows from the sidecars, which carry no package
	// name for a raw repo; these two rows name their package.
	g.named("pkg-1.whl", "pkg", 300, 3)
	g.named("pkg-2.whl", "pkg", 400, 1)
	g.named("other.whl", "other", 50, 2)

	g.tallies.Add("tools", metrics.Counts{ClientRequests: 6, Hits: 4})
	w := g.start()
	if err := w.FlushStats(); err != nil {
		t.Fatal(err)
	}
	if err := w.RefreshAggregates(ctx); err != nil {
		t.Fatal(err)
	}

	snap := w.Snapshot()
	if !snap.IndexReady {
		t.Fatal("the index describes the store: the snapshot must say so")
	}
	if len(snap.Repos) != 1 || snap.Repos[0].Repo != "tools" {
		t.Fatalf("repos = %+v", snap.Repos)
	}
	r := snap.Repos[0]
	if r.Bytes != 1050 || r.Objects != 5 || r.Packages != 2 {
		t.Errorf("bytes %d, objects %d, packages %d; want 1050, 5, 2", r.Bytes, r.Objects, r.Packages)
	}
	if snap.Bytes != 1050 || snap.MaxBytes != 1<<20 {
		t.Errorf("total bytes %d, max %d", snap.Bytes, snap.MaxBytes)
	}
	if snap.Disk.TotalBytes == 0 {
		t.Error("the snapshot carries no disk usage")
	}
	if len(r.Top) != 2 || r.Top[0].Name != "pkg" || r.Top[0].Hits != 4 || r.Top[1].Name != "other" {
		t.Errorf("top packages = %+v", r.Top)
	}
	if len(r.Hourly) != windowHours {
		t.Fatalf("the series has %d points, want %d", len(r.Hourly), windowHours)
	}
	last := r.Hourly[len(r.Hourly)-1]
	if last.Hour != index.HourOf(base) || last.Counters.ClientRequests != 6 {
		t.Errorf("the last point is %+v", last)
	}
	if r.Window.ClientRequests != 6 || r.Window.Hits != 4 {
		t.Errorf("the 24-hour window is %+v", r.Window)
	}
	if r.Totals.ClientRequests != 6 {
		t.Errorf("the all-time row is %+v", r.Totals)
	}

	if v := g.metric(`kissmirror_store_bytes{repo="tools"}`); v != "1050" {
		t.Errorf("kissmirror_store_bytes = %q", v)
	}
	if v := g.metric(`kissmirror_store_objects{repo="tools"}`); v != "5" {
		t.Errorf("kissmirror_store_objects = %q", v)
	}
	if v := g.metric(`kissmirror_store_packages{repo="tools"}`); v != "2" {
		t.Errorf("kissmirror_store_packages = %q", v)
	}
	if v := g.metric("kissmirror_store_max_bytes"); v != "1.048576e+06" {
		t.Errorf("kissmirror_store_max_bytes = %q", v)
	}
}

func TestRefreshAggregatesLeavesTheFiguresAloneWhileTheIndexRebuilds(t *testing.T) {
	g := newRig(t)
	g.put("tools", "up", "a.txt", 100)
	g.index(base)
	w := g.start()
	if err := w.RefreshAggregates(ctx); err != nil {
		t.Fatal(err)
	}

	// Reset is what an offline rebuild does: the rows go and the index says
	// it no longer describes the store.
	if err := g.ix.Index.Reset(); err != nil {
		t.Fatal(err)
	}
	if err := w.RefreshAggregates(ctx); err != nil {
		t.Fatal(err)
	}
	snap := w.Snapshot()
	if snap.IndexReady {
		t.Error("the index is rebuilding: the snapshot must say so")
	}
	if len(snap.Repos) != 1 || snap.Repos[0].Bytes != 0 {
		t.Errorf("repos = %+v: an index that knows nothing reports nothing", snap.Repos)
	}
	if v := g.metric(`kissmirror_store_bytes{repo="tools"}`); v != "100" {
		t.Errorf("kissmirror_store_bytes = %q, want the last figures known (100)", v)
	}
}

func TestRefreshAggregatesShowsARepoThatIsNoLongerConfigured(t *testing.T) {
	g := newRig(t)
	g.put("tools", "up", "a.txt", 100)
	g.put("gone", "up", "b.txt", 200)
	g.index(base)
	w := g.start()
	if err := w.RefreshAggregates(ctx); err != nil {
		t.Fatal(err)
	}
	snap := w.Snapshot()
	if len(snap.Repos) != 2 {
		t.Fatalf("repos = %+v", snap.Repos)
	}
	if snap.Repos[0].Repo != "tools" || !snap.Repos[0].Configured {
		t.Errorf("the configured repo comes first: %+v", snap.Repos[0])
	}
	if snap.Repos[1].Repo != "gone" || snap.Repos[1].Configured || snap.Repos[1].Bytes != 200 {
		t.Errorf("the orphan repo is %+v", snap.Repos[1])
	}
}

func TestSnapshotIsNeverNil(t *testing.T) {
	g := newRig(t)
	w := g.start()
	if snap := w.Snapshot(); snap == nil || snap.IndexReady {
		t.Fatalf("before the first pass the snapshot must be empty and not ready: %+v", snap)
	}
	var s Snapshotter = w
	if s.Snapshot() == nil {
		t.Fatal("Snapshotter returned nil")
	}
}

func TestTheSnapshotCarriesEveryConfiguredRepoFromTheStart(t *testing.T) {
	g := newRig(t)
	g.cfg.Repos = append(g.cfg.Repos, &config.Repo{
		Name: "empty", Format: config.FormatRaw, UnusedDays: 90,
		Upstreams: []*config.Upstream{{Name: "up", URL: "http://upstream.invalid/", TTL: config.TTL{D: time.Hour}, MaxDownloads: 1}},
	})
	g.index(base)
	w := g.start()
	if err := w.RefreshAggregates(ctx); err != nil {
		t.Fatal(err)
	}
	if got := len(w.Snapshot().Repos); got != 2 {
		t.Fatalf("the snapshot holds %d repos, want one per configured repo", got)
	}
	if v := g.metric(`kissmirror_store_bytes{repo="empty"}`); v != "0" {
		t.Errorf("a repo with nothing in it must still have its series: %q", v)
	}
}

// countingTop counts the GROUP BY the ten most downloaded packages costs, and
// can fail it on demand.
type countingTop struct {
	Index
	calls atomic.Int64
	fail  atomic.Bool
}

func (c *countingTop) TopPackages(repo string, n int) ([]index.NameHits, error) {
	c.calls.Add(1)
	if c.fail.Load() {
		return nil, errors.New("test: the index is busy")
	}
	return c.Index.TopPackages(repo, n)
}

// LastUsed is the latest read of any object of the repo, as the index has it:
// the dashboard folds a repo nobody has read for a week (defaults first-run
// spec §5.2).
// It follows the other figures: zero while the index knows nothing, carried
// over by a pass whose query failed.
func TestRefreshAggregatesCarriesTheLastUse(t *testing.T) {
	g := newRig(t)
	a := g.put("tools", "up", "a.txt", 100)
	g.put("tools", "up", "b.txt", 200)
	g.index(base)
	g.touch(a, base.Add(3*time.Hour))
	failing := &failingAggregates{Index: g.ix}
	g.deps.Index = failing
	w := g.start()
	if err := w.RefreshAggregates(ctx); err != nil {
		t.Fatal(err)
	}
	if got := FiguresOf(w.Snapshot(), "tools").LastUsed; !got.Equal(base.Add(3 * time.Hour)) {
		t.Errorf("last used = %v, want the latest read, %v", got, base.Add(3*time.Hour))
	}

	failing.fail.Store(true)
	if err := w.RefreshAggregates(ctx); err == nil {
		t.Fatal("a pass that could not read the index must say so")
	}
	if got := FiguresOf(w.Snapshot(), "tools").LastUsed; !got.Equal(base.Add(3 * time.Hour)) {
		t.Errorf("last used = %v after a failed query, want the last one known", got)
	}

	failing.fail.Store(false)
	if err := g.ix.Index.Reset(); err != nil {
		t.Fatal(err)
	}
	if err := w.RefreshAggregates(ctx); err != nil {
		t.Fatal(err)
	}
	if got := FiguresOf(w.Snapshot(), "tools").LastUsed; !got.IsZero() {
		t.Errorf("last used = %v while the index rebuilds, want zero: it is not known", got)
	}
}

// failingAggregates is an index that is ready and whose full scan fails: a
// busy SQLite, or one closing under a shutdown.
type failingAggregates struct {
	Index
	fail atomic.Bool
}

func (f *failingAggregates) Aggregates() ([]index.Aggregate, error) {
	if f.fail.Load() {
		return nil, errors.New("test: the index is busy")
	}
	return f.Index.Aggregates()
}

// A scan that failed must not be read as an empty store: the last figures
// known stay in the snapshot and on the gauges, or every graph gets a cliff
// and the dashboard says "index ready, store empty" for thirty seconds.
func TestATransientAggregatesFailureKeepsTheFigures(t *testing.T) {
	g := newRig(t)
	g.put("tools", "up", "a.txt", 100)
	g.index(base)
	failing := &failingAggregates{Index: g.ix}
	g.deps.Index = failing
	w := g.start()
	if err := w.RefreshAggregates(ctx); err != nil {
		t.Fatal(err)
	}

	failing.fail.Store(true)
	if err := w.RefreshAggregates(ctx); err == nil {
		t.Fatal("a pass that could not read the index must say so")
	}
	snap := w.Snapshot()
	if !snap.IndexReady {
		t.Error("the index is ready; only the query failed")
	}
	if len(snap.Repos) != 1 || snap.Repos[0].Bytes != 100 || snap.Bytes != 100 {
		t.Errorf("repos = %+v, total %d: the last figures known are kept", snap.Repos, snap.Bytes)
	}
	if v := g.metric(`kissmirror_store_bytes{repo="tools"}`); v != "100" {
		t.Errorf("kissmirror_store_bytes = %q, want the last figures known (100)", v)
	}
}

// A TopPackages that failed must not empty the list for the next five
// minutes: the clock only advances when every repo answered.
func TestTheTopPackagesClockWaitsForASuccessfulQuery(t *testing.T) {
	g := newRig(t)
	g.index(base)
	g.named("pkg-1.whl", "pkg", 300, 3)
	counting := &countingTop{Index: g.ix}
	g.deps.Index = counting
	w := g.start()
	top := w.Snapshot().Repos[0].Top
	if len(top) == 0 {
		t.Fatal("the first pass published no top packages")
	}

	counting.fail.Store(true)
	g.clock.advance(topPeriod)
	if err := w.RefreshAggregates(ctx); err == nil {
		t.Fatal("a pass whose query failed must say so")
	}
	if got := w.Snapshot().Repos[0].Top; len(got) != len(top) || got[0] != top[0] {
		t.Errorf("top = %+v, want the list carried over rather than emptied", got)
	}

	// The next pass asks again at once, instead of waiting out the period.
	counting.fail.Store(false)
	before := counting.calls.Load()
	if err := w.RefreshAggregates(ctx); err != nil {
		t.Fatal(err)
	}
	if counting.calls.Load() != before+1 {
		t.Error("the refresh clock advanced on a query that failed")
	}
}

// Spec §11.3 lists orphan repos among the ring's events: a repo that left the
// configuration still takes room, and the operator hears about it once.
func TestAnOrphanRepoIsAnnouncedOnce(t *testing.T) {
	g := newRig(t)
	g.put("tools", "up", "a.txt", 100)
	g.put("gone", "up", "b.txt", 200)
	g.index(base)
	w := g.start()
	if err := w.RefreshAggregates(ctx); err != nil {
		t.Fatal(err)
	}
	if n := g.eventsAbout(`repo "gone" is no longer configured`); n != 1 {
		t.Fatalf("%d events about the orphan repo, want one for the whole process", n)
	}
	if n := g.eventsAbout(`repo "tools"`); n != 0 {
		t.Errorf("%d events about a configured repo", n)
	}
}

// TestTheTopPackagesAreNotQueriedEveryPass: TopPackages is a GROUP BY over a
// repo's whole table and the pass runs every thirty seconds — seconds of
// SQLite at ten million rows. The list changes by the hour, so it is carried
// over between passes and refreshed every few minutes; the figures that must
// be fresh are queried every time.
func TestTheTopPackagesAreNotQueriedEveryPass(t *testing.T) {
	g := newRig(t)
	g.index(base)
	g.named("pkg-1.whl", "pkg", 300, 3)
	counting := &countingTop{Index: g.ix}
	g.deps.Index = counting
	w := g.start() // the first pass runs at start and must query

	if n := counting.calls.Load(); n != 1 {
		t.Fatalf("%d queries after the first pass, want 1", n)
	}
	top := w.Snapshot().Repos[0].Top
	if len(top) == 0 {
		t.Fatal("the first pass published no top packages")
	}

	g.clock.advance(aggregatesEvery)
	if err := w.RefreshAggregates(ctx); err != nil {
		t.Fatal(err)
	}
	if n := counting.calls.Load(); n != 1 {
		t.Errorf("%d queries a pass later, want the list to be carried over", n)
	}
	if got := w.Snapshot().Repos[0].Top; len(got) != len(top) || got[0] != top[0] {
		t.Errorf("the carried-over list = %+v, want %+v", got, top)
	}

	g.clock.advance(topPeriod)
	if err := w.RefreshAggregates(ctx); err != nil {
		t.Fatal(err)
	}
	if n := counting.calls.Load(); n != 2 {
		t.Errorf("%d queries after the refresh period, want 2", n)
	}
}

// manifestRow indexes a manifest with the platform its index named, the way
// a fill of the oci format records it (OCI spec §8).
func (g *rig) manifestRow(key, platform string) {
	g.t.Helper()
	row := index.Row{
		Repo: "tools", Upstream: "up", Key: key, Kind: string(store.KindManifest), Name: "library/nginx",
		Size: 500, SHA256: "", FetchedAt: base, LastAccess: base, Platform: platform,
	}
	if err := g.ix.Upsert(row); err != nil {
		g.t.Fatal(err)
	}
}

// A layer two upstreams serve is stored once: the repo's figure counts it per
// reference, the store total once, and the difference is the dedup gauge
// (OCI spec §6.1, §9).
func TestRefreshAggregatesCountsABlobOnceInTheStoreTotal(t *testing.T) {
	g := newRig(t)
	g.put("tools", "up", "a.txt", 100)
	layer := strings.Repeat("l", 1000)
	g.putBlob("tools", "up", layer)
	g.putBlob("tools", "mirror", layer)
	g.index(base)
	g.manifestRow("manifests/library/nginx/-/sha256/"+strings.Repeat("01", 32), "linux/amd64")
	g.manifestRow("manifests/library/nginx/-/sha256/"+strings.Repeat("02", 32), "linux/arm64/v8")
	g.manifestRow("manifests/library/redis/-/sha256/"+strings.Repeat("03", 32), "linux/amd64")
	g.manifestRow("manifests/library/nginx/-/sha256/"+strings.Repeat("04", 32), "")
	w := g.start()
	if err := w.RefreshAggregates(ctx); err != nil {
		t.Fatal(err)
	}

	snap := w.Snapshot()
	r := snap.Repos[0]
	if r.Bytes != 100+2*1000+4*500 {
		t.Errorf("repo bytes = %d: each reference counts in its repo", r.Bytes)
	}
	if snap.Bytes != 100+1000+4*500 {
		t.Errorf("store bytes = %d: a blob counts once in the store total", snap.Bytes)
	}
	if want := (index.BlobFigures{Blobs: 1, Bytes: 1000, References: 2, SavedBytes: 1000}); snap.Blobs != want {
		t.Errorf("blob figures = %+v, want %+v", snap.Blobs, want)
	}
	if want := map[string]int64{"linux/amd64": 2, "linux/arm64/v8": 1}; !reflect.DeepEqual(r.Platforms, want) {
		t.Errorf("platforms = %v, want %v", r.Platforms, want)
	}
	if v := g.metric("kissmirror_blob_dedup_saved_bytes"); v != "1000" {
		t.Errorf("kissmirror_blob_dedup_saved_bytes = %q, want 1000", v)
	}
}

// failingBlobs is an index whose blob query fails, which is how a busy SQLite
// looks to the pass.
type failingBlobs struct {
	Index
	fail atomic.Bool
}

func (f *failingBlobs) BlobFigures() (index.BlobFigures, error) {
	if f.fail.Load() {
		return index.BlobFigures{}, errors.New("test: the index is busy")
	}
	return f.Index.BlobFigures()
}

// Like every store figure, the dedup gauge is never dropped to zero by a pass
// that could not read the index: the last figures known are carried over, in
// the snapshot and on the gauge, and the store total keeps subtracting them.
func TestTheDedupFiguresAreCarriedOverWhenTheQueryFails(t *testing.T) {
	g := newRig(t)
	layer := strings.Repeat("l", 1000)
	g.putBlob("tools", "up", layer)
	g.putBlob("tools", "mirror", layer)
	g.index(base)
	failing := &failingBlobs{Index: g.ix}
	g.deps.Index = failing
	w := g.start()
	if err := w.RefreshAggregates(ctx); err != nil {
		t.Fatal(err)
	}

	failing.fail.Store(true)
	if err := w.RefreshAggregates(ctx); err == nil {
		t.Fatal("a pass whose query failed must say so")
	}
	snap := w.Snapshot()
	if snap.Blobs.SavedBytes != 1000 || snap.Bytes != 1000 {
		t.Errorf("blobs %+v, store bytes %d: the last dedup figures known are kept", snap.Blobs, snap.Bytes)
	}
	if v := g.metric("kissmirror_blob_dedup_saved_bytes"); v != "1000" {
		t.Errorf("kissmirror_blob_dedup_saved_bytes = %q, want the last figure known", v)
	}
}

// The platforms are a GROUP BY over a repo's manifests, and they change as
// slowly as the top packages: they are refreshed on the same period and
// carried over in between.
func TestThePlatformsAreRefreshedWithTheTopPackages(t *testing.T) {
	g := newRig(t)
	g.index(base)
	g.manifestRow("manifests/library/nginx/-/sha256/"+strings.Repeat("01", 32), "linux/amd64")
	w := g.start()
	if got := w.Snapshot().Repos[0].Platforms; got["linux/amd64"] != 1 {
		t.Fatalf("the first pass published %v", got)
	}

	g.manifestRow("manifests/library/nginx/-/sha256/"+strings.Repeat("02", 32), "linux/arm64/v8")
	g.clock.advance(aggregatesEvery)
	if err := w.RefreshAggregates(ctx); err != nil {
		t.Fatal(err)
	}
	if got := w.Snapshot().Repos[0].Platforms; len(got) != 1 {
		t.Errorf("platforms = %v a pass later, want the list carried over", got)
	}
	g.clock.advance(topPeriod)
	if err := w.RefreshAggregates(ctx); err != nil {
		t.Fatal(err)
	}
	if got := w.Snapshot().Repos[0].Platforms; got["linux/arm64/v8"] != 1 {
		t.Errorf("platforms = %v after the refresh period", got)
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./internal/index/ ./internal/workers/`
Expected: build failures: `unknown field LastAccess in struct literal of type Aggregate` (index) and `RepoFigures has no field or method LastUsed` (workers).

- [ ] **Step 3: Write the implementation**

Replace `internal/index/queries.go`:

```go
package index

import (
	"fmt"
	"time"

	"github.com/jonhicks/kissmirror/internal/glob"
)

// sqlLimit turns "no limit" into what SQLite understands.
func sqlLimit(limit int) int {
	if limit <= 0 {
		return -1
	}
	return limit
}

// Unused returns the rows of one repo last read before the given time,
// oldest first. It takes a repo because unused_days is a per-repo setting
// (cleanup rule 1, spec §10).
func (ix *Index) Unused(repo string, before time.Time, limit int) ([]Row, error) {
	return ix.queryRows(`SELECT `+rowColumns+` FROM objects WHERE repo = ? AND last_access < ?
		ORDER BY last_access, upstream, key LIMIT ?`, repo, before.Unix(), sqlLimit(limit))
}

// LRU returns the least recently read rows (cleanup rules 2 and 3).
func (ix *Index) LRU(limit int) ([]Row, error) {
	return ix.queryRows(`SELECT `+rowColumns+` FROM objects
		ORDER BY last_access, repo, upstream, key LIMIT ?`, sqlLimit(limit))
}

// Page returns up to limit rows ordered by repo, upstream and key, starting
// after the one given (a zero Row starts at the beginning). It is how a long
// scan that writes walks the table: Each holds a read transaction open for
// its whole life, so every write made under it stays in the WAL, which
// cannot be checkpointed until the cursor closes. Reconcile reads a page,
// closes the cursor, writes, and asks for the next page from its last row.
//
// The comparison is spelled out rather than written as a row value, so that
// it does not depend on the SQLite version underneath.
func (ix *Index) Page(after Row, limit int) ([]Row, error) {
	return ix.queryRows(`SELECT `+rowColumns+` FROM objects
		WHERE repo > ? OR (repo = ? AND (upstream > ? OR (upstream = ? AND key > ?)))
		ORDER BY repo, upstream, key LIMIT ?`,
		after.Repo, after.Repo, after.Upstream, after.Upstream, after.Key, sqlLimit(limit))
}

// TotalSize returns the bytes the store holds: every object, and every blob
// once however many references it has (OCI spec §6.1). It is what max_size
// is held against, and a layer shared by ten repos takes its room once.
func (ix *Index) TotalSize() (int64, error) {
	var n int64
	err := ix.r.QueryRow(`SELECT
		(SELECT COALESCE(SUM(size), 0) FROM objects WHERE kind != 'blob') +
		(SELECT COALESCE(SUM(size), 0) FROM (SELECT MAX(size) AS size FROM objects WHERE kind = 'blob' GROUP BY key))`).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("index: %w", err)
	}
	return n, nil
}

// Aggregate is the store figures of one repo. LastAccess is the latest
// read of any of its objects: the dashboard folds a repo nobody has used for
// a week (defaults first-run spec §5.2).
type Aggregate struct {
	Repo                     string
	Bytes, Objects, Packages int64
	LastAccess               time.Time
}

// Aggregates returns the figures of every repo that has objects, sorted by
// repo. Packages counts the distinct non-empty names. A blob counts once per
// reference here, in the repo of each (OCI spec §6.1): it is what that repo
// would hold on its own, and the sum over repos is therefore more than the
// store total by BlobFigures.SavedBytes.
func (ix *Index) Aggregates() ([]Aggregate, error) {
	rows, err := ix.r.Query(`SELECT repo, COALESCE(SUM(size), 0), COUNT(*), COUNT(DISTINCT NULLIF(name, '')), MAX(last_access)
		FROM objects GROUP BY repo ORDER BY repo`)
	if err != nil {
		return nil, fmt.Errorf("index: %w", err)
	}
	defer rows.Close()
	var out []Aggregate
	for rows.Next() {
		var a Aggregate
		var accessed int64
		if err := rows.Scan(&a.Repo, &a.Bytes, &a.Objects, &a.Packages, &accessed); err != nil {
			return nil, fmt.Errorf("index: %w", err)
		}
		a.LastAccess = time.Unix(accessed, 0).UTC()
		out = append(out, a)
	}
	return out, rows.Err()
}

// Names returns the package names present in a repo, sorted. It backs the
// root of the simple index (spec §8.2).
func (ix *Index) Names(repo string) ([]string, error) {
	rows, err := ix.r.Query(`SELECT DISTINCT name FROM objects WHERE repo = ? AND name != '' ORDER BY name`, repo)
	if err != nil {
		return nil, fmt.Errorf("index: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, fmt.Errorf("index: %w", err)
		}
		out = append(out, name)
	}
	return out, rows.Err()
}

// List returns the rows of a repo whose key matches the glob, ordered by
// upstream and key. An empty upstream means all of them, an empty pattern
// matches everything, and limit <= 0 means no limit. The glob is applied
// here rather than in SQL, because SQLite's GLOB has more wildcards.
func (ix *Index) List(repo, upstream, pattern string, limit int) ([]Row, error) {
	rows, err := ix.r.Query(`SELECT `+rowColumns+` FROM objects
		WHERE repo = ? AND (? = '' OR upstream = ?) ORDER BY upstream, key`, repo, upstream, upstream)
	if err != nil {
		return nil, fmt.Errorf("index: %w", err)
	}
	defer rows.Close()
	var out []Row
	for rows.Next() {
		r, err := scanRow(rows)
		if err != nil {
			return nil, fmt.Errorf("index: %w", err)
		}
		if pattern != "" && !glob.Match(pattern, r.Key) {
			continue
		}
		out = append(out, r)
		if limit > 0 && len(out) == limit {
			break
		}
	}
	return out, rows.Err()
}

// Search returns the rows whose key or name contains text, whatever the
// case. instr has no wildcards, so text needs no escaping.
func (ix *Index) Search(text string, limit int) ([]Row, error) {
	return ix.queryRows(`SELECT `+rowColumns+` FROM objects
		WHERE instr(lower(key), lower(?)) > 0 OR instr(lower(name), lower(?)) > 0
		ORDER BY repo, upstream, key LIMIT ?`, text, text, sqlLimit(limit))
}

// NameHits is the number of file downloads of one package.
type NameHits struct {
	Name string
	Hits int64
}

// TopPackages returns the n most downloaded packages of a repo. Only files
// count: a page view is not a download.
func (ix *Index) TopPackages(repo string, n int) ([]NameHits, error) {
	rows, err := ix.r.Query(`SELECT name, SUM(hits) AS h FROM objects
		WHERE repo = ? AND kind = 'file' AND name != ''
		GROUP BY name HAVING h > 0 ORDER BY h DESC, name LIMIT ?`, repo, sqlLimit(n))
	if err != nil {
		return nil, fmt.Errorf("index: %w", err)
	}
	defer rows.Close()
	var out []NameHits
	for rows.Next() {
		var nh NameHits
		if err := rows.Scan(&nh.Name, &nh.Hits); err != nil {
			return nil, fmt.Errorf("index: %w", err)
		}
		out = append(out, nh)
	}
	return out, rows.Err()
}
```

Replace `internal/workers/aggregates.go`:

```go
package workers

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"sort"
	"time"

	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/metrics"
	"github.com/jonhicks/kissmirror/internal/store"
)

const (
	// topPackages is how many packages the dashboard lists per repo (§11.3).
	topPackages = 10
	// windowHours is the length of the sparkline and of the "last 24 hours"
	// column, in hourly rows.
	windowHours = 24
	// topPeriod is how often the ten most downloaded packages are queried.
	// TopPackages is a GROUP BY over a repo's whole objects table, and
	// Aggregates and TotalSize are full scans: at 10^5 rows the pass costs
	// nothing, at 10^7 it is seconds of SQLite every thirty. The list an
	// operator reads changes by the hour, so it is refreshed every few
	// minutes and carried over from the last snapshot in between; the figures
	// that must be fresh — sizes, the hourly series — stay on the pass.
	topPeriod = 5 * time.Minute
)

// Snapshot is what the dashboard and /_status read: everything the index can
// say about the store, as of the last aggregates pass. It is built whole and
// published behind an atomic pointer, so a page never reads half of one and
// never queries the index itself — the figures cost a table scan, and an
// anonymous page must not be a way to ask for one.
type Snapshot struct {
	// At is when the pass ran.
	At time.Time
	// IndexReady is false while the index does not describe the whole store:
	// the figures below are then the last ones known, or zero, and the
	// dashboard says "index rebuilding".
	IndexReady bool
	// Repos holds the configured repos in the order of the configuration,
	// followed by any repo that is in the store but no longer configured.
	Repos []RepoFigures
	// Bytes is what the store holds: every repo together, with each blob
	// counted once however many repos reference it (OCI spec §6.1). It is the
	// sum of the repos' Bytes less Blobs.SavedBytes.
	Bytes int64
	// Blobs is the shared blob tree: its blobs, their bytes counted once,
	// their references, and what dedup saves (OCI spec §9).
	Blobs index.BlobFigures
	// MaxBytes is cleanup.max_size, or zero when there is no limit.
	MaxBytes int64
	// Disk is what the filesystem of the data directory has left.
	Disk store.Usage
	// Flushed is the per-repo tallies as of the last statistics flush, read
	// under the same lock as the rows below, so that the two describe exactly
	// the same moment. It is what lets a reader add the traffic since: the
	// live tallies minus this is what the hourly rows and the all-time row do
	// not yet contain, and adding it makes /_status equal /_metrics at every
	// instant for this process (spec §13.2 item 9).
	//
	// The anchor is the flush, not this pass: the rows are up to a minute
	// behind the tallies, and subtracting a mark taken here would leave that
	// minute missing.
	Flushed map[string]metrics.Counts
}

// RepoFigures is one repo's share of the snapshot.
type RepoFigures struct {
	Repo string
	// Configured is false for a repo that has objects in the store but is no
	// longer in the configuration: its files still take room, and cleanup
	// and the dashboard must both be able to see it.
	Configured               bool
	Bytes, Objects, Packages int64
	// LastUsed is the latest read of any of the repo's objects, or zero when
	// it holds none or the index is rebuilding. The dashboard folds a repo
	// nobody has used for a week (defaults first-run spec §5.2).
	LastUsed time.Time
	// Top is the ten most downloaded packages (spec §11.3).
	Top []index.NameHits
	// Platforms is the platforms of the manifests the repo holds, with their
	// counts (OCI spec §8). It is refreshed with Top, for the same reason.
	Platforms map[string]int64
	// Hourly is the last 24 hours, oldest first, one point per hour with the
	// empty hours included, so that a sparkline needs no gap filling.
	Hourly []HourPoint
	// Window is the sum of Hourly, and Totals the all-time row.
	Window, Totals index.Counters
}

// HourPoint is one hour of the window.
type HourPoint struct {
	Hour     int64 // the Unix hour, as index.HourOf counts them
	Counters index.Counters
}

// Snapshotter is the dashboard's view of the workers. Snapshot never returns
// nil: before the first pass it is an empty snapshot whose IndexReady is
// false, which is the same thing the dashboard shows during a rebuild.
type Snapshotter interface {
	Snapshot() *Snapshot
}

// Snapshot returns the figures of the last aggregates pass.
func (w *Workers) Snapshot() *Snapshot { return w.snap.Load() }

var _ Snapshotter = (*Workers)(nil)

// RefreshAggregates rebuilds the snapshot and sets the store gauges of spec
// §11.4. It runs every thirty seconds.
//
// The object figures come from the index and so wait for a rebuild to
// finish; the statistics do not, because the stats table is not touched by a
// rebuild. A gauge is never reset to zero by a pass that could not read the
// index: the last figures known are better than a cliff in a graph.
func (w *Workers) RefreshAggregates(ctx context.Context) error {
	now := w.clock.Now()
	ready := w.deps.Index.Ready()
	snap := &Snapshot{At: now, IndexReady: ready, MaxBytes: int64(w.deps.Config.Cleanup.MaxSize)}
	var errs []error

	if usage, err := w.deps.Store.DiskUsage(ctx); err != nil {
		errs = append(errs, err)
	} else {
		snap.Disk = usage
	}

	// known says that the figures below really are what the index holds. A
	// query that failed while the index still calls itself ready — a busy
	// SQLite, an index closing under a shutdown — leaves an empty map, which
	// is indistinguishable from an empty store: the pass then carries the last
	// figures over instead of publishing "index ready, store empty" and
	// dropping every gauge to zero for thirty seconds.
	figures, known := map[string]index.Aggregate{}, false
	if ready {
		aggregates, err := w.deps.Index.Aggregates()
		if err != nil {
			errs = append(errs, err)
		} else {
			known = true
		}
		for _, a := range aggregates {
			figures[a.Repo] = a
		}
	}
	prev := w.snap.Load()
	// The blob figures follow the same rule as the repos' figures: a pass
	// that could not read them carries the last ones over, gauge included,
	// because the store total below subtracts them: zeroes there would show a
	// store that grew by everything dedup saves, for thirty seconds.
	snap.Blobs = prev.Blobs
	if ready {
		if blobs, err := w.deps.Index.BlobFigures(); err != nil {
			errs = append(errs, err)
		} else {
			snap.Blobs = blobs
			w.m.dedupSaved.Set(float64(blobs.SavedBytes))
		}
	}

	toHour := index.HourOf(now)
	fromHour := toHour - windowHours + 1
	order := w.repoOrder(figures)

	// The statistics and the flushed mark are read together, under the mutex
	// FlushStats holds while it writes: a flush that landed between the two
	// would leave the mark ahead of the rows, and every reader that adds
	// "live minus flushed" would drop a period of traffic.
	hourly := make(map[string]map[int64]index.Counters, len(order))
	totals := make(map[string]index.Counters, len(order))
	w.stats.mu.Lock()
	snap.Flushed = maps.Clone(w.stats.last)
	for _, name := range order {
		h, err := w.deps.Index.HourlyStats(name, fromHour, toHour)
		if err != nil {
			errs = append(errs, err)
		}
		hourly[name] = h
		t, err := w.deps.Index.Totals(name)
		if err != nil {
			errs = append(errs, err)
		}
		totals[name] = t
	}
	w.stats.mu.Unlock()
	if snap.Flushed == nil {
		snap.Flushed = map[string]metrics.Counts{}
	}

	refreshTop := now.Sub(time.Unix(0, w.topAt.Load())) >= topPeriod
	topFailed := false
	for _, name := range order {
		f := RepoFigures{Repo: name, Configured: w.deps.Config.Repo(name) != nil}
		was := FiguresOf(prev, name)
		switch a, ok := figures[name]; {
		case ok:
			f.Bytes, f.Objects, f.Packages, f.LastUsed = a.Bytes, a.Objects, a.Packages, a.LastAccess
			snap.Bytes += a.Bytes
			w.m.storeBytes.Set(float64(a.Bytes), name)
			w.m.storeObjects.Set(float64(a.Objects), name)
			w.m.storePackages.Set(float64(a.Packages), name)
			if !f.Configured {
				w.announceOrphan(name)
			}
		case ready && !known:
			// The index calls itself ready and the query failed all the same:
			// an empty answer would be indistinguishable from an empty store.
			// The last figures known are carried over and the gauges are left
			// where they are — better a figure thirty seconds old than a cliff
			// in every graph and a dashboard saying the store is empty.
			f.Bytes, f.Objects, f.Packages, f.LastUsed = was.Bytes, was.Objects, was.Packages, was.LastUsed
			snap.Bytes += was.Bytes
		case ready && f.Configured:
			// The repo is configured and the index is complete: it really
			// holds nothing, and the gauges must say so rather than keep the
			// figures of what cleanup has just deleted.
			w.m.storeBytes.Set(0, name)
			w.m.storeObjects.Set(0, name)
			w.m.storePackages.Set(0, name)
		}
		switch {
		case ready && refreshTop:
			top, err := w.deps.Index.TopPackages(name, topPackages)
			if err != nil {
				// The list is carried over rather than emptied, and the clock
				// is not advanced: the next pass asks again.
				errs, topFailed, top = append(errs, err), true, was.Top
			}
			f.Top = top
			platforms, err := w.deps.Index.Platforms(name)
			if err != nil {
				errs, topFailed, platforms = append(errs, err), true, was.Platforms
			}
			f.Platforms = platforms
		case ready:
			f.Top, f.Platforms = was.Top, was.Platforms
		}
		f.Hourly = make([]HourPoint, 0, windowHours)
		for h := fromHour; h <= toHour; h++ {
			c := hourly[name][h]
			f.Window.Add(c)
			f.Hourly = append(f.Hourly, HourPoint{Hour: h, Counters: c})
		}
		f.Totals = totals[name]
		snap.Repos = append(snap.Repos, f)
	}
	if refreshTop && !topFailed {
		w.topAt.Store(now.UnixNano())
	}
	// Each repo counted its references; the store holds each blob once.
	snap.Bytes = max(snap.Bytes-snap.Blobs.SavedBytes, 0)

	w.snap.Store(snap)
	if len(errs) > 0 {
		return fmt.Errorf("workers: aggregates: %w", errors.Join(errs...))
	}
	return nil
}

// announceOrphan puts one line in the ring the first time a pass finds a repo
// in the index that the configuration no longer names (spec §11.3): its
// objects still take room, and an operator who removed a repo has to hear
// that the files are still there. Once per repo and per process — the pass
// runs every thirty seconds, and the ring holds fifty lines.
func (w *Workers) announceOrphan(repo string) {
	w.announced.mu.Lock()
	if w.announced.repos == nil {
		w.announced.repos = map[string]bool{}
	}
	first := !w.announced.repos[repo]
	w.announced.repos[repo] = true
	w.announced.mu.Unlock()
	if !first {
		return
	}
	w.log.Warn("the store holds a repo that is no longer configured", "repo", repo)
	w.event("warn", "repo %q is no longer configured and its objects still take room: purge it to free them", repo)
}

// FiguresOf returns one repo's figures out of a snapshot, or the zero value:
// a repo that has never held an object has no row anywhere. It is how a pass
// carries over what it did not query again, and how the dashboard reads one
// repo out of the snapshot it was handed.
func FiguresOf(s *Snapshot, repo string) RepoFigures {
	if s == nil {
		return RepoFigures{}
	}
	for _, r := range s.Repos {
		if r.Repo == repo {
			return r
		}
	}
	return RepoFigures{}
}

// repoOrder is the configured repos in the order of the configuration,
// followed by the repos that only the store knows about, sorted. An orphan
// repo is worth showing: its objects still take room and cleanup still
// deletes from it.
func (w *Workers) repoOrder(figures map[string]index.Aggregate) []string {
	order := make([]string, 0, len(w.deps.Config.Repos)+len(figures))
	seen := make(map[string]bool, len(order))
	for _, repo := range w.deps.Config.Repos {
		order = append(order, repo.Name)
		seen[repo.Name] = true
	}
	extra := make([]string, 0, len(figures))
	for name := range figures {
		if !seen[name] {
			extra = append(extra, name)
		}
	}
	sort.Strings(extra)
	return append(order, extra...)
}
```

- [ ] **Step 4: Run the tests**

Run: `gofmt -l . ; go vet ./... && CGO_ENABLED=1 go test -race -count=1 ./internal/index/ ./internal/workers/`
Expected: `gofmt` prints nothing, `vet` is silent, PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/index/queries.go internal/index/queries_test.go internal/workers/aggregates.go internal/workers/aggregates_test.go
git commit -m "feat(index,workers): a repo's last use, the latest last_access of its objects, read by the aggregates query and carried in the workers' snapshot like the other figures"
```

---

### Task 2: The catalogue: built-in repos exist once listed

The configuration model of spec §2. `defaults.yaml` moves the built-in repo definitions to `catalogue:`, each with a `note:`, and keeps under `repos:` only the demo set, `pypi:` and `docker:`; `builtin_repos` is gone. At load, `checkRemovedKeys` and `checkReposShape` run on the user's text before the strict unknown-key check, a user's `repos:` that is present and not null replaces the defaults' whole, and `expandCatalogue` builds every listed catalogue name from its entry with the user's node merged over it (a different `format` is refused). `resolve` fills `Repo.Builtin` and `Config.Disabled`, and a new name without a format gets `a new repo needs format and upstreams` with the closest catalogue name as a hint. `Catalogue()` parses the embedded catalogue once, resolves each entry's upstreams through the presets as a listed repo would get them, and keeps the file's order. `config show` no longer writes `builtin_repos`. `serve` logs the active repos first (§5.4); this task's `serve_cmd.go` is an intermediate version that Task 5 replaces.

Every file that said `builtin_repos` moves in the same task, because the key now fails the load: the cmd tests, the e2e, crash and bench harnesses (their own `repos:` already replaces the demo set), the bench scripts, the demo's configuration (it lists the repos its workloads use), the live suite (`start` takes the built-in repos a test needs, and the npm test lists `npm`), the contrib comments.

**Files:**
- Create: `internal/config/catalogue.go`
- Replace: `internal/config/config.go`
- Replace: `internal/config/raw.go`
- Replace: `internal/config/load.go`
- Replace: `internal/config/resolve.go`
- Replace: `internal/config/oci.go`
- Replace: `internal/config/show.go`
- Replace: `internal/config/defaults.yaml`
- Replace: `cmd/kissmirror/serve_cmd.go` (intermediate version; Task 5 replaces it)
- Replace: `test/e2e/instance_test.go`
- Replace: `test/crash/harness_test.go`
- Replace: `test/bench/loadgen/integration_test.go`
- Replace: `test/bench/local.sh`
- Replace: `test/live/live_test.go`
- Replace: `test/live/npm_test.go`
- Replace: `bench/scaleway/run.sh`
- Replace: `demo/kissmirror.yaml`
- Replace: `demo/runner/preflight.go`
- Replace: `contrib/docker/Dockerfile`
- Replace: `contrib/systemd/kissmirror.service`
- Test: `internal/config/catalogue_test.go`
- Test: `internal/config/load_test.go`
- Test: `internal/config/merge_test.go`
- Test: `internal/config/npm_test.go`
- Test: `internal/config/oci_test.go`
- Test: `internal/config/resolve_test.go`
- Test: `internal/config/show_test.go`
- Test: `cmd/kissmirror/client_config_cmd_test.go`
- Test: `cmd/kissmirror/config_cmd_test.go`
- Test: `cmd/kissmirror/serve_cmd_test.go`
- Test: `cmd/kissmirror/serve_npm_test.go`
- Test: `cmd/kissmirror/serve_oci_test.go`

**Interfaces:**
- Consumes: nothing from earlier tasks.
- Produces (package `config`): `type CatalogueEntry struct { Name, Format, Note string; Upstreams []*Upstream }`; `func Catalogue() []CatalogueEntry` (a copy, in catalogue order; panics on invalid embedded defaults); `func CatalogueFormats() []string` (distinct formats in order of first appearance); `func (e CatalogueEntry) EgressHosts() []string` and `func (u *Upstream) EgressHosts() []string` (URL host, then `file_hosts`, `blob_hosts`, without repeats); `Repo.Builtin bool`; `Config.Disabled []string` (names listed with `enabled: false`, sorted); `func (c *Config) ReposLine() string` (`pypi (builtin), tools (own)`, `none`). `Config.BuiltinRepos` is removed. The start-up log record is `msg=repos`, attribute `active`.

- [ ] **Step 1: Write the failing tests**

Create `internal/config/catalogue_test.go`:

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
	want := []string{"pypi", "docker", "ghcr", "quay", "gcr", "mcr", "k8s", "ecr-public", "npm"}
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
	if got := CatalogueFormats(); !reflect.DeepEqual(got, []string{FormatPyPI, FormatOCI, FormatNPM}) {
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
		`repos: { pypi: { format: "" } }`: `repos.pypi: format must be "pypi", "raw", "oci" or "npm", not ""`,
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

Replace `internal/config/load_test.go`:

```go
package config

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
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

// The embedded defaults are a configuration file plus the catalogue, and
// hold no key either does not know.
func TestEmbeddedDefaultsAreStrict(t *testing.T) {
	dec := yaml.NewDecoder(bytes.NewReader(defaultsYAML))
	dec.KnownFields(true)
	var raw rawDefaults
	if err := dec.Decode(&raw); err != nil {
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
	if !cfg.Dashboard || cfg.TLS.Enabled() || cfg.ShutdownDrain != Duration(10*time.Second) {
		t.Errorf("flags: %+v", cfg)
	}
	if cfg.Log != (Log{Level: "info", Format: "json", Requests: LogRequestsAll}) {
		t.Errorf("log: %+v", cfg.Log)
	}
	wantCleanup := Cleanup{UnusedDays: 90, MinFree: MinFree{Percent: 5}, At: ClockTime{Hour: 3}}
	if cfg.Cleanup != wantCleanup {
		t.Errorf("cleanup: %+v", cfg.Cleanup)
	}
	// The demo set, pypi and docker (defaults first-run spec §2.1); the
	// catalogue's oci entries are checked in oci_test.go.
	if len(cfg.Repos) != 2 || cfg.Repo("pypi") == nil || cfg.Repo("docker") == nil {
		t.Fatalf("repos: %+v", cfg.Repos)
	}
	want := &Repo{Name: "pypi", Builtin: true, Format: FormatPyPI, UnusedDays: 90, Upstreams: []*Upstream{{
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
  pypi:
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

func TestDisableBuiltinRepo(t *testing.T) {
	cfg, err := loadString(t, "data: /d\nrepos: { pypi: { enabled: false }, docker: }\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Repo("pypi") != nil || len(cfg.Repos) != 1 || !reflect.DeepEqual(cfg.Disabled, []string{"pypi"}) {
		t.Fatalf("repos: %+v, disabled %v", cfg.Repos, cfg.Disabled)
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
		t.Errorf("the demo set is still resolved: %+v", cfg.Repos)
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
	// A null repos: keeps the demo set, pypi and docker.
	if len(cfg.Repos) != 2 || cfg.Repo("pypi") == nil {
		t.Errorf("repos: %+v", cfg.Repos)
	}
	// A null for a catalogue name is the catalogue's definition as it is.
	cfg, err = loadString(t, "data: /d\nrepos: { pypi: ~ }\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Repos) != 1 || cfg.Repo("pypi") == nil || cfg.Repo("pypi").Upstreams[0].URL != "https://pypi.org/simple/" {
		t.Fatalf("repos: %+v", cfg.Repos)
	}
	// A null for a name the catalogue does not have is a new repo without
	// its definition.
	if _, err := loadString(t, "data: /d\nrepos: { tools: ~ }\n", nil); err == nil ||
		!strings.Contains(err.Error(), "repos.tools: a new repo needs format and upstreams") {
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

Replace `internal/config/npm_test.go`:

```go
package config

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

// The built-in npm repo of the npm spec §5.1: a catalogue entry on the
// registry.npmjs.org preset, with services on so that audit and search reach
// the public registry. It is not in the demo set: it exists once listed
// (defaults first-run spec §2.1).
func TestBuiltinNPMRepo(t *testing.T) {
	cfg, err := Load(Options{Data: "/d"})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Repo("npm") != nil {
		t.Errorf("npm is on without being listed: %+v", cfg.Repos)
	}
	cfg, err = loadString(t, "data: /d\nrepos:\n  npm:\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	repo := cfg.Repo("npm")
	if repo == nil {
		t.Fatalf("npm: not enabled: %+v", cfg.Repos)
	}
	want := &Repo{Name: "npm", Builtin: true, Format: FormatNPM, UnusedDays: 90, Upstreams: []*Upstream{{
		Preset: "registry.npmjs.org", Name: "registry.npmjs.org", URL: "https://registry.npmjs.org/",
		TTL: TTL{D: 10 * time.Minute}, NotFoundTTL: Duration(10 * time.Minute), MaxDownloads: 32,
		Services: true,
	}}}
	if !reflect.DeepEqual(repo, want) {
		t.Errorf("npm repo:\n got %+v\nwant %+v", repo.Upstreams[0], want.Upstreams[0])
	}
	// It can be listed and disabled, like any built-in repo.
	cfg, err = loadString(t, "data: /d\nrepos: { pypi: ~, npm: { enabled: false } }\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Repo("npm") != nil || cfg.Repo("pypi") == nil || !reflect.DeepEqual(cfg.Disabled, []string{"npm"}) {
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
		{"alias equal to the npm repo", "data: /d\nrepos: { npm: ~, pypi: { aliases: [\"/npm\"] } }\n", `equals the repo name "npm"`},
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
  npm:
  pypi:
`, nil)
	if err != nil {
		t.Fatal(err)
	}
	out := show(t, cfg)
	js := showSection(t, out, "js", "npm")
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

Replace `internal/config/show_test.go`:

```go
package config

import (
	"bytes"
	"strings"
	"testing"
)

func show(t *testing.T, cfg *Config) string {
	t.Helper()
	var b bytes.Buffer
	if err := cfg.Show(&b); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func TestShowRoundTrips(t *testing.T) {
	env := map[string]string{"NEXUS_PASSWORD": "s3cret", "PROXY": "x"}
	texts := map[string]string{
		"company":  companyFile,
		"defaults": "data: /d\n",
		"nothing":  "data: /d\nrepos: {}\n",
		"disabled": "data: /d\nrepos: { pypi: { enabled: false }, tools: { format: raw, upstreams: [ { name: a, url: \"https://x/\", ttl: forever } ] } }\n",
		// A built-in repo overridden, one taken as it is, and one of the
		// user's own: each is restated in full, and keeps its kind.
		"override": "data: /d\noci: { default_repo: ghcr }\nrepos: { ghcr: { upstreams: [ { preset: ghcr.io, ttl: 5m, blob_hosts: [] } ] }, quay: , " +
			"tools: { format: raw, upstreams: [ { name: a, url: \"https://x/\" } ] } }\n",
	}
	for name, text := range texts {
		t.Run(name, func(t *testing.T) {
			cfg, err := loadString(t, text, env)
			if err != nil {
				t.Fatal(err)
			}
			first := show(t, cfg)
			again, err := loadString(t, first, env)
			if err != nil {
				t.Fatalf("the output of Show does not load: %v\n%s", err, first)
			}
			if second := show(t, again); second != first {
				t.Fatalf("Show is not stable:\n%s\n---\n%s", first, second)
			}
			if got, want := again.ReposLine(), cfg.ReposLine(); got != want {
				t.Fatalf("repos: %s, then %s", want, got)
			}
		})
	}
}

// An explicit empty file_hosts narrows a preset. Show must write it, or a
// reload of its own output would widen the upstream back to the preset's
// hosts.
func TestExplicitEmptyFileHostsSurvivesShow(t *testing.T) {
	cfg, err := loadString(t, "data: /d\nrepos: { pypi: { upstreams: [ { preset: pypi.org, file_hosts: [] } ] } }\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	if hosts := cfg.Repo("pypi").Upstreams[0].FileHosts; len(hosts) != 0 {
		t.Fatalf("file_hosts: %v", hosts)
	}
	out := show(t, cfg)
	if !strings.Contains(out, "file_hosts: []") {
		t.Fatalf("Show dropped the empty file_hosts:\n%s", out)
	}
	again, err := loadString(t, out, nil)
	if err != nil {
		t.Fatal(err)
	}
	if hosts := again.Repo("pypi").Upstreams[0].FileHosts; len(hosts) != 0 {
		t.Fatalf("the preset's hosts came back after a reload: %v", hosts)
	}
}

func TestShowNeverPrintsSecrets(t *testing.T) {
	env := map[string]string{"NEXUS_PASSWORD": "s3cret", "PROXY_PASSWORD": "hunter2"}
	cfg, err := loadString(t, companyFile+
		"egress: { proxy: \"http://proxy.corp:3128\", proxy_auth: { username: svc, password_env: PROXY_PASSWORD } }\n", env)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Egress.ProxyAuth == nil || cfg.Egress.ProxyAuth.Password() != "hunter2" {
		t.Fatalf("proxy_auth: %v", cfg.Egress.ProxyAuth)
	}
	out := show(t, cfg)
	// The proxy credentials load back from the output, like every other secret.
	again, err := loadString(t, out, env)
	if err != nil || again.Egress.ProxyAuth == nil || again.Egress.ProxyAuth.Password() != "hunter2" {
		t.Fatalf("proxy_auth did not survive Show: %v, %v", again, err)
	}
	// The key is gone (defaults first-run spec §2.5): writing it would make
	// the output fail to load.
	if strings.Contains(out, "builtin_repos") {
		t.Errorf("Show wrote builtin_repos:\n%s", out)
	}
	for _, secret := range []string{"s3cret", "hunter2"} {
		if strings.Contains(out, secret) {
			t.Fatalf("Show printed the secret %q:\n%s", secret, out)
		}
	}
	for _, want := range []string{"password_env: NEXUS_PASSWORD", "password_env: PROXY_PASSWORD", "username: svc", "proxy.corp:3128", "preset: pypi.org", "max_size: 500GiB"} {
		if !strings.Contains(out, want) {
			t.Errorf("Show output lacks %q:\n%s", want, out)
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
	body := fmt.Sprintf(`listen: %q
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

// The built-in npm repo, listed by its bare name (npm spec §5.1, defaults
// first-run spec §2.1): its listing names the six environments of npm spec
// §9.1, and the npm guide points the registry at the repo's prefix on the
// default listener.
func TestClientConfigNPM(t *testing.T) {
	cfg := writeConfig(t, "repos:\n  npm:\n")
	code, out, errs := runCLI("client-config", "npm", "--env", "npm", "--config", cfg)
	if code != 0 {
		t.Fatalf("code %d, stderr %q", code, errs)
	}
	for _, want := range []string{"npm\n===", "registry=http://localhost:8080/npm/", "[npmrc]", "Pitfalls"} {
		if !strings.Contains(out, want) {
			t.Errorf("the npm guide does not contain %q:\n%s", want, out)
		}
	}
	code, out, errs = runCLI("client-config", "npm", "--config", cfg)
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
// takes the bare form of a reference (OCI spec §4.1): with docker and ghcr
// listed, docker is the default and ghcr is named.
func TestClientConfigKnowsTheDefaultRepo(t *testing.T) {
	path := filepath.Join(t.TempDir(), "kissmirror.yaml")
	body := fmt.Sprintf("listen: \"127.0.0.1:8080\"\ndata: %q\nrepos: { docker: , ghcr: }\n", t.TempDir())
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
	// No repos: of its own: the demo set.
	code, out, _ := runCLI("config", "check", writeConfig(t, "data: /d\n"))
	if code != 0 || out != "ok: 2 repos enabled: docker, pypi\n" {
		t.Fatalf("code %d, out %q", code, out)
	}
	code, out, _ = runCLI("config", "check", "--data", "/d")
	if code != 0 || !strings.HasPrefix(out, "ok: ") {
		t.Fatalf("defaults only: code %d, out %q", code, out)
	}
	code, out, _ = runCLI("config", "check", writeConfig(t, "data: /d\nrepos: {}\n"))
	if code != 0 || out != "ok: no repo enabled\n" {
		t.Fatalf("code %d, out %q", code, out)
	}
	// Two or more repos: the count and the names, in order.
	// One repo: the singular. The file's repos: is the whole list.
	code, out, _ = runCLI("config", "check", writeConfig(t, "data: /d\nrepos: { tools: { format: raw, upstreams: [ { name: a, url: \"https://x/\" } ] } }\n"))
	if code != 0 || out != "ok: 1 repo enabled: tools\n" {
		t.Fatalf("code %d, out %q", code, out)
	}
	code, out, _ = runCLI("config", "check", writeConfig(t, `
data: /d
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
  npm:
`)
	code, out, errs := runCLI("config", "show", path)
	if code != 0 {
		t.Fatalf("code %d, stderr %q", code, errs)
	}
	if strings.Contains(out, "s3cret") || !strings.Contains(out, "https://pypi.org/simple/") {
		t.Fatalf("out:\n%s", out)
	}
	// The built-in npm repo, listed by its bare name, is written in full,
	// services included, so that the output stands on its own (npm spec
	// §5.1, defaults first-run spec §2.5).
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
	body := fmt.Sprintf(`listen: "127.0.0.1:0"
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
	for _, want := range []string{`"msg":"repos","active":"tools (own)"`, `"msg":"listening"`, in.addr, `"msg":"shutting down"`, `"msg":"stopped"`} {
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
	body := fmt.Sprintf(`listen: "127.0.0.1:0"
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

Replace `cmd/kissmirror/serve_npm_test.go`:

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
	in := startServeConfig(t, data, fmt.Sprintf(`listen: "127.0.0.1:0"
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

// The built-in npm repo, listed by its bare name, is on the npmjs preset,
// which has services (npm spec §5.1), so the start says nothing about them.
// Nothing here reaches the public registry: the ping is the mirror's own.
func TestServeBuiltinNPMHasServices(t *testing.T) {
	data := t.TempDir()
	in := startServeConfig(t, data, fmt.Sprintf(`listen: "127.0.0.1:0"
admin_listen: "127.0.0.1:0"
data: %q
shutdown_drain: 0s
repos:
  npm:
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

Replace `cmd/kissmirror/serve_oci_test.go`:

```go
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The built-in oci repos are served by the binary as it ships (OCI spec
// §5.1) once listed by name: the configuration starts, /v2/ answers as a
// registry does on the main listener, and a repo's own listener (§4.4) is
// bound, logged and served.
func TestServeOCI(t *testing.T) {
	data := t.TempDir()
	cfg := filepath.Join(t.TempDir(), "kissmirror.yaml")
	body := fmt.Sprintf(`listen: "127.0.0.1:0"
admin_listen: "127.0.0.1:0"
data: %q
shutdown_drain: 0s
repos:
  pypi:
  docker:
    listen: "127.0.0.1:0"
  ghcr:
  k8s:
`, data)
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

	for _, path := range []string{"/v2/", "/v2/ghcr/", "/v2/k8s/"} {
		resp, body := in.get(path)
		if resp.StatusCode != 200 || body != "{}" || resp.Header.Get("Docker-Distribution-API-Version") != "registry/2.0" {
			t.Errorf("GET %s: %d %q", path, resp.StatusCode, body)
		}
	}
	// The pypi guides still come with the oci ones.
	if resp, body := in.get("/_guides/"); resp.StatusCode != 200 || !strings.Contains(body, "/_guides/docker/dockerd") ||
		!strings.Contains(body, "/_guides/pypi/pip") {
		t.Errorf("the guides index: %d", resp.StatusCode)
	}

	// The repo listener's address is in the log, one line per listener.
	repoAddr := ""
	scanner := bufio.NewScanner(strings.NewReader(in.log.String()))
	for scanner.Scan() {
		var line struct{ Msg, Repo, Addr string }
		if json.Unmarshal(scanner.Bytes(), &line) == nil && line.Msg == "listening" && line.Repo == "docker" {
			repoAddr = line.Addr
		}
	}
	if repoAddr == "" {
		t.Fatalf("no listening line for the docker repo:\n%s", in.log.String())
	}
	resp, err := harnessClient.Get("http://" + repoAddr + "/v2/")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(b) != "{}" {
		t.Errorf("the repo listener's probe: %d %q", resp.StatusCode, b)
	}
	if resp, err := harnessClient.Get("http://" + repoAddr + "/_health"); err != nil || resp.StatusCode != 404 {
		t.Errorf("the repo listener serves /_health: %v, %v", resp, err)
	} else {
		resp.Body.Close()
	}

	in.signal <- syscall.SIGTERM
	in.stopped = true
	select {
	case code := <-in.code:
		if code != 0 {
			t.Fatalf("exit code %d: %s", code, in.log.String())
		}
	case <-time.After(20 * time.Second):
		t.Fatal("serve did not stop")
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./internal/config/ ./cmd/kissmirror/`
Expected: the config package fails to build (`undefined: Catalogue`, `CatalogueEntry`, …); in cmd, `TestConfigCheck` lists nine repos, `TestServe` finds no `"msg":"repos"` line, and the admin test sees every built-in repo on.

- [ ] **Step 3: Write the implementation**

Create `internal/config/catalogue.go`:

```go
package config

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"slices"
	"sync"

	"gopkg.in/yaml.v3"
)

// CatalogueEntry is one built-in repo of the embedded catalogue (defaults
// first-run spec §2.2): a definition that exists on an instance only once
// its name is listed under repos:.
type CatalogueEntry struct {
	Name   string
	Format string
	// Note is the one line that says when to use the repo.
	Note string
	// Upstreams are resolved as a listed repo would get them: presets
	// expanded, URLs ending in "/".
	Upstreams []*Upstream
}

// rawDefaults is the shape of the embedded defaults: a configuration file
// plus the catalogue, which only the defaults may hold. The user's text is
// checked against rawConfig alone, so a catalogue: there is an unknown key
// even without the sentence load gives it first.
type rawDefaults struct {
	rawConfig `yaml:",inline"`
	Catalogue map[string]*rawCatalogueEntry `yaml:"catalogue"`
}

// rawCatalogueEntry is a repo definition with its note. The note lives here
// and not on rawRepo, so that a note: under the user's repos: stays an
// unknown key: it describes a built-in repo, it is not a setting of one.
type rawCatalogueEntry struct {
	rawRepo `yaml:",inline"`
	Note    string `yaml:"note"`
}

// embedded is what the embedded defaults say once parsed: the catalogue,
// its formats and the demo set.
type embedded struct {
	entries []CatalogueEntry
	formats []string // distinct, in the order of their first entry
	demo    []string // the defaults' repos:, in their order
}

// parsed parses the embedded defaults once. The defaults are part of the
// binary, so an entry that does not resolve is a bug of the build, not an
// input to report: TestCatalogue proves they do.
var parsed = sync.OnceValue(func() embedded {
	e, err := parseCatalogue(defaultsYAML)
	if err != nil {
		panic("config: the embedded catalogue: " + err.Error())
	}
	return e
})

// Catalogue returns the embedded catalogue in the order the defaults list
// it. The slice is the caller's own; the upstreams it points to are shared
// and must not be changed.
func Catalogue() []CatalogueEntry { return slices.Clone(parsed().entries) }

// CatalogueFormats returns the catalogue's formats, each once, in the order
// of their first entry: how `presets` and `init` group the entries, and
// what their errors list as valid.
func CatalogueFormats() []string { return slices.Clone(parsed().formats) }

// parseCatalogue resolves every entry of the defaults' catalogue: through the
// presets, exactly as a listed repo is resolved. The order is the file's,
// read from the node, since a Go map has none.
func parseCatalogue(defaults []byte) (embedded, error) {
	var out embedded
	root, err := parseRoot(defaults)
	if err != nil {
		return out, err
	}
	var raw rawDefaults
	if err := root.Decode(&raw); err != nil {
		return out, err
	}
	for _, name := range mapKeys(mapGet(root, "catalogue")) {
		e := raw.Catalogue[name]
		if e == nil || e.Note == "" {
			return out, fmt.Errorf("catalogue.%s: a definition and a note are required", name)
		}
		repo, err := resolveRepo(name, &e.rawRepo, 0, raw.Presets, os.LookupEnv)
		if err != nil {
			return out, err
		}
		out.entries = append(out.entries, CatalogueEntry{Name: name, Format: repo.Format, Note: e.Note, Upstreams: repo.Upstreams})
		if !slices.Contains(out.formats, repo.Format) {
			out.formats = append(out.formats, repo.Format)
		}
	}
	if len(out.entries) == 0 {
		return out, errors.New("no catalogue: key")
	}
	out.demo = mapKeys(mapGet(root, "repos"))
	return out, nil
}

// checkRemovedKeys refuses the top-level keys a configuration file can no
// longer hold. It runs before the unknown-key check, so that a file written
// for an earlier version is told what changed and what to write instead,
// not that a key is unknown (spec §2.2, §2.3).
func checkRemovedKeys(uroot *yaml.Node) error {
	if mapIndex(uroot, "catalogue") >= 0 {
		return errors.New("catalogue: the built-in repo catalogue cannot be defined in a configuration file")
	}
	if mapIndex(uroot, "builtin_repos") >= 0 {
		return errors.New("builtin_repos: removed; list the repos you want under repos: (kissmirror presets shows them)")
	}
	return nil
}

// expandCatalogue replaces every repo of the merged repos: whose name is a
// catalogue entry with the entry's definition, the repo's own fields merged
// over it key by key (spec §2.1). A bare name (a null) is the entry as it
// is. A format of the user's that differs from the entry's is refused: the
// merge would keep the entry's upstreams, and the error would then be about
// a preset the user never wrote. It returns the catalogue's names in order,
// which resolve uses to mark the built-in repos and to hint at a mistyped
// one.
func expandCatalogue(repos, cat *yaml.Node) ([]string, error) {
	names := mapKeys(cat)
	for i := 0; repos != nil && repos.Kind == yaml.MappingNode && i+1 < len(repos.Content); i += 2 {
		name := repos.Content[i].Value
		entry := mapGet(cat, name)
		if entry == nil {
			continue
		}
		mapDelete(entry, "note")
		value := repos.Content[i+1]
		if f, g := mapGet(value, "format"), mapGet(entry, "format"); f != nil && !isNull(f) && f.Value != "" && g != nil && f.Value != g.Value {
			return nil, fmt.Errorf("repos.%s: format %s differs from the built-in repo %s (%s); give your own repo another name", name, f.Value, name, g.Value)
		}
		if !isNull(value) {
			entry = mergeNodes(entry, value)
		}
		repos.Content[i+1] = entry
	}
	return names, nil
}

// checkReposShape refuses a repos: that is not a mapping. Now that a bare
// name is how a built-in repo is listed, a YAML list of names is the likely
// slip, and it is told what to write rather than what the decoder could not
// do. Like checkRemovedKeys, it runs before the unknown-key check.
func checkReposShape(uroot *yaml.Node) error {
	if v := mapGet(uroot, "repos"); v != nil && !isNull(v) && v.Kind != yaml.MappingNode {
		return errors.New("repos: list each repo as a key (pypi:, docker:), not as a list")
	}
	return nil
}

// catalogueHint is what the error for a name outside the catalogue ends
// with when the name is within two edits of a catalogue name: most likely
// that name, mistyped (spec §2.1). One candidate, the closest; a tie goes to
// the first in catalogue order. The distance may be zero: a name the store
// refuses is compared in lower case, and Docker is docker with a capital.
func catalogueHint(name string, catalogue []string) string {
	best, bestDist := "", 3
	for _, c := range catalogue {
		if d := editDistance(name, c); d < bestDist {
			best, bestDist = c, d
		}
	}
	if best == "" {
		return ""
	}
	return "; did you mean the built-in repo " + best + "?"
}

// editDistance is the Levenshtein distance between a and b: the insertions,
// deletions and substitutions of one byte that turn one into the other. Repo
// names are ASCII (store.ValidateRepo), so bytes are characters.
func editDistance(a, b string) int {
	prev := make([]int, len(b)+1)
	cur := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev, cur = cur, prev
	}
	return prev[len(b)]
}

// mapKeys returns the keys of a mapping node in the file's order.
func mapKeys(m *yaml.Node) []string {
	if m == nil || m.Kind != yaml.MappingNode {
		return nil
	}
	keys := make([]string, 0, len(m.Content)/2)
	for i := 0; i+1 < len(m.Content); i += 2 {
		keys = append(keys, m.Content[i].Value)
	}
	return keys
}

// EgressHosts is what the entry's upstreams reach: each upstream's hosts in
// turn, without repeats.
func (e CatalogueEntry) EgressHosts() []string {
	var out []string
	for _, u := range e.Upstreams {
		for _, h := range u.EgressHosts() {
			if !slices.Contains(out, h) {
				out = append(out, h)
			}
		}
	}
	return out
}

// EgressHosts is what the upstream reaches: its URL's host, then its
// file_hosts and blob_hosts, without repeats, in that order. It is the list
// an operator hands to whoever runs the firewall.
func (u *Upstream) EgressHosts() []string {
	var out []string
	add := func(h string) {
		if h != "" && !slices.Contains(out, h) {
			out = append(out, h)
		}
	}
	if p, err := url.Parse(u.URL); err == nil {
		add(p.Hostname())
	}
	for _, h := range u.FileHosts {
		add(h)
	}
	for _, h := range u.BlobHosts {
		add(h)
	}
	return out
}
```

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

Replace `internal/config/load.go`:

```go
package config

import (
	"bytes"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"os"

	"gopkg.in/yaml.v3"
)

//go:embed defaults.yaml
var defaultsYAML []byte

// Options selects what Load reads.
type Options struct {
	Path string // the user's file; "" loads the built-in defaults alone
	Data string // when not empty, overrides `data` (the --data flag)
	// DataOptional drops the requirement that `data` be set, for a command
	// that never opens the store. `client-config` is the one: it renders the
	// guides from the configuration alone, it has no --data flag (spec
	// §11.2), and it must work on a machine that is not the server. With it
	// set and nothing naming a data directory, Config.Data stays empty;
	// everything else is validated as usual.
	DataOptional bool
	Getenv       func(string) (string, bool) // nil means os.LookupEnv
}

// Load reads the embedded defaults and the user's file, merges them, and
// returns the resolved configuration.
func Load(opts Options) (*Config, error) {
	var user []byte
	if opts.Path != "" {
		b, err := os.ReadFile(opts.Path)
		if err != nil {
			return nil, err
		}
		user = b
	}
	cfg, err := load(defaultsYAML, user, opts)
	if err != nil && opts.Path != "" {
		return nil, fmt.Errorf("%s: %w", opts.Path, err)
	}
	return cfg, err
}

func load(defaults, user []byte, opts Options) (*Config, error) {
	droot, err := parseRoot(defaults)
	if err != nil {
		return nil, fmt.Errorf("embedded defaults: %w", err)
	}
	uroot, err := parseRoot(user)
	if err != nil {
		return nil, err
	}
	if err := checkRemovedKeys(uroot); err != nil {
		return nil, err
	}
	if err := checkReposShape(uroot); err != nil {
		return nil, err
	}
	// Unknown keys are caught on the user's own text, so that the line
	// numbers of the error are the lines of the user's file.
	if err := strictCheck(user); err != nil {
		return nil, err
	}
	if mapIndex(uroot, "presets") >= 0 {
		return nil, errors.New("presets: presets cannot be defined in a configuration file")
	}
	cat := mapGet(droot, "catalogue")
	mapDelete(droot, "catalogue")
	// The user's repos: is the list of repos that exist, so it replaces the
	// demo set whole instead of merging into it (defaults first-run spec
	// §2.1). A null keeps the demo set, as a null never overrides.
	if v := mapGet(uroot, "repos"); v != nil && !isNull(v) {
		mapDelete(droot, "repos")
	}
	var raw rawConfig
	if merged := mergeNodes(droot, uroot); merged != nil {
		if raw.catalogue, err = expandCatalogue(mapGet(merged, "repos"), cat); err != nil {
			return nil, err
		}
		if err := merged.Decode(&raw); err != nil {
			return nil, err
		}
	}
	if opts.Data != "" {
		raw.Data = opts.Data
	}
	raw.userDefaultRepo = mapGet(mapGet(uroot, "oci"), "default_repo") != nil
	return resolve(&raw, opts)
}

// strictCheck decodes one document with unknown keys refused.
func strictCheck(data []byte) error {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	var raw rawConfig
	if err := dec.Decode(&raw); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	return nil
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

Replace `internal/config/oci.go`:

```go
package config

import (
	"fmt"
	"net"
	"regexp"
	"strings"
)

// The checks of the OCI spec §4.4 and §5.2: path aliases, the listeners of
// oci repos, and the repo that owns bare /v2/<name>. They run once every
// enabled repo is resolved, because each of them compares one repo with the
// others.

// aliasSegmentRE is what one segment of an alias may hold: the characters a
// URL path carries without escaping. An alias is compared with the decoded
// request path, so a character that needs escaping would match one spelling
// of a URL and not another.
var aliasSegmentRE = regexp.MustCompile(`^[A-Za-z0-9._~-]+$`)

// checkAlias applies the rules of §4.4 that concern one alias alone: one or
// more segments after a leading "/", none of them empty, "." or "..", and
// nothing under the reserved "/_" paths or under "/v2", which belong to the
// fixed endpoints and to the oci routes whatever the configuration says.
func checkAlias(where, alias string) error {
	rest, ok := strings.CutPrefix(alias, "/")
	switch {
	case !ok:
		return fmt.Errorf("%s: %q must start with /", where, alias)
	case rest == "":
		return fmt.Errorf("%s: %q must have at least one segment, such as /repository/pypi-all", where, alias)
	case strings.HasPrefix(alias, "/_"):
		return fmt.Errorf("%s: %q must not start with /_, which is reserved for the instance's own pages", where, alias)
	case strings.HasPrefix(alias, "/v2"):
		return fmt.Errorf("%s: %q must not start with /v2, which is the OCI distribution API", where, alias)
	}
	for _, seg := range strings.Split(rest, "/") {
		if seg == "." || seg == ".." || !aliasSegmentRE.MatchString(seg) {
			return fmt.Errorf("%s: %q has an empty or invalid segment (letters, digits, '.', '_', '~' and '-')", where, alias)
		}
	}
	return nil
}

// checkRepoAliases applies the rules of §4.4 to one repo's aliases. An oci
// repo takes none: an alias stands for /<repo>, and an oci repo has no such
// path, since its images live under /v2/, so the router would send its
// aliases nowhere. A setting that does nothing is a trap; the Nexus Docker
// clients an alias would be for are served by the repo's own listener.
func checkRepoAliases(where, format string, aliases []string) error {
	if format == FormatOCI && len(aliases) > 0 {
		return fmt.Errorf("%s: an oci repo takes no alias, since its images are served under /v2/; for the clients of a Nexus connector port, give the repo a listener of its own with listen", where)
	}
	for _, alias := range aliases {
		if err := checkAlias(where, alias); err != nil {
			return err
		}
	}
	return nil
}

// checkAliases applies the rules of §4.4 that compare aliases with each
// other and with repo names. An alias equal to a repo's own path would hide
// that repo; one alias that is a prefix of another would make the route of a
// request depend on the order the router tries them in. Prefixes are counted
// by whole segments: /repository/pypi does not cover /repository/pypi-all.
//
// allNames is every repo the file names, enabled or not, so that enabling a
// repo later never turns a valid file into one whose alias hides it.
func checkAliases(repos []*Repo, allNames []string) error {
	type owned struct{ alias, repo string }
	var seen []owned
	for _, r := range repos {
		where := "repos." + r.Name + ".aliases"
		for _, alias := range r.Aliases {
			for _, name := range allNames {
				if alias == "/"+name {
					return fmt.Errorf("%s: %q equals the repo name %q", where, alias, name)
				}
			}
			for _, o := range seen {
				if segmentPrefix(o.alias, alias) || segmentPrefix(alias, o.alias) {
					short, long := o.alias, alias
					if len(alias) < len(o.alias) {
						short, long = alias, o.alias
					}
					return fmt.Errorf("%s: %q is a prefix of %q (repos.%s)", where, short, long, o.repo)
				}
			}
			seen = append(seen, owned{alias, r.Name})
		}
	}
	return nil
}

// segmentPrefix reports whether prefix is path itself or a run of its
// leading segments.
func segmentPrefix(prefix, path string) bool {
	return path == prefix || strings.HasPrefix(path, prefix+"/")
}

// checkRepoListeners refuses a repo listener that names the address of
// another listener of the process (§5.2): the public one, the admin one, or
// another repo's. The second bind would fail at start anyway; saying which
// key collides is what makes the failure readable.
func checkRepoListeners(cfg *Config) error {
	taken := []struct{ field, addr string }{{"listen", cfg.Listen}, {"admin_listen", cfg.AdminListen}}
	for _, r := range cfg.Repos {
		if r.Listen == "" {
			continue
		}
		field := "repos." + r.Name + ".listen"
		for _, t := range taken {
			if sameListen(t.addr, r.Listen) {
				return fmt.Errorf("%s: %q is already the address of %s", field, r.Listen, t.field)
			}
		}
		taken = append(taken, struct{ field, addr string }{field, r.Listen})
	}
	return nil
}

// sameListen reports whether two listen addresses would take the same port:
// the same port on the same host, or on any host when either of them binds
// every interface. Port 0 never collides, since the kernel picks a free port
// for each.
func sameListen(a, b string) bool {
	ha, pa, errA := net.SplitHostPort(a)
	hb, pb, errB := net.SplitHostPort(b)
	if errA != nil || errB != nil || pa != pb || pa == "0" {
		return false
	}
	return ha == hb || anyHost(ha) || anyHost(hb)
}

// anyHost reports whether a listen host binds every interface.
func anyHost(h string) bool {
	if h == "" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsUnspecified()
}

// resolveDefaultRepo checks oci.default_repo (§4.1, §5.2): it names an
// enabled oci repo. With no oci repo enabled there is nothing for it to name
// and it is left empty, unless the user wrote a name, which is then a
// mistake worth stopping for. With oci repos enabled, empty is refused:
// dockerd's registry-mirrors reaches only bare /v2/<name>, and an owner
// nobody chose would be worse than a start that says so.
//
// The built-in value, docker, is not the user's choice: when it names no
// enabled oci repo (docker not listed under repos:, or listed disabled), it
// counts as empty, so that the start asks for the key the user has to write
// instead of refusing a value the user never wrote (defaults first-run spec
// §2.4).
func resolveDefaultRepo(repos []*Repo, name string, userSet bool) (string, error) {
	first := "" // the first enabled oci repo, for the message
	for _, r := range repos {
		if r.Format != FormatOCI {
			continue
		}
		if first == "" {
			first = r.Name
		}
		if r.Name == name {
			return name, nil
		}
	}
	if !userSet {
		name = ""
	}
	switch {
	case name == "" && first == "":
		return "", nil
	case name == "":
		return "", fmt.Errorf("oci.default_repo: required while an oci repo is enabled; name the repo that serves bare /v2/<name>, such as %s", first)
	}
	return "", fmt.Errorf("oci.default_repo: %q is not an enabled oci repo", name)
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

Replace `test/crash/harness_test.go`:

```go
//go:build crash

package crash

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/store"
)

// instance is one run of the real binary over a data directory that outlives
// it: the suite kills it, deletes its index, and starts it again over the same
// store, which is the whole point of the crash tests (spec §13.1).
type instance struct {
	t    *testing.T
	bin  string
	data string
	cfg  string

	cmd    *exec.Cmd
	cancel context.CancelFunc
	addr   string
	admin  string // the loopback admin listener of this run (spec §11.2)
	log    *strings.Builder
	mu     *sync.Mutex
	done   chan struct{}
	dead   bool
}

// newInstance writes the configuration once; every start reuses it.
func newInstance(t *testing.T, upstreamURL string) *instance {
	t.Helper()
	return newInstanceWith(t, fmt.Sprintf(`repos:
  raw:
    format: raw
    upstreams:
      - name: files
        url: %q
        # Long enough that nothing in the suite is a revalidation: what is
        # measured is hits, misses and what survived a kill.
        ttl: 8760h
`, upstreamURL))
}

// newInstanceWith is newInstance for any set of repos: the part of the
// configuration after `repos:` and whatever else a suite needs beside it.
func newInstanceWith(t *testing.T, repos string) *instance {
	t.Helper()
	dir := t.TempDir()
	in := &instance{t: t, bin: binary(t), data: filepath.Join(dir, "data"), cfg: filepath.Join(dir, "kissmirror.yaml")}
	cfg := fmt.Sprintf(`# Generated by test/crash.
listen: "127.0.0.1:0"
# Port 0 for the admin listener too: its default is a fixed 127.0.0.1:8081, and
# two instances — this suite's and whatever else is running on the machine —
# would refuse to start over each other.
admin_listen: "127.0.0.1:0"
data: %q
dashboard: false
shutdown_drain: 0s
log: { level: info, format: json }
%s`, in.data, repos)
	if err := os.WriteFile(in.cfg, []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if in.cmd != nil && !in.dead {
			in.stop()
		}
	})
	return in
}

// start runs the binary and waits until /_health answers 200.
func (in *instance) start() {
	in.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	in.cancel = cancel
	// The suite's data directory is a temporary directory, which on macOS is
	// case-insensitive; the flag is what the e2e harness uses for the same
	// reason.
	cmd := exec.CommandContext(ctx, in.bin, "serve", "--config", in.cfg, "--allow-case-insensitive-fs")
	stderr, err := cmd.StderrPipe()
	if err != nil {
		in.t.Fatal(err)
	}
	// Whatever the binary refuses to start over is on one of the two streams;
	// both are kept, because "it exited before it listened" with an empty log
	// is the least useful failure there is.
	cmd.Stdout = cmd.Stderr
	if err := cmd.Start(); err != nil {
		in.t.Fatalf("%s serve: %v", in.bin, err)
	}
	in.cmd, in.dead = cmd, false
	in.log = &strings.Builder{}
	in.mu = &sync.Mutex{}
	in.done = make(chan struct{})
	type addrs struct{ public, admin string }
	listened := make(chan addrs, 1)
	go func() {
		defer close(in.done)
		sc := bufio.NewScanner(stderr)
		sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
		for sc.Scan() {
			line := sc.Text()
			in.mu.Lock()
			in.log.WriteString(line + "\n")
			in.mu.Unlock()
			var rec struct{ Msg, Addr, Admin string }
			if json.Unmarshal([]byte(line), &rec) == nil && rec.Msg == "listening" {
				select {
				case listened <- addrs{rec.Addr, rec.Admin}:
				default:
				}
			}
		}
	}()
	select {
	case a := <-listened:
		_, port, err := net.SplitHostPort(a.public)
		if err != nil {
			in.t.Fatalf("the listening address %q is not host:port: %v", a.public, err)
		}
		in.addr = "127.0.0.1:" + port
		in.admin = ""
		if a.admin != "" {
			if _, adminPort, err := net.SplitHostPort(a.admin); err == nil {
				in.admin = "127.0.0.1:" + adminPort
			}
		}
	case <-in.done:
		in.t.Fatalf("kissmirror serve exited before it listened:\n%s", in.logs())
	case <-time.After(30 * time.Second):
		in.t.Fatal("kissmirror serve never logged a listening address")
	}
	in.waitHealthy()
}

func (in *instance) waitHealthy() {
	in.t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		resp, err := http.Get(in.url("/_health"))
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return
			}
		}
		if time.Now().After(deadline) {
			in.t.Fatalf("/_health never answered 200: %v\n%s", err, in.logs())
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (in *instance) url(path string) string { return "http://" + in.addr + path }

func (in *instance) logs() string {
	if in.mu == nil {
		return ""
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	return in.log.String()
}

// kill is the crash: SIGKILL, no shutdown, no flush, nothing written that was
// not already durable.
func (in *instance) kill() {
	in.t.Helper()
	if err := in.cmd.Process.Signal(syscall.SIGKILL); err != nil {
		in.t.Fatalf("kill -9: %v", err)
	}
	<-in.done
	_ = in.cmd.Wait()
	in.cancel()
	in.dead = true
}

// stop is the orderly end: SIGTERM, which is what flushes the access stamps
// and the hourly statistics (spec §10). The figures test needs it.
func (in *instance) stop() {
	in.t.Helper()
	if in.dead {
		return
	}
	if err := in.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		in.t.Fatalf("SIGTERM: %v", err)
	}
	select {
	case <-in.done:
	case <-time.After(60 * time.Second):
		in.t.Fatalf("the binary did not stop within a minute of SIGTERM:\n%s", in.logs())
	}
	_ = in.cmd.Wait()
	in.cancel()
	in.dead = true
}

// get fetches one path and returns the body, the cache header and the status.
func (in *instance) get(path string) ([]byte, string, int) {
	in.t.Helper()
	resp, err := http.Get(in.url(path))
	if err != nil {
		in.t.Fatalf("GET %s: %v", path, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		in.t.Fatalf("GET %s: %v", path, err)
	}
	return body, resp.Header.Get("X-KissMirror-Cache"), resp.StatusCode
}

// waitCached asks for a path until the mirror answers from its store. A fill
// publishes its last bytes to the client before it commits the object (the
// rename, the sidecar and the stamp of spec §4.5 follow the body), so a GET
// can return microseconds before the object is in the store, and a request
// that arrives in that window is a second miss rather than a hit. Every
// assertion about what the store holds waits for the commit to have happened.
func (in *instance) waitCached(path string) {
	in.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		_, cache, status := in.get(path)
		if status == http.StatusOK && cache == "hit" {
			return
		}
		if time.Now().After(deadline) {
			in.t.Fatalf("GET %s never became a hit (last answer: %q, status %d)", path, cache, status)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// invalidate marks a held copy stale through the admin API, so that the next
// request revalidates it and the changed upstream file is fetched again
// (spec §11.2). It asks for the walk rather than the index: the store is three
// files and the walk is the answer that does not depend on a rebuild having
// finished.
func (in *instance) invalidate(repo, glob string) {
	in.t.Helper()
	if in.admin == "" {
		in.t.Fatal("the instance did not log an admin listener address: `listening` carries it (spec §11.2)")
	}
	body := fmt.Sprintf(`{"repo":%q,"glob":%q}`, repo, glob)
	req, err := http.NewRequest(http.MethodPost, "http://"+in.admin+"/invalidate?walk=1", strings.NewReader(body))
	if err != nil {
		in.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		in.t.Fatalf("POST /invalidate: %v", err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		in.t.Fatalf("POST /invalidate: status %d: %s", resp.StatusCode, out)
	}
	var res struct {
		Invalidated int `json:"invalidated"`
	}
	if err := json.Unmarshal(out, &res); err != nil {
		in.t.Fatalf("POST /invalidate: %v: %s", err, out)
	}
	if res.Invalidated == 0 {
		in.t.Fatalf("POST /invalidate %s %s invalidated nothing: %s", repo, glob, out)
	}
}

// metrics is one /_metrics scrape, parsed into series → value.
func (in *instance) metrics() map[string]float64 {
	in.t.Helper()
	resp, err := http.Get(in.url("/_metrics"))
	if err != nil {
		in.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		in.t.Fatal(err)
	}
	return parseMetrics(string(b))
}

func parseMetrics(text string) map[string]float64 {
	out := map[string]float64{}
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		i := strings.LastIndexAny(line, " \t")
		if i < 0 {
			continue
		}
		var v float64
		if _, err := fmt.Sscanf(strings.TrimSpace(line[i+1:]), "%g", &v); err != nil {
			continue
		}
		out[strings.TrimSpace(line[:i])] = v
	}
	return out
}

// metric sums the series of one family whose label text contains every one of
// the given fragments, e.g. metric(m, "kissmirror_client_requests_total",
// `result="hit"`).
func metric(m map[string]float64, name string, contains ...string) float64 {
	var sum float64
	for series, v := range m {
		if !strings.HasPrefix(series, name+"{") && series != name {
			continue
		}
		ok := true
		for _, c := range contains {
			if !strings.Contains(series, c) {
				ok = false
				break
			}
		}
		if ok {
			sum += v
		}
	}
	return sum
}

// object is one sidecar and the file it describes.
type object struct {
	meta     *store.Meta
	path     string // the object's path on disk
	metaPath string // the sidecar's path on disk
}

// walkStore reads every sidecar under meta/ and pairs it with its object. It
// is the store's own truth (spec §4.1: the sidecar is the truth), read from
// outside the process, which is what a crash test must do.
func walkStore(t *testing.T, data string) []object {
	t.Helper()
	var out []object
	metaRoot := filepath.Join(data, "meta")
	err := filepath.WalkDir(metaRoot, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(p, ".json") {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		m, err := store.DecodeMeta(b)
		if err != nil {
			return fmt.Errorf("%s: %w", p, err)
		}
		rel, err := filepath.Rel(metaRoot, p)
		if err != nil {
			return err
		}
		out = append(out, object{
			meta:     m,
			path:     filepath.Join(data, "objects", strings.TrimSuffix(rel, ".json")),
			metaPath: p,
		})
		return nil
	})
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("walking %s: %v", metaRoot, err)
	}
	return out
}

// hashFile is the sha256 of a file on disk, as the sidecar records it. ok is
// false when the object is not there at all: a sidecar without an object is a
// legal state after a kill between steps 2 and 3 of the commit protocol (the
// sidecar is renamed into place before the object, spec §4.5), and the caller
// then has something to assert — that the mirror refetches — rather than a
// reason to fail.
func hashFile(t *testing.T, path string) (sum string, size int64, ok bool) {
	t.Helper()
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return "", 0, false
	}
	if err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return hex.EncodeToString(h.Sum(nil)), n, true
}

func sha256Of(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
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

// eventually polls cond until it holds or ten seconds pass. The suite never
// sleeps to synchronise: it waits for the effect it needs.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("waited 10s for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
```

Replace `test/bench/loadgen/integration_test.go`:

```go
//go:build bench

// The load generator against the real binary, on loopback, for three seconds.
// It is behind the `bench` tag because it needs bin/kissmirror: the unit tests
// above run everywhere, this one runs where `make build` has run.
//
//	go test -tags bench ./test/bench/...
//
// What it proves is the contract the cloud bench rests on: the seed phase
// really fills the cache through the mirror (miss, then hit), the run phase
// only ever sees hits, and what the clients counted is what the mirror's own
// counters say. A figure is not asserted — three seconds on a laptop is not a
// measurement, and `make bench` is where a human reads one.
package main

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
	"strings"
	"sync"
	"testing"
	"time"
)

func TestSeedAndRunAgainstTheBinary(t *testing.T) {
	bin := mirrorBinary(t)
	dir := t.TempDir()
	tree := filepath.Join(dir, "tree")

	m := &manifest{V: manifestVersion, Seed: 3,
		Small: classSpec{Count: 40, Size: 4 << 10}, Large: classSpec{Count: 2, Size: 1 << 20}}
	for i := range m.Small.Count {
		m.Files = append(m.Files, seedie{Path: fmt.Sprintf("small/%06d.bin", i), Size: m.Small.Size, Class: classSmall})
	}
	for i := range m.Large.Count {
		m.Files = append(m.Files, seedie{Path: fmt.Sprintf("large/%04d.bin", i), Size: m.Large.Size, Class: classLarge})
	}
	if err := generate(tree, m, io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := writeManifest(tree, m); err != nil {
		t.Fatal(err)
	}

	upstream, addr, err := serveTree(tree, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { upstream.Close() })

	mirrorAddr := serve(t, bin, dir, "http://"+addr+"/")
	mirror := "http://" + mirrorAddr + "/bench/"

	// Seed: every file pulled once, then a sample re-checked. This is the
	// assertion that the bench measures hits and not a proxy.
	rep, err := fill(context.Background(), mirror, m, 4, 4, time.Minute, false, testWriter{t})
	if err != nil {
		t.Fatalf("fill: %v", err)
	}
	if rep.Misses != len(m.Files) {
		t.Errorf("fill: %d misses over %d files; a first fill misses every one", rep.Misses, len(m.Files))
	}
	if rep.Bytes != m.bytes() {
		t.Errorf("fill: %d bytes, want %d", rep.Bytes, m.bytes())
	}

	// Run: three seconds, four clients, the default mix. The mirror's counters
	// are read here as well as by the run itself: see the assertion below.
	before, err := scrape(metricsURL(mirror), false)
	if err != nil {
		t.Fatalf("scrape: %v", err)
	}
	res, err := load(context.Background(), loadOptions{
		Mirror: mirror, Manifest: m, Pools: m.byClass(), Clients: 4, Duration: 3 * time.Second,
		Mix: mix{Small: 90, Large: 10}, Seed: 1, Timeout: time.Minute, Label: "loopback",
		MetricsURL: metricsURL(mirror), Scrape: true,
	}, testWriter{t})
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if res.Total.Requests == 0 {
		t.Fatal("the run made no request")
	}
	if res.Total.Errors != 0 {
		t.Fatalf("%d errors in a run against a filled cache: %v", res.Total.Errors, res.ErrorSamples)
	}
	// The mix is a share of the clients (90:10 over four clients is three and
	// one), so both classes are exercised for the whole run rather than one of
	// them for the first second.
	if res.Classes[classSmall].Clients != 3 || res.Classes[classLarge].Clients != 1 {
		t.Errorf("90:10 over 4 clients gave %d small and %d large clients, want 3 and 1",
			res.Classes[classSmall].Clients, res.Classes[classLarge].Clients)
	}
	if res.Classes[classSmall].Requests == 0 || res.Classes[classLarge].Requests == 0 {
		t.Errorf("the mix served %d small and %d large requests; both classes must be exercised",
			res.Classes[classSmall].Requests, res.Classes[classLarge].Requests)
	}
	if res.Total.P50Seconds <= 0 || res.Total.P99Seconds < res.Total.P50Seconds {
		t.Errorf("percentiles are not ordered: p50 %v, p99 %v", res.Total.P50Seconds, res.Total.P99Seconds)
	}

	// The mirror's own counters over the same window: the seed's re-checks
	// are outside it, so the mirror counts at least what the clients did and
	// no more than the run plus the scrapes' own bookkeeping. It records a
	// request when its handler finishes, which can be a moment after the
	// client saw the last byte (and, for a request the deadline cut, after
	// the client gave up), so the run's own scrape at the deadline may be a
	// few requests short of the clients' figure; the assertion polls until
	// the mirror has caught up instead of reading it at one instant.
	if len(res.MetricsTotals) == 0 {
		t.Fatal("the run scraped no metrics")
	}
	families := []string{"kissmirror_client_requests_total", "kissmirror_client_response_bytes_total"}
	wantReq, wantBytes := float64(res.Total.Requests), float64(res.Total.Bytes)
	var got, bytesGot float64
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		after, err := scrape(metricsURL(mirror), false)
		if err != nil {
			t.Fatalf("scrape: %v", err)
		}
		d := delta(before, after, families)
		got, bytesGot = total(d, families[0]), total(d, families[1])
		if got >= wantReq && bytesGot >= wantBytes {
			break
		}
		if time.Now().After(deadline) {
			t.Errorf("the mirror counted %.0f requests and %s of body, the clients made %d and read %s",
				got, human(bytesGot), res.Total.Requests, human(wantBytes))
			break
		}
	}
	t.Log(res.Markdown())
}

// serve starts the real binary with a generated configuration whose only repo
// is the raw `bench` repo pointing at the tree server, and returns the address
// it listened on. It is the e2e harness's trick: `listen` names port 0 and the
// port is read from the first log line.
func serve(t *testing.T, bin, dir, upstream string) string {
	t.Helper()
	cfgPath := filepath.Join(dir, "kissmirror.yaml")
	cfg := fmt.Sprintf(`# Generated by the loadgen integration test.
listen: "127.0.0.1:0"
# Port 0 for the admin listener too: its default is a fixed 127.0.0.1:8081, and
# a second instance would refuse to start over the first.
admin_listen: "127.0.0.1:0"
data: %q
dashboard: false
shutdown_drain: 0s
log: { level: info, format: json }
repos:
  bench:
    format: raw
    upstreams:
      - name: tree
        url: %q
        # A year: the seed server is gone by the time the run starts, and a
        # revalidation in the middle of a measurement would measure the
        # upstream.
        ttl: 8760h
`, filepath.Join(dir, "data"), upstream)
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, bin, "serve", "--config", cfgPath, "--allow-case-insensitive-fs")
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
			log.WriteString(line + "\n")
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

	var addr string
	select {
	case a := <-listened:
		_, port, err := net.SplitHostPort(a)
		if err != nil {
			t.Fatalf("the listening address %q is not host:port: %v", a, err)
		}
		addr = "127.0.0.1:" + port
	case <-done:
		t.Fatal("kissmirror serve exited before it listened")
	case <-time.After(30 * time.Second):
		t.Fatal("kissmirror serve never logged a listening address")
	}

	deadline := time.Now().Add(30 * time.Second)
	for {
		resp, err := http.Get("http://" + addr + "/_health")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return addr
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("/_health never answered 200: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// mirrorBinary is what `make build` produced, or KISSMIRROR_BIN. Without it the
// suite skips: the unit tests are what run everywhere.
func mirrorBinary(t *testing.T) string {
	t.Helper()
	if p := os.Getenv("KISSMIRROR_BIN"); p != "" {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("KISSMIRROR_BIN=%s: %v", p, err)
		}
		return p
	}
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		p := filepath.Join(dir, "bin", "kissmirror")
		if _, err := os.Stat(p); err == nil {
			return p
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Skip("bin/kissmirror is missing: run `make build` first (or set KISSMIRROR_BIN)")
		}
		dir = parent
	}
}

// testWriter sends the phases' progress into the test log.
type testWriter struct{ t *testing.T }

func (w testWriter) Write(p []byte) (int, error) {
	w.t.Logf("%s", strings.TrimRight(string(p), "\n"))
	return len(p), nil
}
```

Replace `test/bench/local.sh`:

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

die() { printf '\033[1;31merror:\033[0m %s\n' "$*" >&2; exit 1; }
log() { printf '\033[1;34m[bench]\033[0m %s\n' "$*" >&2; }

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
repos:
  bench:
    format: raw
    upstreams:
      - name: seed
        url: "http://127.0.0.1:$SEED_PORT/"
        ttl: 8760h
CFG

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

log "this is a smoke figure on this machine, not the published one (bench/results/ holds those)"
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
// listener, and waits for /_health: the demo set, pypi and docker, is what
// answers. A test of another built-in repo names it in listed, and the binary
// is then given a file that lists those repos by their bare names and sets
// nothing else, which is how a user turns one on (defaults first-run spec
// §2.1): the catalogue's definitions and their presets still answer. When a
// default listener is taken, the file also carries movedListeners; the port
// the binary took is read from its log either way.
func start(t *testing.T, listed ...string) *instance {
	t.Helper()
	bin := binary(t)
	data := t.TempDir()
	args := []string{"serve", "--data", data, "--allow-case-insensitive-fs"}
	var file strings.Builder
	// The binary refuses to start when a listener is taken, and with no
	// configuration file neither can be moved.
	for _, addr := range []string{defaultListen, defaultAdminListen} {
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			t.Logf("%s is taken (%v): the listeners move to free ports through a configuration file "+
				"that sets nothing else", addr, err)
			file.WriteString(movedListeners)
			break
		}
		ln.Close()
	}
	if len(listed) > 0 {
		file.WriteString("repos:\n")
		for _, name := range listed {
			file.WriteString("  " + name + ":\n")
		}
	}
	if file.Len() > 0 {
		cfg := filepath.Join(t.TempDir(), "kissmirror.yaml")
		if err := os.WriteFile(cfg, []byte(file.String()), 0o600); err != nil {
			t.Fatal(err)
		}
		args = append(args, "--config", cfg)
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

Replace `test/live/npm_test.go`:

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
	in := start(t, "npm")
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

Replace `bench/scaleway/run.sh`:

```bash
#!/usr/bin/env bash
# KissMirror Scaleway benchmark: one server, one load-generating client.
#
#   bench/scaleway/run.sh build      cross-compile kissmirror and loadgen for linux/amd64
#   bench/scaleway/run.sh up         terraform apply (asks; YES=1 skips the prompt)
#   bench/scaleway/run.sh provision  mount the volume, push the binaries, write the config and the
#                                    self-signed certificate, start the service, wait for /_health
#   bench/scaleway/run.sh seed       generate the tree on the client and fill the mirror's cache through it
#   bench/scaleway/run.sh bench      the measurement: plain HTTP, then HTTPS (HTTPS=0 skips the second leg)
#   bench/scaleway/run.sh report     out/run-<ts>/results.md from the captured data (RECORD=1 also
#                                    writes bench/results/<version>-<date>.md, from the run's own
#                                    run.env, suffixed -2, -3, … rather than overwriting)
#   bench/scaleway/run.sh all        build up provision seed bench report
#   bench/scaleway/run.sh down       terraform destroy (asks; YES=1 skips the prompt)
#
# Tunables (environment): YES=1 (no terraform prompt), HTTPS=0 (skip the TLS leg),
# RECORD=1 (write bench/results/<version>-<date>.md), CLIENTS (200), DURATION (60s),
# SMALL (10000), SMALL_SIZE (4KiB), LARGE (8), LARGE_SIZE (512MiB), MIX (90:10),
# SEED (1), CONCURRENCY (32, the fill's parallelism).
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
CLIENTS="${CLIENTS:-200}"
DURATION="${DURATION:-60s}"
SMALL="${SMALL:-10000}"
SMALL_SIZE="${SMALL_SIZE:-4KiB}"
LARGE="${LARGE:-8}"
LARGE_SIZE="${LARGE_SIZE:-512MiB}"
MIX="${MIX:-90:10}"
SEED="${SEED:-1}"
CONCURRENCY="${CONCURRENCY:-32}"
HTTPS="${HTTPS:-1}"
RECORD="${RECORD:-0}"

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
  ls -la "$OUT/kissmirror-linux-amd64" "$OUT/loadgen-linux-amd64"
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
  log "provisioned: mirror http://$SERVER_IP:$HTTP_PORT/bench/, seed tree will be served on $CLIENT_IP:$SEED_PORT"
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
  log "client: generating $SMALL x $SMALL_SIZE and $LARGE x $LARGE_SIZE, then filling the mirror's cache"
  rssh "$CLIENT_IP" bash -s -- "$SEED_PORT" "$SERVER_IP" "$HTTP_PORT" "$SMALL" "$SMALL_SIZE" "$LARGE" "$LARGE_SIZE" "$SEED" "$CONCURRENCY" <<'REMOTE'
set -euo pipefail
cd /root/bench
loadgen seed \
  --tree /root/bench/tree \
  --listen ":$1" \
  --mirror "http://$2:$3/bench/" \
  --small "$4" --small-size "$5" --large "$6" --large-size "$7" \
  --seed "$8" --concurrency "$9" \
  --out /root/bench/seed.json
df -h /
REMOTE
  log "seeded"
}

# capture_start <leg>: sar (network) and iostat (the store's volume) on the
# server for the whole leg, so that a figure that fell short can be read
# against the link and the disk.
capture_start() {
  local leg="$1"
  rssh "$SERVER_IP" "nohup sar -n DEV 5 > /root/sar-$leg.log 2>&1 & echo \$! > /root/sar.pid; nohup iostat -dxm 10 > /root/iostat-$leg.log 2>&1 & echo \$! > /root/iostat.pid" >/dev/null
}

capture_stop() { # capture_stop <dir> <leg>
  local dir="$1" leg="$2"
  # Single quotes on purpose: the pid files are read on the instance.
  # shellcheck disable=SC2016
  rssh "$SERVER_IP" 'kill "$(cat /root/sar.pid)" 2>/dev/null || true; kill "$(cat /root/iostat.pid)" 2>/dev/null || true' || true
  rscp "root@$SERVER_IP:/root/sar-$leg.log" "$dir/sar-$leg.log" 2>/dev/null || true
  rscp "root@$SERVER_IP:/root/iostat-$leg.log" "$dir/iostat-$leg.log" 2>/dev/null || true
}

snapshot_metrics() { # snapshot_metrics <dir> <leg> <before|after>
  local dir="$1" leg="$2" when="$3" url
  url="$(local_url "$leg")/_metrics"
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
  if [ "$name" = https ]; then insecure="--insecure"; fi
  snapshot_metrics "$dir" "$name" before
  capture_start "$name"
  # A failing loadgen (or a broken ssh) ends the script under `set -e` and
  # `pipefail`, and sar and iostat would then keep running on the server for
  # the rest of the day. The trap stops them whatever happens; the normal path
  # clears it and stops them itself.
  # shellcheck disable=SC2064  # expanded now on purpose: the trap names this leg
  trap "capture_stop '$dir' '$name'" EXIT
  log "leg $name: $CLIENTS clients, $DURATION, mix $MIX (by client) against $url"
  # shellcheck disable=SC2086
  rssh "$CLIENT_IP" "cd /root/bench && loadgen run --tree /root/bench/tree --mirror '$url' \
    --clients $CLIENTS --duration $DURATION --mix '$MIX' --label $name $insecure \
    --out /root/bench/results-$name.json" | tee "$dir/$name.log"
  trap - EXIT
  capture_stop "$dir" "$name"
  snapshot_metrics "$dir" "$name" after
  rscp "root@$CLIENT_IP:/root/bench/results-$name.json" "$dir/results-$name.json"
}

cmd_bench() {
  hosts
  local ts dir
  ts=$(date +%Y%m%d-%H%M%S); dir="$OUT/run-$ts"; mkdir -p "$dir"
  log "run directory $dir"
  rscp "root@$CLIENT_IP:/root/bench/seed.json" "$dir/seed.json" 2>/dev/null || die "no seed on the client: run '$0 seed' first"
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
    echo "mix=$MIX"
    echo "small=$SMALL"
    echo "small_size=$SMALL_SIZE"
    echo "large=$LARGE"
    echo "large_size=$LARGE_SIZE"
    echo "https=$HTTPS"
  } > "$dir/run.env"

  # The service is on the HTTP listener after provision; a re-run of `bench`
  # may find it on the TLS one, so the leg is always switched explicitly.
  switch_leg http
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
  *) sed -n '2,34p' "$0"; exit 2 ;;
esac
```

Replace `demo/kissmirror.yaml`:

```yaml
# KissMirror's configuration for the demo (demo/compose.yaml mounts it at
# /etc/kissmirror.yaml). It lists the built-in repos the workloads use, by
# name and with nothing changed, because the demo shows the product as it
# ships, plus one raw repo of its own: pypi for the pypi workload, and for the
# oci workload docker, then ghcr, quay, gcr and ecr-public, which
# demo/buildkitd.toml mirrors. A built-in repo exists only once it is listed
# here (`kissmirror presets` shows them all).
#
# The admin listener stays on the container's loopback (the default); the
# runner reaches it with `docker exec` to invalidate the repos before Act 3.

# errors: the container's log holds what went wrong and nothing else, so that
# after a failed act `docker logs kissmirror-demo` is short enough to read.
log: { level: info, format: json, requests: errors }

repos:
  pypi:
  docker:
  ghcr:
  quay:
  gcr:
  ecr-public:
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

Replace `demo/runner/preflight.go`:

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
	return fmt.Errorf("KissMirror has no repo %q: demo/kissmirror.yaml must list it under repos:", repo)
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

Replace `contrib/docker/Dockerfile`:

```dockerfile
# KissMirror as a container (spec §11.6): a static binary on `scratch`, with
# the CA certificates it needs to reach an HTTPS upstream and nothing else.
#
# Build from the repository root:
#   docker build -f contrib/docker/Dockerfile -t kissmirror:dev .
#   docker run --rm -p 8080:8080 -v kissmirror-data:/data kissmirror:dev
#
# The admin listener stays inside the container on purpose: it has no
# authentication (spec §11.1), so it is reached with `docker exec` or by
# publishing it to loopback alone (-p 127.0.0.1:8081:8081).

FROM golang:1.26 AS build
WORKDIR /src

# The module files first, so that a change to the source does not re-download
# the dependencies.
COPY go.mod go.sum ./
RUN go mod download

COPY . .

# VERSION is what `kissmirror version`, the dashboard and
# kissmirror_build_info report. The Makefile passes the same value:
#   docker build --build-arg VERSION=$(git describe --tags --always) ...
ARG VERSION=dev
# CGO off makes the binary static, which is what `scratch` requires; the
# SQLite driver is modernc's, pure Go, so nothing is lost.
ENV CGO_ENABLED=0
RUN go build -trimpath \
      -ldflags "-s -w -X github.com/jonhicks/kissmirror/internal/buildinfo.Version=${VERSION}" \
      -o /kissmirror ./cmd/kissmirror

# The mount point, owned by the runtime user. Docker seeds a fresh named volume
# from what the image holds at that path, ownership included; a VOLUME over a
# path the image does not hold is created root-owned, and the container then
# cannot write its own store. So the directory is made here and copied below.
RUN mkdir -p /data && chown 65532:65532 /data

FROM scratch

# Upstreams are HTTPS: without these the first fetch fails to verify.
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build /kissmirror /kissmirror

# The store, the sidecars and the index live here; it is a volume so that a
# new image does not throw the cache away. The COPY must come before VOLUME:
# that is what a new volume is seeded from.
COPY --from=build --chown=65532:65532 /data /data
VOLUME ["/data"]
EXPOSE 8080

# A non-root numeric user: `scratch` has no /etc/passwd, so the id is written
# out. A named volume inherits /data's ownership from the image (above), so it
# is writable; a bind mount does not, and needs `chown 65532 <dir>` on the host.
#
# On a shared filesystem — a NAS export, a volume the mirror is a minor tenant
# of — set `cleanup.max_size`: without it only the free-space rule applies, and
# a disk that something else filled makes it delete the whole cache to no
# effect (spec §10, rule 3).
USER 65532:65532

# No configuration file: the built-in defaults serve the demo set, /pypi/ from
# pypi.org and /v2/ from Docker Hub. Mount one over /etc/kissmirror.yaml and
# add --config to override (`kissmirror init` prints a starter).
ENTRYPOINT ["/kissmirror"]
CMD ["serve", "--data", "/data"]
```

Replace `contrib/systemd/kissmirror.service`:

```ini
[Unit]
Description=KissMirror, a pull-through cache for package repositories
Documentation=https://github.com/jonhicks/kissmirror
# The cache is useless before the network and must not delay it either.
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
# Create the user and the data directory before the first start:
#   useradd --system --home-dir /var/lib/kissmirror --shell /usr/sbin/nologin kissmirror
#   install -d -o kissmirror -g kissmirror -m 0750 /var/lib/kissmirror
User=kissmirror
Group=kissmirror
# No --config: the built-in defaults serve the demo set, /pypi/ from pypi.org
# and /v2/ from Docker Hub, and a unit that names a file which does not exist
# fails at start (`kissmirror init` prints a starter). To configure the
# instance, write /etc/kissmirror/kissmirror.yaml and add the flag with a
# drop-in, which survives an upgrade of this file:
#
#   systemctl edit kissmirror
#   [Service]
#   ExecStart=
#   ExecStart=/usr/local/bin/kissmirror serve --config /etc/kissmirror/kissmirror.yaml --data /var/lib/kissmirror
#
# On a shared filesystem — /var/lib on a volume the mirror is a minor tenant of
# — set `cleanup.max_size` in that file: without it only the free-space rule
# applies, and a disk that something else filled makes cleanup delete the whole
# cache to no effect (spec §10, rule 3).
ExecStart=/usr/local/bin/kissmirror serve --data /var/lib/kissmirror
# No ExecReload: `serve` handles SIGINT and SIGTERM only (spec §11.1), and
# SIGHUP's default action kills a Go process — `systemctl reload` would be a
# crash followed by Restart=on-failure. A configuration change is a restart.

# A cache that stops serving is an outage for every build on the network, so
# it comes back; a configuration error exits non-zero and keeps coming back
# slowly rather than in a loop.
Restart=on-failure
RestartSec=5s

# SIGTERM is the orderly shutdown of spec §11.1: /_health answers 503 for
# shutdown_drain while requests are still served, then the listener closes and
# what is in flight is given 30 seconds. TimeoutStopSec must outlast both, or
# systemd would SIGKILL the process in the middle of a download and leave a
# temporary file behind: drain (10s by default) + grace (30s) + 10s of margin.
KillSignal=SIGTERM
KillMode=mixed
TimeoutStopSec=50s

# Many concurrent downloads mean many descriptors: one per client connection,
# one per upstream connection and one per file being written.
LimitNOFILE=65536

# The process needs its data directory and nothing else.
StateDirectory=kissmirror
WorkingDirectory=/var/lib/kissmirror
ReadWritePaths=/var/lib/kissmirror

# Hardening. Nothing here is required for KissMirror to work; all of it is
# what a cache that answers anonymous requests from the whole network should
# not be able to do if it is ever taken over.
NoNewPrivileges=yes
PrivateTmp=yes
PrivateDevices=yes
ProtectSystem=strict
ProtectHome=yes
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectControlGroups=yes
ProtectClock=yes
ProtectHostname=yes
ProtectProc=invisible
RestrictNamespaces=yes
RestrictRealtime=yes
RestrictSUIDSGID=yes
RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX
LockPersonality=yes
MemoryDenyWriteExecute=yes
SystemCallArchitectures=native
SystemCallFilter=@system-service
SystemCallErrorNumber=EPERM
# Credentials for private upstreams belong here, read by password_file or
# token_file in the configuration; never in the unit's environment, where
# `systemctl show` prints them.
# LoadCredential=upstream-token:/etc/kissmirror/upstream-token

[Install]
WantedBy=multi-user.target
```

- [ ] **Step 4: Run the tests**

Run: `gofmt -l . ; go vet ./... && CGO_ENABLED=1 go test -race -count=1 ./internal/config/ ./cmd/kissmirror/`
Expected: `gofmt` prints nothing, `vet` is silent, PASS.

- [ ] **Step 5: Commit**

```bash
git add bench/scaleway/run.sh cmd/kissmirror/client_config_cmd_test.go cmd/kissmirror/config_cmd_test.go cmd/kissmirror/serve_cmd.go cmd/kissmirror/serve_cmd_test.go cmd/kissmirror/serve_npm_test.go cmd/kissmirror/serve_oci_test.go contrib/docker/Dockerfile contrib/systemd/kissmirror.service demo/kissmirror.yaml demo/runner/preflight.go internal/config/catalogue.go internal/config/catalogue_test.go internal/config/config.go internal/config/defaults.yaml internal/config/load.go internal/config/load_test.go internal/config/merge_test.go internal/config/npm_test.go internal/config/oci.go internal/config/oci_test.go internal/config/raw.go internal/config/resolve.go internal/config/resolve_test.go internal/config/show.go internal/config/show_test.go test/bench/loadgen/integration_test.go test/bench/local.sh test/crash/harness_test.go test/e2e/instance_test.go test/live/live_test.go test/live/npm_test.go
git commit -m "feat(config,cmd): built-in repos live in a catalogue and exist once listed under repos:, whose user map replaces the default one; the demo set without a file; builtin_repos and catalogue refused with their own sentences, a list-shaped repos:, a new name without a format and a changed built-in format refused readably with the closest built-in name; config show without builtin_repos; serve logs the active repos first; every harness, script and the demo list their repos"
```

---

### Task 3: `kissmirror init`

Spec §4 and its §11 amendments. `config.SelectStarter` turns the `--formats` items (format names, catalogue names, `all`) into a selection, `config.RenderStarter` writes the file: a header that repeats the normalised command, `listen` and `data`, every catalogue entry on its own line under a comment naming its format, selected ones as `  name:`, the others as `  # name:`, notes aligned two spaces after the longest `  # name:`, and `oci: { default_repo: … }` when container registries are selected without `docker`. With `all`, `StarterAllWarning()` goes to stderr and above `repos:`. The rendering lives in the config package so that its test loads every output with `Load`: for every format, every catalogue name and `all`, the file resolves to exactly the selection. `golden_test.go` is the `-update` helper both command tasks use.

**Files:**
- Create: `internal/config/starter.go`
- Create: `cmd/kissmirror/init_cmd.go`
- Test: `internal/config/starter_test.go`
- Test: `cmd/kissmirror/golden_test.go`
- Test: `cmd/kissmirror/init_cmd_test.go`
- Test: `cmd/kissmirror/testdata/init.golden`

**Interfaces:**
- Consumes: `Catalogue()`, `CatalogueFormats()` (Task 2).
- Produces: `type StarterSelection struct { Names []string; All bool }`; `func SelectStarter(items []string) (StarterSelection, error)` (nil items: the demo set); `func RenderStarter(sel StarterSelection, command, version string) []byte`; `func StarterAllWarning() string`; the `init` command; in cmd tests, `golden(t *testing.T, name, got string)` with the `-update` flag.

- [ ] **Step 1: Write the failing tests**

Create `internal/config/starter_test.go`:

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
		for _, want := range []string{"formats: pypi, oci", "repos: pypi, docker, ghcr, quay, gcr, mcr, k8s, ecr-public", "or all"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%q: %q lacks %q", items, err, want)
			}
		}
	}
}
```

Create `cmd/kissmirror/golden_test.go`:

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
//	go test ./cmd/kissmirror/ -run 'Presets|Init' -update
//
// then read the diff. A golden file is the reviewable form of an output a
// person reads: the table of `presets`, the file `init` writes.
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

Create `cmd/kissmirror/init_cmd_test.go`:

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
		if code != 2 || out != "" || !strings.Contains(errs, "formats: pypi, oci") || !strings.Contains(errs, "repos: pypi, docker") {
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

Create `cmd/kissmirror/testdata/init.golden`:

```
# KissMirror configuration, written by `kissmirror init` (kissmirror dev).
# `kissmirror presets` lists every built-in repo, its upstream and the hosts it reaches.
# A repo exists once it is listed under repos:; remove the # in front of a name to add it.
listen: ":8080"
data: /var/lib/kissmirror
repos:
  # pypi
  pypi:          # the Python Package Index
  # oci
  docker:        # Docker Hub; the default repo for bare /v2/ paths
  # ghcr:        # GitHub Container Registry
  # quay:        # Red Hat Quay (quay.io)
  # gcr:         # Google Container Registry (gcr.io)
  # mcr:         # Microsoft Container Registry
  # k8s:         # Kubernetes images (registry.k8s.io)
  # ecr-public:  # Amazon ECR Public Gallery
  # npm
  # npm:         # the public npm registry
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./internal/config/ ./cmd/kissmirror/`
Expected: build failures: `undefined: SelectStarter`, `undefined: RenderStarter`, `undefined: StarterAllWarning` (config) and the cmd package's `unknown command "init"` tests failing to build with them.

- [ ] **Step 3: Write the implementation**

Create `internal/config/starter.go`:

```go
package config

import (
	"bytes"
	"fmt"
	"slices"
	"strings"
)

// The starter file of `kissmirror init` (defaults first-run spec §4). It is
// rendered here rather than in the command, so that this package's tests can
// load every variant with the loader serve uses.

// StarterSelection is the catalogue entries a starter file enables.
type StarterSelection struct {
	Names []string // catalogue names, in catalogue order
	All   bool     // the list held `all`, which carries a warning
}

// SelectStarter reads the items of `init --formats`: a format selects every
// catalogue entry of that format, a catalogue name selects that entry, and
// all selects every entry. nil, no --formats at all, is the demo set that an
// instance without a configuration file serves. An empty list, an empty item
// or an unknown one is refused with the names that are valid.
func SelectStarter(items []string) (StarterSelection, error) {
	cat := Catalogue()
	if items == nil {
		return StarterSelection{Names: slices.Clone(parsed().demo)}, nil
	}
	var sel StarterSelection
	chosen := map[string]bool{}
	if len(items) == 0 {
		return sel, starterError("the list is empty", cat)
	}
	for _, item := range items {
		item = strings.TrimSpace(item)
		if item == "" {
			return StarterSelection{}, starterError("an item is empty", cat)
		}
		if item == "all" {
			sel.All = true
		}
		found := false
		for _, e := range cat {
			if item == "all" || item == e.Format || item == e.Name {
				chosen[e.Name] = true
				found = true
			}
		}
		if !found {
			return StarterSelection{}, starterError(fmt.Sprintf("%q is neither a format nor a built-in repo", item), cat)
		}
	}
	for _, e := range cat {
		if chosen[e.Name] {
			sel.Names = append(sel.Names, e.Name)
		}
	}
	return sel, nil
}

// starterError names what is valid: the formats and the repos in catalogue
// order, then all.
func starterError(what string, cat []CatalogueEntry) error {
	var names []string
	for _, e := range cat {
		names = append(names, e.Name)
	}
	return fmt.Errorf("--formats: %s; formats: %s; repos: %s; or all",
		what, strings.Join(CatalogueFormats(), ", "), strings.Join(names, ", "))
}

// StarterAllWarning is what `init --formats all` says on stderr and above
// repos: in the file: every enabled built-in repo is a path to the internet.
func StarterAllWarning() string {
	return fmt.Sprintf("all %d built-in repos are enabled: each is an anonymous path from this mirror to an upstream; keep the ones you use.", len(Catalogue()))
}

// RenderStarter writes the starter file. command is the command line the
// header names and version the binary's. Every catalogue entry is written,
// grouped by format in catalogue order, the selected ones as "  <name>:" and
// the others commented out, each with its note in one aligned column; so the
// file shows what else exists, and enabling one is removing a "#".
func RenderStarter(sel StarterSelection, command, version string) []byte {
	cat := Catalogue()
	var b bytes.Buffer
	fmt.Fprintf(&b, "# KissMirror configuration, written by `%s` (kissmirror %s).\n", command, version)
	b.WriteString("# `kissmirror presets` lists every built-in repo, its upstream and the hosts it reaches.\n")
	b.WriteString("# A repo exists once it is listed under repos:; remove the # in front of a name to add it.\n")
	b.WriteString("listen: \":8080\"\n")
	b.WriteString("data: /var/lib/kissmirror\n")
	if sel.All {
		b.WriteString("# " + StarterAllWarning() + "\n")
	}
	b.WriteString("repos:\n")

	line := func(e CatalogueEntry) string {
		if slices.Contains(sel.Names, e.Name) {
			return "  " + e.Name + ":"
		}
		return "  # " + e.Name + ":"
	}
	// The notes start two spaces after the longest entry, commented out:
	// the column stays put whichever entries are selected.
	width := 0
	for _, e := range cat {
		width = max(width, len("  # "+e.Name+":"))
	}
	for _, f := range CatalogueFormats() {
		b.WriteString("  # " + f + "\n")
		for _, e := range cat {
			if e.Format == f {
				fmt.Fprintf(&b, "%-*s  # %s\n", width, line(e), e.Note)
			}
		}
	}

	// docker owns bare /v2/ by the defaults' own oci.default_repo; without it
	// an oci selection must name the repo that does (spec §2.4), or the file
	// would not load.
	if !slices.Contains(sel.Names, "docker") {
		for _, e := range cat {
			if e.Format == FormatOCI && slices.Contains(sel.Names, e.Name) {
				fmt.Fprintf(&b, "oci: { default_repo: %s }\n", e.Name)
				break
			}
		}
	}
	return b.Bytes()
}
```

Create `cmd/kissmirror/init_cmd.go`:

```go
package main

import (
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/jonhicks/kissmirror/internal/buildinfo"
	"github.com/jonhicks/kissmirror/internal/config"
)

func init() {
	register("init", "print a starter configuration file", runInit)
}

// runInit prints a starter configuration on stdout (defaults first-run spec
// §4): every built-in repo on its own line, the selected ones enabled. It
// never writes a file, so it can never overwrite one, and it fits scripts,
// Dockerfiles and configuration management alike.
func runInit(args []string, stdout, stderr io.Writer) int {
	const usage = "Usage: kissmirror init [--formats list]"
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	fs.SetOutput(stderr)
	list := fs.String("formats", "", "comma-separated formats, built-in repo names or all; without it, the demo set")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	// nil, the flag absent, is the demo set; the flag given empty is an
	// empty list, which is a mistake rather than a way to ask for nothing.
	// The header names the items as they were used, trimmed and joined by
	// commas: "pypi, oci" pasted back unquoted would be two arguments.
	var items []string
	command := "kissmirror init"
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "formats" {
			items = []string{}
			if strings.TrimSpace(*list) != "" {
				items = strings.Split(*list, ",")
			}
			for i := range items {
				items[i] = strings.TrimSpace(items[i])
			}
			command += " --formats " + strings.Join(items, ",")
		}
	})
	sel, err := config.SelectStarter(items)
	if err != nil {
		fmt.Fprintln(stderr, "kissmirror: init:", err)
		return 2
	}
	if sel.All {
		fmt.Fprintln(stderr, "kissmirror:", config.StarterAllWarning())
	}
	if _, err := stdout.Write(config.RenderStarter(sel, command, buildinfo.Version)); err != nil {
		fmt.Fprintln(stderr, "kissmirror:", err)
		return 1
	}
	return 0
}
```

- [ ] **Step 4: Run the tests**

Run: `gofmt -l . ; go vet ./... && CGO_ENABLED=1 go test -race -count=1 ./internal/config/ ./cmd/kissmirror/`
Expected: `gofmt` prints nothing, `vet` is silent, PASS.

- [ ] **Step 5: Commit**

```bash
git add cmd/kissmirror/golden_test.go cmd/kissmirror/init_cmd.go cmd/kissmirror/init_cmd_test.go cmd/kissmirror/testdata/init.golden internal/config/starter.go internal/config/starter_test.go
git commit -m "feat(config,cmd): kissmirror init prints a starter file on stdout: every built-in repo on its own line with its note, the chosen ones listed, oci.default_repo when registries come without docker, a warning for all; every output loads to exactly its selection"
```

---

### Task 4: `kissmirror presets`

Spec §3. One row per catalogue entry in catalogue order, grouped by format: format, repo, upstream URL, egress hosts (per upstream line) and note, through `text/tabwriter` with trailing spaces trimmed. `--format` keeps one format; `--config` adds an `ON` column (`yes`, `off` for `enabled: false`, empty otherwise) and loads the file as `config check` does, except that no `data` is needed. `writePresets` takes the entries, so that the test covers several upstreams with hand-built ones.

**Files:**
- Create: `cmd/kissmirror/presets_cmd.go`
- Test: `cmd/kissmirror/presets_cmd_test.go`
- Test: `cmd/kissmirror/testdata/presets.golden`

**Interfaces:**
- Consumes: `Catalogue()`, `CatalogueFormats()`, `(*Upstream).EgressHosts()`, `Config.Repos`, `Config.Disabled` (Task 2); `golden` (Task 3).
- Produces: the `presets` command; `writePresets(w io.Writer, entries []config.CatalogueEntry, on func(string) string)`.

- [ ] **Step 1: Write the failing tests**

Create `cmd/kissmirror/presets_cmd_test.go`:

```go
package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/config"
)

// The whole table, from the embedded catalogue alone: no configuration file,
// no data directory (defaults first-run spec §3).
func TestPresets(t *testing.T) {
	code, out, errs := runCLI("presets")
	if code != 0 || errs != "" {
		t.Fatalf("code %d, stderr %q", code, errs)
	}
	golden(t, "presets.golden", out)
	// One row per catalogue entry, each with its egress hosts.
	for _, e := range config.Catalogue() {
		if !strings.Contains(out, e.Name) || !strings.Contains(out, strings.Join(e.EgressHosts(), " ")) {
			t.Errorf("%s: missing or without its hosts:\n%s", e.Name, out)
		}
	}
}

// --format keeps one format's rows; an unknown one names the formats.
func TestPresetsFormat(t *testing.T) {
	code, out, _ := runCLI("presets", "--format", "pypi")
	if code != 0 {
		t.Fatalf("code %d", code)
	}
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if len(lines) != 2 || !strings.HasPrefix(lines[0], "FORMAT") || !strings.HasPrefix(lines[1], "pypi    pypi") {
		t.Errorf("--format pypi:\n%s", out)
	}
	code, out, errs := runCLI("presets", "--format", "npn")
	if code != 2 || out != "" || !strings.Contains(errs, `"npn"`) || !strings.Contains(errs, "pypi, oci") {
		t.Errorf("unknown format: code %d, stdout %q, stderr %q", code, out, errs)
	}
}

// --config adds ON: yes for the repos active in the file, off for those
// listed with enabled: false, nothing otherwise. The file need not name a
// data directory.
func TestPresetsConfig(t *testing.T) {
	path := writeConfig(t, "repos: { pypi: , ghcr: { enabled: false }, tools: { format: raw, upstreams: [ { name: a, url: \"https://x/\" } ] } }\n")
	code, out, errs := runCLI("presets", "--config", path)
	if code != 0 {
		t.Fatalf("code %d, stderr %q", code, errs)
	}
	on := map[string]string{}
	for _, l := range strings.Split(out, "\n")[1:] {
		f := strings.Fields(l)
		switch {
		case len(f) == 0:
		case f[0] == "yes" || f[0] == "off":
			on[f[2]] = f[0]
		default:
			on[f[1]] = ""
		}
	}
	if !strings.HasPrefix(out, "ON ") || on["pypi"] != "yes" || on["ghcr"] != "off" || on["docker"] != "" || len(on) != len(config.Catalogue()) {
		t.Errorf("ON column: %v\n%s", on, out)
	}
	// The file names no data directory. serve and config check need one;
	// presets opens no store, so it reads the file all the same.
	if code, _, errs := runCLI("config", "check", path); code == 0 || !strings.Contains(errs, "data: required") {
		t.Errorf("config check without data: code %d, stderr %q", code, errs)
	}
	// An invalid file is config check's error, with its exit code.
	bad := writeConfig(t, "lisen: x\n")
	code, out, errs = runCLI("presets", "--config", bad)
	_, _, checkErrs := runCLI("config", "check", "--data", "/d", bad)
	if code != 1 || out != "" || errs != checkErrs {
		t.Errorf("bad file: code %d, stdout %q, stderr %q, config check %q", code, out, errs, checkErrs)
	}
}

// An entry with several upstreams takes one line each; the later lines leave
// the entry's own cells empty.
func TestPresetsSeveralUpstreams(t *testing.T) {
	var b bytes.Buffer
	writePresets(&b, []config.CatalogueEntry{{
		Name: "multi", Format: "raw", Note: "two sources",
		Upstreams: []*config.Upstream{{URL: "https://a.example/"}, {URL: "https://b.example/"}},
	}}, nil)
	want := "FORMAT  REPO   UPSTREAM            EGRESS HOSTS  NOTE\n" +
		"raw     multi  https://a.example/  a.example     two sources\n" +
		"               https://b.example/  b.example\n"
	if b.String() != want {
		t.Errorf("got:\n%s\nwant:\n%s", b.String(), want)
	}
}

func TestPresetsUsage(t *testing.T) {
	for _, args := range [][]string{{"presets", "extra"}, {"presets", "--nope"}} {
		if code, _, _ := runCLI(args...); code != 2 {
			t.Errorf("%v: code %d, want 2", args, code)
		}
	}
}
```

Create `cmd/kissmirror/testdata/presets.golden`:

```
FORMAT  REPO        UPSTREAM                       EGRESS HOSTS                                           NOTE
pypi    pypi        https://pypi.org/simple/       pypi.org files.pythonhosted.org                        the Python Package Index
oci     docker      https://registry-1.docker.io/  registry-1.docker.io production.cloudflare.docker.com  Docker Hub; the default repo for bare /v2/ paths
oci     ghcr        https://ghcr.io/               ghcr.io pkg-containers.githubusercontent.com           GitHub Container Registry
oci     quay        https://quay.io/               quay.io                                                Red Hat Quay (quay.io)
oci     gcr         https://gcr.io/                gcr.io storage.googleapis.com                          Google Container Registry (gcr.io)
oci     mcr         https://mcr.microsoft.com/     mcr.microsoft.com                                      Microsoft Container Registry
oci     k8s         https://registry.k8s.io/       registry.k8s.io                                        Kubernetes images (registry.k8s.io)
oci     ecr-public  https://public.ecr.aws/        public.ecr.aws                                         Amazon ECR Public Gallery
npm     npm         https://registry.npmjs.org/    registry.npmjs.org                                     the public npm registry
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./cmd/kissmirror/`
Expected: build failure: `undefined: writePresets`.

- [ ] **Step 3: Write the implementation**

Create `cmd/kissmirror/presets_cmd.go`:

```go
package main

import (
	"bytes"
	"flag"
	"fmt"
	"io"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/jonhicks/kissmirror/internal/config"
)

func init() {
	register("presets", "list the built-in repos and the hosts they reach", runPresets)
}

// runPresets prints the built-in repo catalogue (defaults first-run spec §3):
// what the binary ships, and the hosts each entry reaches, which is the list
// an operator hands to whoever runs the firewall. It reads the embedded
// catalogue alone: no configuration file, no data directory.
func runPresets(args []string, stdout, stderr io.Writer) int {
	const usage = "Usage: kissmirror presets [--format name] [--config file]"
	fs := flag.NewFlagSet("presets", flag.ContinueOnError)
	fs.SetOutput(stderr)
	only := fs.String("format", "", "list the entries of this format only")
	path := fs.String("config", "", "configuration file; adds a column saying which entries it lists")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	entries := config.Catalogue()
	if *only != "" {
		if formats := config.CatalogueFormats(); !slices.Contains(formats, *only) {
			fmt.Fprintf(stderr, "kissmirror: presets: no built-in repo has the format %q; formats: %s\n", *only, strings.Join(formats, ", "))
			return 2
		}
		entries = slices.DeleteFunc(entries, func(e config.CatalogueEntry) bool { return e.Format != *only })
	}
	var on func(string) string
	if *path != "" {
		// Loaded as `config check` loads it, so that an invalid file is the
		// same error; the data directory is optional, since nothing here
		// opens it.
		cfg, err := config.Load(config.Options{Path: *path, DataOptional: true})
		if err != nil {
			fmt.Fprintln(stderr, "kissmirror:", err)
			return 1
		}
		on = func(name string) string {
			switch {
			case cfg.Repo(name) != nil:
				return "yes"
			case slices.Contains(cfg.Disabled, name):
				return "off"
			}
			return ""
		}
	}
	writePresets(stdout, entries, on)
	return 0
}

// writePresets writes the table, grouped by format in catalogue order. An
// entry with several upstreams takes one line per upstream, the entry's own
// cells on the first. on, when not nil, fills a first column ON.
func writePresets(w io.Writer, entries []config.CatalogueEntry, on func(string) string) {
	var b bytes.Buffer
	tw := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
	row := func(cells ...string) {
		if on == nil {
			cells = cells[1:]
		}
		fmt.Fprintln(tw, strings.Join(cells, "\t"))
	}
	row("ON", "FORMAT", "REPO", "UPSTREAM", "EGRESS HOSTS", "NOTE")
	// Grouped by the formats of the entries given, not by CatalogueFormats:
	// they may be a selection, or entries a test built.
	var formats []string
	for _, e := range entries {
		if !slices.Contains(formats, e.Format) {
			formats = append(formats, e.Format)
		}
	}
	for _, f := range formats {
		for _, e := range entries {
			if e.Format != f {
				continue
			}
			state := ""
			if on != nil {
				state = on(e.Name)
			}
			for i, u := range e.Upstreams {
				hosts := strings.Join(u.EgressHosts(), " ")
				if i == 0 {
					row(state, e.Format, e.Name, u.URL, hosts, e.Note)
				} else {
					row("", "", "", u.URL, hosts, "")
				}
			}
		}
	}
	tw.Flush()
	// tabwriter pads every cell but the last of a line, and a line whose
	// last cells are empty would end in spaces.
	for _, line := range strings.SplitAfter(b.String(), "\n") {
		if line != "" {
			io.WriteString(w, strings.TrimRight(line, " \n")+"\n")
		}
	}
}
```

- [ ] **Step 4: Run the tests**

Run: `gofmt -l . ; go vet ./... && CGO_ENABLED=1 go test -race -count=1 ./cmd/kissmirror/`
Expected: `gofmt` prints nothing, `vet` is silent, PASS.

- [ ] **Step 5: Commit**

```bash
git add cmd/kissmirror/presets_cmd.go cmd/kissmirror/presets_cmd_test.go cmd/kissmirror/testdata/presets.golden
git commit -m "feat(cmd): kissmirror presets lists the built-in repos with their upstreams, the hosts they reach and their notes; --format keeps one format, --config marks what a file lists"
```

---

### Task 5: The dashboard: last used, idle, the summary and the built-in repos not listed

Spec §5 and its §11 amendments. `/_status` gains `last_used` (null when the repo holds nothing) and `idle`; `Build` decides once whether the last use is known (the live index ready and a snapshot of a complete pass), and both the document and the page read that one flag (`LastUseKnown`, not in the JSON). A configured repo is idle when its last use, or the process start when it holds nothing, is more than `IdleAfter` (7 days) ago; a repo gone from the configuration is never idle. The page opens the repo section with a summary table (name linking to the card, format, upstream health, files, size, 24-hour hit ratio, last used), puts idle cards in one closed `<details>` after the others, and ends with a closed `<details>` of the catalogue entries not listed, each with the line to add (and, when no oci default repo is active, the `oci: { default_repo: … }` line, each saying where it goes). No script is added; the style rules are scoped to the new elements. `serve` passes `config.Catalogue()` to the dashboard: this is `serve_cmd.go`'s final version.

The summary links to cards inside a closed `<details>` work in current browsers (the fragment opens it); nothing here needs a script, and none must be added for it.

**Files:**
- Replace: `internal/dashboard/status.go`
- Replace: `internal/dashboard/page.go`
- Replace: `internal/dashboard/page.tmpl`
- Replace: `internal/dashboard/style.go`
- Replace: `cmd/kissmirror/serve_cmd.go`
- Test: `internal/dashboard/status_test.go`
- Test: `internal/dashboard/overview_test.go`
- Test: `internal/dashboard/style_test.go`
- Test: `cmd/kissmirror/serve_defaults_test.go`

**Interfaces:**
- Consumes: `workers.RepoFigures.LastUsed` (Task 1); `config.CatalogueEntry`, `Config.Disabled`, `Config.OCI.DefaultRepo` (Task 2).
- Produces: `dashboard.Deps.Catalogue []config.CatalogueEntry` (nil: no list); `const IdleAfter = 7 * 24 * time.Hour`; `RepoDoc.LastUsed *time.Time` (`last_used`), `RepoDoc.Idle bool` (`idle`); `StatusDoc.LastUseKnown bool` (`json:"-"`).

- [ ] **Step 1: Write the failing tests**

Replace `internal/dashboard/status_test.go`:

```go
package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/metrics"
)

func TestBuildHeader(t *testing.T) {
	deps, _ := testDeps(t)
	doc := Build(deps)

	if doc.V != StatusVersion {
		t.Errorf("v = %d, want %d", doc.V, StatusVersion)
	}
	if doc.UptimeSeconds != 90*60 {
		t.Errorf("uptime %v", doc.UptimeSeconds)
	}
	if !doc.IndexReady || doc.LowDisk {
		t.Errorf("index_ready %v, low_disk %v", doc.IndexReady, doc.LowDisk)
	}
	if doc.DownloadsInFlight != 2 {
		t.Errorf("downloads_in_flight %d", doc.DownloadsInFlight)
	}
	if doc.Store.Bytes != 3<<30 || doc.Store.MaxBytes != 100<<30 || doc.Store.DiskFreeBytes != 40<<30 {
		t.Errorf("store %+v", doc.Store)
	}
	if doc.FiguresAt == nil || !doc.FiguresAt.Equal(testTime.Add(-20*time.Second)) {
		t.Errorf("figures_at %v", doc.FiguresAt)
	}
	if len(doc.Events) != 2 || doc.Events[0].Message != "the breaker opened" {
		t.Errorf("events %+v", doc.Events)
	}
}

// The configuration is the list of repos, so a repo that has never held an
// object still appears — with zeroes, which is the answer to "why is nothing
// being cached?".
func TestBuildListsEveryConfiguredRepo(t *testing.T) {
	deps, _ := testDeps(t)
	doc := Build(deps)
	if len(doc.Repos) != 2 || doc.Repos[0].Name != "pypi" || doc.Repos[1].Name != "tools" {
		t.Fatalf("repos %+v", doc.Repos)
	}
	tools := doc.Repos[1]
	if tools.Bytes != 0 || tools.Objects != 0 || len(tools.Upstreams) != 1 || tools.Upstreams[0].Name != "up" {
		t.Errorf("tools %+v", tools)
	}
	if tools.Day.HitRatio != -1 {
		t.Errorf("a repo with no traffic has a hit ratio: %v", tools.Day.HitRatio)
	}
	pypi := doc.Repos[0]
	if pypi.Objects != 4211 || pypi.Packages != 317 || len(pypi.TopPackages) != 2 {
		t.Errorf("pypi %+v", pypi)
	}
	if !pypi.Upstreams[0].BreakerOpen || pypi.Upstreams[0].LastError == "" || pypi.Upstreams[0].LastErrorAt == nil {
		t.Errorf("upstream %+v", pypi.Upstreams[0])
	}
}

// The two periods are the stored rows plus the traffic since the last flush,
// and this fixture has no tallies at all — so what it pins is the stored half
// on its own: the figures the workers published, unchanged. The rule for the
// other half is at TestTheDocumentAddsTheTrafficSinceTheLastFlush.
func TestBuildReportsTheFiguresAsPublished(t *testing.T) {
	deps, _ := testDeps(t)
	doc := Build(deps)
	if day := doc.Repos[0].Day; day.ClientRequests != 400 || day.Hits != 300 {
		t.Errorf("day %+v", day)
	}
	if total := doc.Repos[0].Total; total.ClientRequests != 9000 || total.Hits != 8000 {
		t.Errorf("total %+v", total)
	}
	if doc.FiguresAt == nil {
		t.Error("the document does not say how old the figures are")
	}
}

// A repo that has left the configuration still holds objects, and the room
// they take has to be visible before an operator wonders where the disk went.
func TestBuildShowsARepoThatIsNoLongerConfigured(t *testing.T) {
	deps, src := testDeps(t)
	src.snap.Repos = append(src.snap.Repos, RepoFigures{Repo: "gone", Bytes: 7 << 20, Objects: 12})
	doc := Build(deps)
	last := doc.Repos[len(doc.Repos)-1]
	if last.Name != "gone" || last.Configured || last.Bytes != 7<<20 {
		t.Fatalf("%+v", last)
	}
	for _, rd := range doc.Repos[:len(doc.Repos)-1] {
		if !rd.Configured {
			t.Errorf("%s is reported as unconfigured", rd.Name)
		}
	}
}

// Every request reads the published snapshot once. Nothing here may reach the
// index: /_status and / are anonymous (spec §11.3).
func TestBuildReadsTheSnapshotOncePerCall(t *testing.T) {
	deps, src := testDeps(t)
	Build(deps)
	Build(deps)
	if src.reads != 2 {
		t.Fatalf("%d reads for 2 documents", src.reads)
	}
}

// An instance that has just started has no snapshot: the live half must still
// render, because that is when an operator is looking.
func TestBuildWithoutASnapshot(t *testing.T) {
	deps, _ := testDeps(t)
	deps.Source = nil
	doc := Build(deps)
	if doc.FiguresAt != nil {
		t.Errorf("figures_at %v", doc.FiguresAt)
	}
	if len(doc.Repos) != 2 || doc.Repos[0].DownloadsInFlight != 2 {
		t.Errorf("repos %+v", doc.Repos)
	}
	if doc.Store.MaxBytes != 100<<30 {
		t.Errorf("max_bytes %d: it comes from the configuration, not the snapshot", doc.Store.MaxBytes)
	}
}

// Everything may be missing at once: Build is what an operator reads when the
// instance is half up, so it must not panic on a nil anything.
func TestBuildWithNothing(t *testing.T) {
	doc := Build(Deps{})
	if doc.V != StatusVersion || !doc.IndexReady || len(doc.Repos) != 0 {
		t.Fatalf("%+v", doc)
	}
}

func TestBuildSaysTheIndexIsRebuilding(t *testing.T) {
	deps, _ := testDeps(t)
	deps.IndexReady = func() bool { return false }
	if Build(deps).IndexReady {
		t.Fatal("index_ready is true while the index is rebuilding")
	}
}

func TestBuildReportsLowDisk(t *testing.T) {
	deps, _ := testDeps(t)
	deps.Engine = fakeEngine{st: cache.Status{LowDisk: true}}
	if !Build(deps).LowDisk {
		t.Fatal("low_disk is false while the engine is passing through")
	}
}

// Hits over what could have been a hit; a 404 is not a cache failure.
func TestHitRatio(t *testing.T) {
	for _, tc := range []struct {
		c    index.Counters
		want float64
	}{
		{index.Counters{}, -1},
		{index.Counters{NotFound: 10}, -1},
		{index.Counters{Hits: 3, Misses: 1}, 0.75},
		{index.Counters{Hits: 3, Misses: 1, Stale: 2, NotFound: 100}, 0.5},
	} {
		if got := ratio(tc.c); got != tc.want {
			t.Errorf("ratio(%+v) = %v, want %v", tc.c, got, tc.want)
		}
	}
}

// Bytes saved is what was served from the cache instead of crossing the
// egress link (spec §11.3).
func TestBytesSaved(t *testing.T) {
	doc := counters(index.Counters{BytesFromCache: 7, BytesFromUpstream: 3, BytesFetched: 3})
	if doc.BytesSaved != 7 {
		t.Fatalf("bytes_saved %d", doc.BytesSaved)
	}
}

func TestStatusHandler(t *testing.T) {
	deps, _ := testDeps(t)
	h := StatusHandler(deps)

	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/_status", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status %d", w.Code)
	}
	if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("content type %q", ct)
	}
	if cc := w.Header().Get("Cache-Control"); cc != "no-store" {
		t.Errorf("cache-control %q: a cached status is a lie by one interval", cc)
	}
	var doc StatusDoc
	if err := json.Unmarshal(w.Body.Bytes(), &doc); err != nil {
		t.Fatalf("the document is not JSON: %v\n%s", err, w.Body.String())
	}
	if doc.V != 1 {
		t.Errorf(`"v" = %d, want 1`, doc.V)
	}
	// The document is what `admin status` prints: the field names are part of
	// the contract of v1.
	for _, want := range []string{`"v":1`, `"index_ready"`, `"downloads_in_flight"`, `"hit_ratio"`, `"bytes_saved"`, `"top_packages"`, `"hourly"`} {
		if !strings.Contains(w.Body.String(), want) {
			t.Errorf("the document has no %s:\n%s", want, w.Body.String())
		}
	}
}

func TestStatusHandlerHeadAndMethods(t *testing.T) {
	deps, _ := testDeps(t)
	h := StatusHandler(deps)

	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodHead, "/_status", nil))
	if w.Code != http.StatusOK || w.Body.Len() != 0 {
		t.Errorf("HEAD: status %d, %d bytes", w.Code, w.Body.Len())
	}
	// Read-only: every change of state goes through the admin listener.
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/_status", nil))
	if w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") != "GET, HEAD" {
		t.Errorf("POST: status %d, allow %q", w.Code, w.Header().Get("Allow"))
	}
}

// An upstream's last error is a message the client kept; the document must
// carry nothing that could hold a credential (spec §11.5).
func TestStatusNeverCarriesASecret(t *testing.T) {
	deps, _ := testDeps(t)
	deps.Config.Repos[0].Upstreams[0].Auth = &config.Auth{Username: "bot", PasswordEnv: "SECRET_ENV"}
	b, err := json.Marshal(Build(deps))
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"SECRET_ENV", "password", "Authorization", "bot"} {
		if strings.Contains(string(b), bad) {
			t.Errorf("the document carries %q:\n%s", bad, b)
		}
	}
}

// TestTheDocumentAddsTheTrafficSinceTheLastFlush is §13.2 item 9: /_status
// and /_metrics must agree at every instant for this process. The stored rows
// are behind the tallies by however long ago the last flush was; the snapshot
// carries the mark of that flush, and the difference goes on top of the
// all-time row, the 24-hour row and the hour in progress.
func TestTheDocumentAddsTheTrafficSinceTheLastFlush(t *testing.T) {
	deps, src := testDeps(t)
	// The flush that the snapshot's rows were read with saw 9000 requests;
	// 25 more have been answered since, and 5 of those are in no row yet
	// because they were counted after it.
	src.snap.Flushed = map[string]metrics.Counts{"pypi": {ClientRequests: 9000, Hits: 8000}}
	tallies := metrics.NewTallies()
	tallies.Add("pypi", metrics.Counts{ClientRequests: 9025, Hits: 8020, BytesFromCache: 9 << 30})
	deps.Tallies = tallies

	doc := Build(deps)
	pypi := doc.Repos[0]
	if pypi.Total.ClientRequests != 9025 || pypi.Total.Hits != 8020 {
		t.Errorf("all time = %d requests, %d hits, want 9025 and 8020", pypi.Total.ClientRequests, pypi.Total.Hits)
	}
	if pypi.Day.ClientRequests != 425 || pypi.Day.Hits != 320 {
		t.Errorf("24 hours = %d requests, %d hits, want 425 and 320", pypi.Day.ClientRequests, pypi.Day.Hits)
	}
	// The last point held 10 requests and 6 hits; the 25 and 20 since the
	// flush go on top of it.
	last := pypi.Hourly[len(pypi.Hourly)-1]
	if last.ClientRequests != 35 || last.Hits != 26 {
		t.Errorf("the hour in progress = %+v, want 35 requests and 26 hits", last)
	}
	// The snapshot is shared by every reader and must not have been touched.
	if got := src.snap.Repos[0].Hourly[HourlyWindow-1].Counters.ClientRequests; got != 10 {
		t.Errorf("the snapshot's own last hour was changed: %d", got)
	}
	// A repo whose tallies the snapshot has never seen: everything is new.
	tools := doc.Repos[1]
	if tools.Total.ClientRequests != 0 {
		t.Errorf("tools = %d requests, want 0", tools.Total.ClientRequests)
	}
}

// A flush that lands between the two reads makes the difference negative.
// A dashboard showing -3 requests is worse than one that is a second stale.
func TestATallyBehindTheFlushedMarkIsNotNegative(t *testing.T) {
	deps, src := testDeps(t)
	src.snap.Flushed = map[string]metrics.Counts{"pypi": {ClientRequests: 9100, Hits: 8100}}
	tallies := metrics.NewTallies()
	tallies.Add("pypi", metrics.Counts{ClientRequests: 9000, Hits: 8000})
	deps.Tallies = tallies

	pypi := Build(deps).Repos[0]
	if pypi.Total.ClientRequests != 9000 || pypi.Day.ClientRequests != 400 {
		t.Errorf("all time %d, 24 hours %d: the stored rows must stand unchanged",
			pypi.Total.ClientRequests, pypi.Day.ClientRequests)
	}
}

// Without tallies — an instance that is still starting, a test — the document
// is exactly the stored rows.
func TestTheDocumentWithoutTalliesIsTheStoredRows(t *testing.T) {
	deps, _ := testDeps(t)
	pypi := Build(deps).Repos[0]
	if pypi.Total.ClientRequests != 9000 || pypi.Day.ClientRequests != 400 {
		t.Errorf("all time %d, 24 hours %d", pypi.Total.ClientRequests, pypi.Day.ClientRequests)
	}
}

// Docker Hub's pull budget reaches /_status per upstream (OCI spec §7.3):
// the limit, what remains and when it was seen, and nothing at all for an
// upstream that never sent one. What remains is there even at zero, since an
// exhausted budget is the one an operator needs to see.
func TestStatusCarriesTheRateLimit(t *testing.T) {
	deps, _ := testDeps(t)
	seen := testTime.Add(-time.Minute)
	deps.Engine = fakeEngine{st: cache.Status{Repos: []cache.RepoStatus{
		{Name: "pypi", Upstreams: []cache.UpstreamStatus{
			{Name: "hub", RateLimit: 100, RateRemaining: 94, RateLimitAt: seen},
			{Name: "empty", RateLimit: 100, RateRemaining: 0, RateLimitAt: seen},
		}},
		{Name: "tools", Upstreams: []cache.UpstreamStatus{{Name: "up"}}},
	}}}
	doc := Build(deps)
	hub := doc.Repos[0].Upstreams[0]
	if hub.RateLimitLimit != 100 || hub.RateLimitRemaining == nil || *hub.RateLimitRemaining != 94 ||
		hub.RateLimitAt == nil || !hub.RateLimitAt.Equal(seen) {
		t.Errorf("the budget of hub: %+v", hub)
	}
	b, err := json.Marshal(doc.Repos[0].Upstreams)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"ratelimit_limit":100`, `"ratelimit_remaining":94`, `"ratelimit_remaining":0`, `"ratelimit_at":"` + seen.UTC().Format(time.RFC3339)} {
		if !strings.Contains(string(b), want) {
			t.Errorf("the upstreams lack %s:\n%s", want, b)
		}
	}
	b, _ = json.Marshal(doc.Repos[1].Upstreams)
	if strings.Contains(string(b), "ratelimit") {
		t.Errorf("an upstream that sent no budget has one:\n%s", b)
	}
}

// A repo is idle when nobody has read from it for a week (defaults first-run
// spec §5.2): its last use is the latest read of its objects, and a repo that
// holds none counts from the start of the process, so that a fresh install
// folds nothing for its first week. Nothing is idle while the index
// rebuilds, since the last use is then unknown, and a repo gone from the
// configuration is never idle: it is an alert, not a repo to tuck away.
func TestStatusSaysWhichReposAreIdle(t *testing.T) {
	day := 24 * time.Hour
	for _, tc := range []struct {
		name       string
		pypiUsed   time.Time // the pypi repo's last use; tools holds nothing
		uptime     time.Duration
		ready      bool
		pypi, tool bool // the idle flags wanted
	}{
		{"used yesterday", testTime.Add(-day), 90 * time.Minute, true, false, false},
		{"unused for 8 days", testTime.Add(-8 * day), 90 * time.Minute, true, true, false},
		{"exactly 7 days is not yet idle", testTime.Add(-IdleAfter), 90 * time.Minute, true, false, false},
		{"an empty repo after 8 days of uptime", testTime.Add(-day), 8 * day, true, false, true},
		{"an empty repo after 6 days of uptime", testTime.Add(-day), 6 * day, true, false, false},
		{"the index is rebuilding", testTime.Add(-8 * day), 8 * day, false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			deps, src := testDeps(t)
			src.snap.Repos[0].LastUsed = tc.pypiUsed
			deps.Started = testTime.Add(-tc.uptime)
			deps.IndexReady = func() bool { return tc.ready }
			doc := Build(deps)
			pypi, tools := doc.Repos[0], doc.Repos[1]
			if pypi.Idle != tc.pypi || tools.Idle != tc.tool {
				t.Errorf("idle: pypi %v, tools %v; want %v, %v", pypi.Idle, tools.Idle, tc.pypi, tc.tool)
			}
			if pypi.LastUsed == nil || !pypi.LastUsed.Equal(tc.pypiUsed) {
				t.Errorf("pypi last_used = %v, want %v", pypi.LastUsed, tc.pypiUsed)
			}
			if tools.LastUsed != nil {
				t.Errorf("tools last_used = %v, want null: it holds nothing", tools.LastUsed)
			}
		})
	}
}

// Before the first pass there are no figures, so no last use: nothing is
// folded, however long the process has run.
func TestNothingIsIdleWithoutASnapshot(t *testing.T) {
	deps, _ := testDeps(t)
	deps.Source = nil
	deps.Started = testTime.Add(-30 * 24 * time.Hour)
	for _, rd := range Build(deps).Repos {
		if rd.Idle {
			t.Errorf("%s is idle before the first snapshot", rd.Name)
		}
	}
}

func TestARepoNoLongerConfiguredIsNeverIdle(t *testing.T) {
	deps, src := testDeps(t)
	src.snap.Repos = append(src.snap.Repos, RepoFigures{Repo: "gone", Bytes: 7 << 20, Objects: 12, LastUsed: testTime.Add(-30 * 24 * time.Hour)})
	gone := Build(deps).Repos[2]
	if gone.Name != "gone" || gone.Idle || gone.LastUsed == nil {
		t.Fatalf("%+v: an unconfigured repo is an alert, never folded", gone)
	}
}

// last_used is RFC 3339, or null for a repo that holds nothing; idle is
// always there. Both are additions under version 1.
func TestStatusCarriesLastUsedAndIdle(t *testing.T) {
	deps, src := testDeps(t)
	used := testTime.Add(-8 * 24 * time.Hour)
	src.snap.Repos[0].LastUsed = used
	b, err := json.Marshal(Build(deps).Repos)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"last_used":"` + used.Format(time.RFC3339) + `"`, `"idle":true`, `"last_used":null`, `"idle":false`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("the repos lack %s:\n%s", want, b)
		}
	}
}
```

Create `internal/dashboard/overview_test.go`:

```go
package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/config"
)

// block returns the element that starts with open, up to the first closing
// tag after it, or "" when the page has no such element. The page's
// <details> are never nested, so the first </details> is the right one.
func block(body, open, closing string) string {
	i := strings.Index(body, open)
	if i < 0 {
		return ""
	}
	j := strings.Index(body[i:], closing)
	if j < 0 {
		return body[i:]
	}
	return body[i : i+j+len(closing)]
}

// summaryRow is the summary table's row of one repo, or "".
func summaryRow(body, repo string) string {
	table := block(body, `<table class="overview">`, "</table>")
	for _, row := range strings.Split(table, "<tr")[1:] {
		if strings.Contains(row, `href="#repo-`+repo+`"`) {
			return "<tr" + row
		}
	}
	return ""
}

func idleBlock(body string) string { return block(body, `<details class="fold idle">`, "</details>") }
func availableBlock(body string) string {
	return block(body, `<details class="fold available">`, "</details>")
}

// The page opens with one row per repo (defaults first-run spec §5.1), in
// the order of the configuration, each a link to its card: "is everything
// fine?" without scrolling, whatever the number of repos.
func TestTheSummaryTableHasARowPerRepo(t *testing.T) {
	deps, src := testDeps(t)
	src.snap.Repos[0].LastUsed = testTime.Add(-3 * time.Hour)
	body := render(t, deps).Body.String()

	pypi, tools := summaryRow(body, "pypi"), summaryRow(body, "tools")
	if pypi == "" || tools == "" {
		t.Fatalf("the summary table lacks a repo:\n%s", block(body, `<table class="overview">`, "</table>"))
	}
	if strings.Index(body, `href="#repo-pypi"`) > strings.Index(body, `href="#repo-tools"`) {
		t.Error("the rows are not in the order of the configuration")
	}
	if strings.Index(body, `<table class="overview">`) > strings.Index(body, `<section class="repo" id="repo-pypi">`) {
		t.Error("the summary table is not above the cards")
	}
	for _, id := range []string{`id="repo-pypi"`, `id="repo-tools"`} {
		if !strings.Contains(body, id) {
			t.Errorf("no card carries %s: the row's link leads nowhere", id)
		}
	}
	for _, want := range []string{">pypi<", "pypi.org: breaker open", "4 211", "3.0 GiB", "75.0 %", "3h 0m ago"} {
		if !strings.Contains(pypi, want) {
			t.Errorf("the pypi row lacks %q:\n%s", want, pypi)
		}
	}
	// A bad upstream marks the row, in the card badges' own class.
	if !strings.HasPrefix(pypi, `<tr class="warn">`) || !strings.Contains(pypi, `class="badge warn"`) {
		t.Errorf("the row of a repo whose breaker is open is not marked:\n%s", pypi)
	}
	for _, want := range []string{">raw<", "up: up", "never", "—"} {
		if !strings.Contains(tools, want) {
			t.Errorf("the tools row lacks %q:\n%s", want, tools)
		}
	}
	if strings.Contains(tools, "warn") {
		t.Errorf("the row of a healthy repo is marked:\n%s", tools)
	}
}

// Before the first pass, while the index rebuilds, or until the first pass
// after a rebuild, the last use is not known: "never" would be a claim the
// page cannot make.
func TestTheSummarySaysWhenTheLastUseIsNotKnown(t *testing.T) {
	deps, _ := testDeps(t)
	deps.IndexReady = func() bool { return false }
	row := summaryRow(render(t, deps).Body.String(), "tools")
	if strings.Contains(row, "never") || !strings.Contains(row, "unknown") {
		t.Errorf("the tools row while the index rebuilds:\n%s", row)
	}
	// The rebuild has ended but the last snapshot was built during it: its
	// last uses are all zero until the next pass. The page says what
	// /_status says, which calls nothing idle then.
	deps, src := testDeps(t)
	deps.IndexReady = func() bool { return true }
	src.snap.IndexReady = false
	row = summaryRow(render(t, deps).Body.String(), "tools")
	if strings.Contains(row, "never") || !strings.Contains(row, "unknown") {
		t.Errorf("the tools row after a rebuild, before the next pass:\n%s", row)
	}
}

// A repo gone from the configuration keeps its row, marked as its card is,
// and its card is never folded: its objects take room nobody asked for.
func TestARepoNoLongerConfiguredIsMarkedAndNeverFolded(t *testing.T) {
	deps, src := testDeps(t)
	src.snap.Repos = append(src.snap.Repos, RepoFigures{Repo: "gone", Bytes: 7 << 20, Objects: 12, LastUsed: testTime.Add(-30 * 24 * time.Hour)})
	body := render(t, deps).Body.String()
	row := summaryRow(body, "gone")
	if !strings.HasPrefix(row, `<tr class="warn">`) || !strings.Contains(row, "no longer configured") {
		t.Errorf("the row of an unconfigured repo:\n%s", row)
	}
	if strings.Contains(idleBlock(body), `id="repo-gone"`) || !strings.Contains(body, `id="repo-gone"`) {
		t.Error("the card of an unconfigured repo was folded")
	}
}

// Idle cards move into one closed <details> after the others (defaults
// first-run spec §5.2); their rows stay in the summary table.
func TestIdleReposAreFolded(t *testing.T) {
	day := 24 * time.Hour
	for _, tc := range []struct {
		name     string
		pypiUsed time.Duration // ago
		uptime   time.Duration
		ready    bool
		summary  string // "" when nothing is folded
	}{
		{"a repo unused for 8 days", 8 * day, 90 * time.Minute, true, "1 idle repo: pypi"},
		{"a repo used yesterday", day, 90 * time.Minute, true, ""},
		{"an empty repo in the first week", day, 6 * day, true, ""},
		{"an empty repo after a week", day, 8 * day, true, "1 idle repo: tools"},
		{"both", 8 * day, 8 * day, true, "2 idle repos: pypi, tools"},
		{"the index is rebuilding", 8 * day, 8 * day, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			deps, src := testDeps(t)
			src.snap.Repos[0].LastUsed = testTime.Add(-tc.pypiUsed)
			deps.Started = testTime.Add(-tc.uptime)
			deps.IndexReady = func() bool { return tc.ready }
			body := render(t, deps).Body.String()
			folded := idleBlock(body)
			if tc.summary == "" {
				if folded != "" {
					t.Fatalf("something was folded:\n%s", folded)
				}
				return
			}
			if !strings.Contains(folded, "<summary>"+tc.summary+"</summary>") {
				t.Fatalf("the fold does not say %q:\n%s", tc.summary, folded)
			}
			for _, repo := range []string{"pypi", "tools"} {
				inFold := strings.Contains(folded, `id="repo-`+repo+`"`)
				if want := strings.Contains(tc.summary, repo); inFold != want {
					t.Errorf("%s folded: %v, want %v", repo, inFold, want)
				}
				if summaryRow(body, repo) == "" {
					t.Errorf("%s lost its row in the summary table", repo)
				}
			}
			// The cards are folded, not trimmed: the guide is still there.
			if strings.Contains(tc.summary, "pypi") && !strings.Contains(folded, "index-url = http://") {
				t.Error("the folded card lost its content")
			}
			if strings.Contains(body, "No repository is enabled.") {
				t.Error("a page whose repos are all idle says that none is enabled")
			}
			if strings.Contains(folded, "<details open") || strings.Contains(folded, `idle" open`) {
				t.Error("the fold is open")
			}
			fold := strings.Index(body, `<details class="fold idle">`)
			for _, repo := range []string{"pypi", "tools"} {
				if !strings.Contains(tc.summary, repo) && strings.Index(body, `id="repo-`+repo+`"`) > fold {
					t.Errorf("the fold is above the card of %s, which is in use", repo)
				}
			}
		})
	}
}

// catalogue is four built-in repos written by hand: the embedded catalogue is
// the configuration's, and this package's tests do not depend on it.
func catalogue() []config.CatalogueEntry {
	return []config.CatalogueEntry{
		{Name: "pypi", Format: config.FormatPyPI, Note: "the Python Package Index"},
		{Name: "docker", Format: config.FormatOCI, Note: "Docker Hub; the default repo for bare /v2/ paths"},
		{Name: "ghcr", Format: config.FormatOCI, Note: "GitHub Container Registry"},
		{Name: "quay", Format: config.FormatOCI, Note: "Red Hat Quay (quay.io)"},
	}
}

// The built-in repos not listed are at the bottom of the repo section, with
// the line to add (defaults first-run spec §5.3); one listed with enabled:
// false says how to switch it back on instead.
func TestThePageListsTheBuiltinReposNotListed(t *testing.T) {
	deps, _ := testDeps(t)
	deps.Catalogue = catalogue()
	deps.Config.Disabled = []string{"quay"}
	body := render(t, deps).Body.String()
	avail := availableBlock(body)
	if !strings.Contains(avail, "<summary>3 more built-in repos available</summary>") {
		t.Fatalf("the list of built-in repos:\n%s", avail)
	}
	for _, want := range []string{
		">docker<", "Docker Hub; the default repo for bare /v2/ paths", "<code>  docker:</code>",
		">ghcr<", "GitHub Container Registry", "<code>  ghcr:</code>",
		">quay<", "<code>remove enabled: false from repos.quay</code>",
		">oci<",
	} {
		if !strings.Contains(avail, want) {
			t.Errorf("the list lacks %q:\n%s", want, avail)
		}
	}
	if strings.Contains(avail, "<code>  quay:</code>") {
		t.Error("a repo listed with enabled: false is offered as a line to add")
	}
	if strings.Contains(avail, ">pypi<") {
		t.Error("a listed repo is offered as available")
	}
	// No guide link: guides exist for listed repos only.
	if strings.Contains(avail, "/_guides/") {
		t.Errorf("the list links to a guide that does not exist:\n%s", avail)
	}
	if strings.Index(body, `<details class="fold available">`) < strings.LastIndex(body, `id="repo-`) {
		t.Error("the list is not at the bottom of the repo section")
	}
	if strings.Index(body, `<details class="fold available">`) > strings.Index(body, "recent events") {
		t.Error("the list is below the events")
	}
	if strings.Contains(avail, "<details open") || strings.Contains(avail, `available" open`) {
		t.Error("the list is open")
	}
	if strings.Contains(strings.ToLower(body), "<script") {
		t.Error("the page grew a script")
	}
}

// While no oci repo is on, oci.default_repo is unset, and an oci repo other
// than docker does not load without it (defaults first-run spec §2.4): its
// line to add names it too, as `init` writes it, so that the edit the page
// gives is the whole edit. docker needs none: the defaults name it.
func TestTheLineToAddNamesTheDefaultRepo(t *testing.T) {
	deps, _ := testDeps(t)
	deps.Catalogue = catalogue()
	deps.Config.Disabled = []string{"quay"}
	avail := availableBlock(render(t, deps).Body.String())
	for _, want := range []string{
		"<code>  docker:</code></td>",
		"<code>  ghcr:</code> under repos:<br><code>oci: { default_repo: ghcr }</code> at the top level</td>",
		"<code>remove enabled: false from repos.quay</code><br><code>oci: { default_repo: quay }</code> at the top level</td>",
	} {
		if !strings.Contains(avail, want) {
			t.Errorf("no oci repo on: the list lacks %q:\n%s", want, avail)
		}
	}
	// With an oci repo on, default_repo is set and the name alone is the line.
	deps.Config.Repos = append(deps.Config.Repos, &config.Repo{Name: "docker", Format: config.FormatOCI})
	deps.Config.OCI.DefaultRepo = "docker"
	avail = availableBlock(render(t, deps).Body.String())
	if !strings.Contains(avail, "<code>  ghcr:</code></td>") || strings.Contains(avail, "default_repo") {
		t.Errorf("docker on:\n%s", avail)
	}
}

func TestOneMoreBuiltinRepo(t *testing.T) {
	deps, _ := testDeps(t)
	deps.Catalogue = catalogue()[:2]
	if avail := availableBlock(render(t, deps).Body.String()); !strings.Contains(avail, "<summary>1 more built-in repo available</summary>") {
		t.Errorf("one repo left:\n%s", avail)
	}
}

// Without a catalogue, or with every entry listed, there is no list at all.
func TestNoListWithoutBuiltinReposToOffer(t *testing.T) {
	deps, _ := testDeps(t)
	if avail := availableBlock(render(t, deps).Body.String()); avail != "" {
		t.Errorf("a list without a catalogue:\n%s", avail)
	}
	deps.Catalogue = catalogue()[:1]
	if avail := availableBlock(render(t, deps).Body.String()); avail != "" {
		t.Errorf("a list with every entry listed:\n%s", avail)
	}
}

func TestLastUsed(t *testing.T) {
	for _, tc := range []struct {
		ago  time.Duration
		want string
	}{
		{0, "just now"},
		{-time.Minute, "just now"}, // a clock that stepped back
		{30 * time.Second, "just now"},
		{3 * time.Hour, "3h 0m ago"},
		{8 * 24 * time.Hour, "8d 0h ago"},
	} {
		used := testTime.Add(-tc.ago)
		if got := lastUsedString(&used, true, testTime); got != tc.want {
			t.Errorf("%s ago: %q, want %q", tc.ago, got, tc.want)
		}
	}
	if got := lastUsedString(nil, true, testTime); got != "never" {
		t.Errorf("no objects: %q", got)
	}
	if got := lastUsedString(nil, false, testTime); got != "unknown" {
		t.Errorf("figures not in: %q", got)
	}
}
```

Replace `internal/dashboard/style_test.go`:

```go
package dashboard

import (
	"strings"
	"testing"
)

// The two policies differ in form-action alone: the signed-in pages and the
// login page post their forms to this instance, and the public page posts
// nothing anywhere (step-3 spec §5).
func TestTheTwoPoliciesDifferInFormActionAlone(t *testing.T) {
	if !strings.Contains(CSP, "form-action 'none'") || !strings.Contains(CSPForms, "form-action 'self'") {
		t.Fatalf("CSP %q, CSPForms %q", CSP, CSPForms)
	}
	if strings.Replace(CSPForms, "form-action 'self'", "form-action 'none'", 1) != CSP {
		t.Errorf("the policies differ beyond form-action:\n%s\n%s", CSP, CSPForms)
	}
	for _, want := range []string{"default-src 'none'", "frame-ancestors 'none'", "base-uri 'none'"} {
		if !strings.Contains(CSPForms, want) {
			t.Errorf("CSPForms lacks %q", want)
		}
	}
}

// The stylesheet is shared with the admin UI, so it carries the same
// promise as the page: nothing fetched from anywhere, and both themes.
func TestTheStylesheetFetchesNothing(t *testing.T) {
	for _, bad := range []string{"@import", "url(", "</style"} {
		if strings.Contains(strings.ToLower(CSS), bad) {
			t.Errorf("the stylesheet contains %q", bad)
		}
	}
	for _, want := range []string{"prefers-color-scheme: dark", "nav.topbar"} {
		if !strings.Contains(CSS, want) {
			t.Errorf("the stylesheet lacks %q", want)
		}
	}
}

// The list of built-in repos keeps the leading spaces of "  npm:", which
// takes white-space: pre; the rule is scoped to that list, since the admin
// UI draws from this sheet and its inline <code> in a paragraph must still
// wrap on a phone.
func TestPreformattedCodeIsScopedToTheList(t *testing.T) {
	for _, line := range strings.Split(CSS, "\n") {
		if strings.Contains(line, "white-space: pre;") && !strings.HasPrefix(line, "details.available code ") {
			t.Errorf("white-space: pre outside the list of built-in repos: %s", line)
		}
		if strings.HasPrefix(line, "code ") || strings.HasPrefix(line, "code,") {
			t.Errorf("a rule for every <code>: %s", line)
		}
	}
	if !strings.Contains(CSS, "details.available code {") {
		t.Error("the list's code has no rule")
	}
}

func TestOperatorNav(t *testing.T) {
	var names []string
	for _, l := range OperatorNav() {
		if !strings.HasPrefix(l.URL, "/_admin/") {
			t.Errorf("%s links outside the admin UI: %s", l.Name, l.URL)
		}
		names = append(names, l.Name)
	}
	// The order of the step-3 spec §5's top bar; sign out is a form, not a link.
	if got := strings.Join(names, ","); got != "objects,search,blobs,events,cleanup,configuration,guides" {
		t.Errorf("top bar %s", got)
	}
	// A caller may not change the list for everyone else.
	OperatorNav()[0].URL = "/elsewhere"
	if OperatorNav()[0].URL == "/elsewhere" {
		t.Error("OperatorNav returns a shared slice")
	}
}

func TestExportedFormatters(t *testing.T) {
	if HumanBytes(3<<30) != "3.0 GiB" || Count(1234567) != "1 234 567" {
		t.Errorf("HumanBytes %q, Count %q", HumanBytes(3<<30), Count(1234567))
	}
}
```

Create `cmd/kissmirror/serve_defaults_test.go`:

```go
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/config"
)

// With no configuration file, serve is the demo set, pypi and docker, and
// nothing else, and its start-up line says so (defaults first-run spec §10,
// criterion 1). Every request here is answered by the instance itself:
// the pypi root index comes from the local index and /v2/ is the registry's
// probe, so nothing reaches the internet.
func TestServeWithoutAConfigurationFile(t *testing.T) {
	data := t.TempDir()
	// What `serve --data <dir>` loads. The defaults listen on :8080 and
	// 127.0.0.1:8081 and drain for 10 s; the test moves both listeners to
	// ports of the kernel's choosing, drops the drain, and changes nothing
	// else.
	cfg, err := config.Load(config.Options{Data: data})
	if err != nil {
		t.Fatal(err)
	}
	cfg.Listen, cfg.AdminListen, cfg.ShutdownDrain = "127.0.0.1:0", "127.0.0.1:0", 0
	logs := &syncBuffer{}
	log, err := newLogger(cfg.Log, logs)
	if err != nil {
		t.Fatal(err)
	}
	in := &instance{t: t, data: data, signal: make(chan os.Signal, 2), code: make(chan int, 1), out: &syncBuffer{}, log: logs}
	ready := make(chan string, 1)
	go func() {
		code := 0
		if err := serve(cfg, log, true, serveHooks{signals: in.signal, ready: func(a, _ string) { ready <- a }}); err != nil {
			code = 1
		}
		in.code <- code
	}()
	select {
	case in.addr = <-ready:
	case <-in.code:
		t.Fatalf("serve stopped before listening: %s", logs.String())
	case <-time.After(20 * time.Second):
		t.Fatal("serve never reported an address")
	}
	t.Cleanup(func() { in.stop() })

	if resp, body := in.get("/pypi/simple/"); resp.StatusCode != 200 {
		t.Errorf("/pypi/simple/: %d %q", resp.StatusCode, body)
	}
	if resp, body := in.get("/v2/"); resp.StatusCode != 200 || body != "{}" {
		t.Errorf("/v2/: %d %q", resp.StatusCode, body)
	}
	for _, path := range []string{"/ghcr/", "/ghcr/v2/", "/_guides/ghcr/dockerd"} {
		if resp, _ := in.get(path); resp.StatusCode != 404 {
			t.Errorf("%s: %d, want 404: ghcr is not listed", path, resp.StatusCode)
		}
	}

	// serve hands the catalogue to the dashboard: the page offers the
	// built-in repos not listed, and /_status carries each repo's last use
	// and idle flag (spec §5). The dashboard's own tests build their Deps by
	// hand, so this is the one place that sees serve wire them.
	resp, body := in.get("/")
	more := fmt.Sprintf("<summary>%d more built-in repos available</summary>", len(config.Catalogue())-2)
	if resp.StatusCode != 200 || !strings.Contains(body, `<table class="overview">`) || !strings.Contains(body, more) ||
		!strings.Contains(body, "<code>  ghcr:</code>") {
		t.Errorf("/: %d, want the summary table and %q offering ghcr:\n%s", resp.StatusCode, more, body)
	}
	resp, body = in.get("/_status")
	var status struct {
		Repos []map[string]any `json:"repos"`
	}
	if err := json.Unmarshal([]byte(body), &status); resp.StatusCode != 200 || err != nil || len(status.Repos) != 2 {
		t.Fatalf("/_status: %d %v:\n%s", resp.StatusCode, err, body)
	}
	for _, r := range status.Repos {
		idle, isBool := r["idle"].(bool)
		lastUsed, present := r["last_used"]
		if !isBool || idle || !present || lastUsed != nil {
			t.Errorf("/_status: %v: want idle false and last_used null", r)
		}
	}

	in.signal <- syscall.SIGTERM
	in.stopped = true
	if code := <-in.code; code != 0 {
		t.Fatalf("exit %d: %s", code, logs.String())
	}
	// The start-up line names the active repos, each built-in or own (spec
	// §5.4): after an upgrade, it is what shows nothing new was switched on.
	var found bool
	for _, l := range strings.Split(logs.String(), "\n") {
		var line struct{ Msg, Active string }
		if json.Unmarshal([]byte(l), &line) == nil && line.Msg == "repos" {
			found = true
			if line.Active != "docker (builtin), pypi (builtin)" {
				t.Errorf("the repos line: %q", line.Active)
			}
		}
	}
	if !found {
		t.Errorf("no repos line:\n%s", logs.String())
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./internal/dashboard/ ./cmd/kissmirror/`
Expected: the dashboard package fails to build (`undefined: IdleAfter`, `Idle`, `LastUsed`, `Catalogue`); `TestServeWithoutAConfigurationFile` finds no summary table and no list of built-in repos on `/`.

- [ ] **Step 3: Write the implementation**

Replace `internal/dashboard/status.go`:

```go
// Package dashboard is the read-only face of a running instance (spec
// §11.3): the JSON document of /_status, which `kissmirror admin status`
// prints, and the one server-rendered page at /.
//
// # Nothing here queries the index
//
// The page and the document are anonymous-reachable and refresh every 30
// seconds, so a figure that costs a SQL query would let any client decide how
// much work the database does. Everything expensive — per-repo sizes, the
// hourly series, the ten most downloaded packages — comes from a Snapshot the
// aggregates worker refreshes on its own schedule; what is free comes live
// (the engine's own state, the event ring). A request
// that arrives before the first snapshot renders the live half and says the
// figures are not in yet.
//
// # Every change of state goes elsewhere
//
// Nothing in this package writes anything. Purging, invalidating and cleaning
// up are the admin listener's, on loopback (spec §11.1).
package dashboard

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/jonhicks/kissmirror/internal/buildinfo"
	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/guides"
	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/metrics"
	"github.com/jonhicks/kissmirror/internal/workers"
)

// StatusVersion is the "v" of the /_status document. It is the promise this
// package makes to whatever reads it — `admin status`, a script, a later
// release's own tooling — and it changes only when a field's meaning does.
const StatusVersion = 1

// IdleAfter is how long a configured repo goes unread before the page folds
// its card (defaults first-run spec §5.2). It is fixed: a setting would be
// one more thing to explain for a page that only tidies itself.
const IdleAfter = 7 * 24 * time.Hour

// HourlyWindow is how many hourly rows the 24-hour figures and the sparklines
// cover (spec §11.3).
const HourlyWindow = 24

// Source is where the figures that cost a query come from: the aggregates
// worker publishes one Snapshot every 30 seconds and this package reads the
// last one published (spec §10, §11.3).
//
// It is workers.Snapshotter under this package's own name. The interface
// belongs to the consumer, but the producer already declares exactly it, and
// two names for one method set would only invite them to drift; the alias
// keeps the dashboard's vocabulary and the workers' single definition. A nil
// Source, and a Snapshot from a worker that has not run a pass yet, are both
// "no figures in yet".
type Source = workers.Snapshotter

// Snapshot and RepoFigures are the workers' types, named here so that the
// rest of this package — and its tests — do not have to spell the producer's
// package on every line. Reading one repo out of a snapshot is the workers'
// FiguresOf, for the same reason the types are theirs: they build the
// snapshot and carry figures over between passes with that function, and two
// copies of "find the repo, or the zero value" would be two answers to one
// question.
type (
	Snapshot    = workers.Snapshot
	RepoFigures = workers.RepoFigures
	HourPoint   = workers.HourPoint
)

// Statuser is the engine as this package reads it: what is downloading and
// how the upstreams are doing (cache.Engine.Status).
type Statuser interface {
	Status() cache.Status
}

// Deps are what the document and the page are built from. Source, Engine,
// Events, Tallies, Guides and IndexReady may all be nil: an instance that is
// still starting renders what it has.
type Deps struct {
	Config *config.Config
	Source Source
	Engine Statuser
	Events *metrics.Events
	// Tallies are the live per-repo counters, the same ones /_metrics reads.
	// The document adds what they hold beyond the snapshot's flushed mark to
	// the stored figures, so that /_status and /_metrics agree at every
	// instant; without them the document lags by up to a flush period.
	Tallies *metrics.Tallies
	Guides  *guides.Registry
	// Catalogue is the embedded catalogue of built-in repos (config.Catalogue)
	// the page lists the unlisted ones from (defaults first-run spec §5.3).
	// Nil: the page has no such section.
	Catalogue []config.CatalogueEntry
	// IndexReady is the live answer (index.Late.Ready), which is exact,
	// where the snapshot's own flag is as of the last pass. The page says
	// "index rebuilding", so it must not be up to thirty seconds late.
	IndexReady func() bool
	// Trusted says which peers may set X-Forwarded-* (`trusted_proxies`).
	// The page renders the guide snippets with the host it yields, exactly
	// as /_guides/ does.
	Trusted guides.Trusted
	// Started is when the process began serving; Now is the clock.
	Started time.Time
	Now     func() time.Time

	// Operator says whether a request carries a signed-in operator (step-3
	// spec §5): the page then renders its signed-in variant. Nil: no admin UI.
	Operator Operator
}

// Operator is what the dashboard asks about a request's session; the admin
// UI implements it. The dashboard never sees the session itself.
type Operator interface {
	SignedIn(r *http.Request) bool
}

func (d Deps) now() time.Time {
	if d.Now != nil {
		return d.Now()
	}
	return time.Now()
}

// StatusDoc is the /_status document (spec §11.3). Its shape is the contract
// of StatusVersion.
type StatusDoc struct {
	V             int       `json:"v"`
	Version       string    `json:"version"`
	StartedAt     time.Time `json:"started_at"`
	UptimeSeconds float64   `json:"uptime_seconds"`
	// IndexReady is false while the index is being rebuilt: listings are
	// empty and the figures below are the last ones the workers published.
	IndexReady bool `json:"index_ready"`
	// LowDisk says that what is not held is proxied, not cached (spec §10).
	LowDisk           bool       `json:"low_disk"`
	DownloadsInFlight int        `json:"downloads_in_flight"`
	Store             StoreDoc   `json:"store"`
	FiguresAt         *time.Time `json:"figures_at"` // null before the first snapshot
	Repos             []RepoDoc  `json:"repos"`
	Events            []EventDoc `json:"events"`
	// LastUseKnown says that the repos' last uses can be believed: the
	// snapshot was built from a complete index and the index is still
	// complete. The page reads it rather than deciding again, so that its
	// "never" and this document's idle cannot disagree. Not in the JSON:
	// null last uses with idle false already say it there.
	LastUseKnown bool `json:"-"`
}

// StoreDoc is the header's store line: size against max_size, free disk.
//
// Bytes counts every blob of the shared tree once; each repo's bytes count it
// once per reference (OCI spec §6.1), so the repos add up to more than the
// store by BlobSavedBytes. The four blob figures were added in step 2 under
// the same version: fields added, none renamed.
type StoreDoc struct {
	Bytes          int64  `json:"bytes"`
	MaxBytes       int64  `json:"max_bytes"` // 0 means no limit
	DiskFreeBytes  uint64 `json:"disk_free_bytes"`
	DiskTotalBytes uint64 `json:"disk_total_bytes"`
	// Blobs and BlobBytes are the shared tree's blobs and their bytes counted
	// once, BlobReferences how many (repo, upstream) references they have,
	// and BlobSavedBytes what dedup saves: the sum over blobs of
	// (references - 1) * size (OCI spec §9).
	Blobs          int64 `json:"blobs"`
	BlobBytes      int64 `json:"blob_bytes"`
	BlobReferences int64 `json:"blob_references"`
	BlobSavedBytes int64 `json:"blob_saved_bytes"`
}

// RepoDoc is one repo of the document.
type RepoDoc struct {
	Name   string `json:"name"`
	Format string `json:"format"`
	// Configured is false for a repo whose objects are still in the store
	// although it has left the configuration: its files take room, and an
	// operator has to be able to see that before wondering where the disk
	// went (spec §11.2's purge of an unconfigured repo).
	Configured        bool          `json:"configured"`
	DownloadsInFlight int           `json:"downloads_in_flight"`
	Upstreams         []UpstreamDoc `json:"upstreams"`
	Bytes             int64         `json:"bytes"`
	Objects           int64         `json:"objects"`
	Packages          int64         `json:"packages"`
	Day               CountersDoc   `json:"day"`
	Total             CountersDoc   `json:"total"`
	TopPackages       []PackageDoc  `json:"top_packages"`
	Hourly            []HourDoc     `json:"hourly"`
	// Platforms is the platforms of the image manifests the repo holds, with
	// how many carry each (OCI spec §8). It is absent from a repo that holds
	// none, which is every repo of another format.
	Platforms map[string]int64 `json:"platforms,omitempty"`
	// LastUsed is the latest read of any of the repo's objects, null when it
	// holds none or the figures are not in. Idle says that the page folds the
	// repo's card: nobody has read from it for IdleAfter (defaults first-run
	// spec §5.2). Both were added in the defaults step under the same version:
	// fields added, none renamed.
	LastUsed *time.Time `json:"last_used"`
	Idle     bool       `json:"idle"`
}

// UpstreamDoc is one upstream's state. LastError carries the message the
// upstream client kept, which never holds a credential or a query string
// (spec §11.5).
type UpstreamDoc struct {
	Name        string     `json:"name"`
	BreakerOpen bool       `json:"breaker_open"`
	LastError   string     `json:"last_error,omitempty"`
	LastErrorAt *time.Time `json:"last_error_at,omitempty"`
	// The pull budget the upstream last announced (Docker Hub's
	// ratelimit-limit and ratelimit-remaining, OCI spec §7.3) and when it
	// was seen. All three are absent while the upstream has sent none.
	// What remains is a pointer so that a spent budget reads 0 rather than
	// vanishing with the zero value: it is the figure an operator looks for.
	RateLimitLimit     int64      `json:"ratelimit_limit,omitempty"`
	RateLimitRemaining *int64     `json:"ratelimit_remaining,omitempty"`
	RateLimitAt        *time.Time `json:"ratelimit_at,omitempty"`
}

// CountersDoc is one period's counters, with the two figures §11.3 asks for
// that are not stored: the hit ratio and the bytes saved.
type CountersDoc struct {
	ClientRequests    int64 `json:"client_requests"`
	Hits              int64 `json:"hits"`
	Misses            int64 `json:"misses"`
	Stale             int64 `json:"stale"`
	NotFound          int64 `json:"not_found"`
	Passthrough       int64 `json:"passthrough"`
	Denied            int64 `json:"denied"`
	Errors            int64 `json:"errors"`
	UpstreamRequests  int64 `json:"upstream_requests"`
	UpstreamErrors    int64 `json:"upstream_errors"`
	BytesFromCache    int64 `json:"bytes_from_cache"`
	BytesFromUpstream int64 `json:"bytes_from_upstream"`
	BytesFetched      int64 `json:"bytes_fetched"`
	// HitRatio is hits over the requests that could have been hits — hits,
	// misses and stale. A 404 or a denied name is not a cache failure, so it
	// does not count against the ratio. -1 means "nothing to divide".
	HitRatio float64 `json:"hit_ratio"`
	// BytesSaved is what was served from the cache instead of being fetched
	// again: the bytes that never crossed the egress link.
	BytesSaved int64 `json:"bytes_saved"`
}

// PackageDoc is one of the ten most downloaded packages.
type PackageDoc struct {
	Name string `json:"name"`
	Hits int64  `json:"hits"`
}

// HourDoc is one point of the 24-hour history.
type HourDoc struct {
	Hour           int64   `json:"hour"` // the Unix hour
	ClientRequests int64   `json:"client_requests"`
	Hits           int64   `json:"hits"`
	HitRatio       float64 `json:"hit_ratio"`
}

// EventDoc is one line of the event ring (spec §11.3).
type EventDoc struct {
	Time     time.Time `json:"time"`
	Level    string    `json:"level"`
	Repo     string    `json:"repo,omitempty"`
	Upstream string    `json:"upstream,omitempty"`
	Message  string    `json:"message"`
}

// Build assembles the document. It never fails: a missing piece is a zero
// field, because an operator looking at a half-started instance needs the
// half that works, not an error page.
func Build(d Deps) StatusDoc {
	now := d.now()
	var snap *Snapshot
	if d.Source != nil {
		snap = d.Source.Snapshot()
	}

	doc := StatusDoc{
		V: StatusVersion, Version: buildinfo.Version,
		StartedAt: d.Started.UTC(), IndexReady: d.IndexReady == nil || d.IndexReady(),
	}
	if !d.Started.IsZero() {
		doc.UptimeSeconds = now.Sub(d.Started).Seconds()
	}
	if snap != nil {
		at := snap.At.UTC()
		doc.FiguresAt = &at
		doc.Store.Bytes = snap.Bytes
		doc.Store.MaxBytes = snap.MaxBytes
		doc.Store.DiskFreeBytes, doc.Store.DiskTotalBytes = snap.Disk.FreeBytes, snap.Disk.TotalBytes
		doc.Store.Blobs, doc.Store.BlobBytes = snap.Blobs.Blobs, snap.Blobs.Bytes
		doc.Store.BlobReferences, doc.Store.BlobSavedBytes = snap.Blobs.References, snap.Blobs.SavedBytes
		if d.IndexReady == nil {
			doc.IndexReady = snap.IndexReady
		}
	}
	if doc.Store.MaxBytes == 0 && d.Config != nil {
		// Before the first pass the limit still comes from the
		// configuration: it is the one header figure that needs no query.
		doc.Store.MaxBytes = int64(d.Config.Cleanup.MaxSize)
	}

	var status cache.Status
	if d.Engine != nil {
		status = d.Engine.Status()
	}
	doc.LowDisk = status.LowDisk
	byRepo := make(map[string]cache.RepoStatus, len(status.Repos))
	for _, r := range status.Repos {
		byRepo[r.Name] = r
		doc.DownloadsInFlight += r.DownloadsInFlight
	}

	// The configuration is the list of repos, so that a repo that has never
	// held an object still appears — with zeroes, which is the answer to
	// "why is nothing being cached?". A repo that has left the configuration
	// but still holds objects follows, so that the room it takes is visible.
	var live map[string]metrics.Counts
	if d.Tallies != nil {
		live = d.Tallies.Snapshot()
	}
	seen := map[string]bool{}
	// The last uses are known when the snapshot was built from a complete
	// index and the index is still complete: before the first pass, or while
	// a rebuild runs, a repo's last use reads as zero, and folding on that
	// would hide every card at once.
	doc.LastUseKnown = doc.IndexReady && snap != nil && snap.IndexReady
	for _, repo := range reposOf(d, status, snap) {
		seen[repo.Name] = true
		rf := workers.FiguresOf(snap, repo.Name)
		rd := repoDoc(repo, rf, byRepo[repo.Name], sinceFlush(live, snap, repo.Name))
		rd.Idle = doc.LastUseKnown && idle(rf.LastUsed, d.Started, now)
		doc.Repos = append(doc.Repos, rd)
	}
	// A repo that has left the configuration is never idle: its objects take
	// room nobody asked for, which is an alert, not a card to tuck away.
	if snap != nil {
		for _, rf := range snap.Repos {
			if seen[rf.Repo] {
				continue
			}
			doc.Repos = append(doc.Repos, repoDoc(repoSummary{Name: rf.Repo}, rf, cache.RepoStatus{}, sinceFlush(live, snap, rf.Repo)))
		}
	}

	if d.Events != nil {
		for _, e := range d.Events.Recent() {
			doc.Events = append(doc.Events, EventDoc{
				Time: e.Time.UTC(), Level: e.Level, Repo: e.Repo, Upstream: e.Upstream, Message: e.Message,
			})
		}
	}
	return doc
}

// idle is the rule of defaults first-run spec §5.2: a repo is idle when its
// last use is more than IdleAfter ago, and a repo that holds nothing counts
// from the start of the process, so that a fresh install folds nothing for
// its first week.
// An unknown start (a test, a half-built Deps) folds nothing either.
func idle(lastUsed, started, now time.Time) bool {
	if lastUsed.IsZero() {
		return !started.IsZero() && now.Sub(started) > IdleAfter
	}
	return now.Sub(lastUsed) > IdleAfter
}

// repoSummary is what the document iterates over: the configured repos, or
// the engine's or the snapshot's list when there is no configuration (a
// test, or an instance whose configuration named none).
type repoSummary struct {
	Name, Format string
	Configured   bool
}

func reposOf(d Deps, status cache.Status, snap *Snapshot) []repoSummary {
	if d.Config != nil {
		out := make([]repoSummary, 0, len(d.Config.Repos))
		for _, r := range d.Config.Repos {
			out = append(out, repoSummary{Name: r.Name, Format: r.Format, Configured: true})
		}
		return out
	}
	out := make([]repoSummary, 0, len(status.Repos))
	for _, r := range status.Repos {
		out = append(out, repoSummary{Name: r.Name, Format: r.Format, Configured: true})
	}
	return out
}

// sinceFlush is what a repo has counted since the last statistics flush: the
// live tallies minus the mark the snapshot was built against.
//
// The mark is the flush, not the snapshot: the stored rows are behind the
// tallies by however long ago the last flush was, and subtracting a mark
// taken at the aggregates pass would leave that period missing — the bug this
// replaces. The aggregates pass reads the rows and the mark under one lock,
// so the two always describe the same moment.
//
// Clamped at zero: a flush can land between the tallies and the snapshot
// pointer being read here, and a negative figure on a dashboard is worse than
// a figure that is a second stale.
func sinceFlush(live map[string]metrics.Counts, snap *Snapshot, repo string) index.Counters {
	if live == nil {
		return index.Counters{}
	}
	c := index.Counters(live[repo])
	if snap != nil {
		c.Sub(index.Counters(snap.Flushed[repo]))
	}
	c.ClampZero()
	return c
}

// repoDoc assembles one repo from its four sources: the configuration (name
// and format), the snapshot (everything that costs a query), the engine (what
// is happening right now) and the traffic counted since the last flush, which
// is added to the periods the flush has not reached yet.
func repoDoc(repo repoSummary, rf RepoFigures, st cache.RepoStatus, since index.Counters) RepoDoc {
	day, total := rf.Window, rf.Totals
	day.Add(since)
	total.Add(since)
	rd := RepoDoc{
		Name: repo.Name, Format: repo.Format, Configured: repo.Configured,
		Bytes: rf.Bytes, Objects: rf.Objects, Packages: rf.Packages,
		Day:   counters(day),
		Total: counters(total),
		// The snapshot's map is shared by every reader and never written
		// after it is published, so the document may hold it as it is.
		Platforms: rf.Platforms,
	}
	if !rf.LastUsed.IsZero() {
		at := rf.LastUsed.UTC()
		rd.LastUsed = &at
	}
	if st.Name != "" {
		rd.DownloadsInFlight = st.DownloadsInFlight
		if rd.Format == "" {
			rd.Format = st.Format
		}
		for _, up := range st.Upstreams {
			ud := UpstreamDoc{Name: up.Name, BreakerOpen: up.BreakerOpen, LastError: up.LastError}
			if !up.LastErrorAt.IsZero() {
				at := up.LastErrorAt.UTC()
				ud.LastErrorAt = &at
			}
			if up.RateLimit != 0 {
				remaining, at := up.RateRemaining, up.RateLimitAt.UTC()
				ud.RateLimitLimit, ud.RateLimitRemaining, ud.RateLimitAt = up.RateLimit, &remaining, &at
			}
			rd.Upstreams = append(rd.Upstreams, ud)
		}
	}
	for _, p := range rf.Top {
		rd.TopPackages = append(rd.TopPackages, PackageDoc{Name: p.Name, Hits: p.Hits})
	}
	for i, h := range rf.Hourly {
		c := h.Counters
		if i == len(rf.Hourly)-1 {
			// The last point is the hour in progress, which is where the
			// traffic since the flush belongs. The snapshot's own slice is
			// never touched: it is shared by every reader.
			//
			// "The last point" is the last hour the aggregates pass saw, so
			// for up to one pass period after an hour rolls over the new
			// hour's traffic is drawn on the previous hour's point. Bounded by
			// thirty seconds and invisible on a 24-point sparkline; the
			// periods above (the day and the all-time row) are exact either
			// way, because the delta is added to their totals.
			c.Add(since)
		}
		rd.Hourly = append(rd.Hourly, HourDoc{
			Hour: h.Hour, ClientRequests: c.ClientRequests, Hits: c.Hits, HitRatio: ratio(c),
		})
	}
	return rd
}

// counters projects one period onto the document.
//
// The figures are the stored rows plus the traffic since the last flush (see
// sinceFlush), so that /_status and /_metrics agree at every instant for this
// process: both are the live tallies. figures_at is still in the document,
// because the figures that cannot be counted live — the store's size, the
// object counts, the top packages — are as of that pass.
//
// One thing to know when the two are compared after a restart: the all-time
// row here is the history in the index plus this process, while /_metrics is
// this process alone. A comparison must either be of deltas over a period, or
// run in a fresh data directory.
func counters(c index.Counters) CountersDoc {
	return CountersDoc{
		ClientRequests: c.ClientRequests, Hits: c.Hits, Misses: c.Misses, Stale: c.Stale,
		NotFound: c.NotFound, Passthrough: c.Passthrough, Denied: c.Denied, Errors: c.Errors,
		UpstreamRequests: c.UpstreamRequests, UpstreamErrors: c.UpstreamErrors,
		BytesFromCache: c.BytesFromCache, BytesFromUpstream: c.BytesFromUpstream, BytesFetched: c.BytesFetched,
		HitRatio: ratio(c), BytesSaved: c.BytesFromCache,
	}
}

// ratio is hits over what could have been a hit. -1 says there is nothing to
// divide, which a renderer shows as "—" rather than as 0 %.
func ratio(c index.Counters) float64 {
	n := c.Hits + c.Misses + c.Stale
	if n == 0 {
		return -1
	}
	return float64(c.Hits) / float64(n)
}

// StatusHandler serves GET /_status. It is never cached: a cached status is
// a lie by one polling interval, like /_health.
func StatusHandler(d Deps) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !allowGetHead(w, r) {
			return
		}
		// Marshalled into memory first: a failure halfway would otherwise
		// leave half a document under a 200.
		b, err := json.Marshal(Build(d))
		if err != nil {
			http.Error(w, "the status could not be rendered", http.StatusInternalServerError)
			return
		}
		b = append(b, '\n')
		h := w.Header()
		h.Set("Content-Type", "application/json; charset=utf-8")
		h.Set("Cache-Control", "no-store")
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.Write(b)
	})
}

// allowGetHead answers 405 to anything but a GET or a HEAD: the dashboard is
// strictly read-only (spec §11.3).
func allowGetHead(w http.ResponseWriter, r *http.Request) bool {
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		return true
	}
	w.Header().Set("Allow", "GET, HEAD")
	http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	return false
}
```

Replace `internal/dashboard/page.go`:

```go
package dashboard

import (
	_ "embed"
	"fmt"
	"html/template"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/guides"
)

//go:embed page.tmpl
var pageTmpl string

// page is the one page of spec §11.3. Like the guides it embeds its style and
// loads nothing from anywhere: an instance in an air gap renders it whole.
// There is no script at all — the refresh is a meta tag, and the sparklines
// are SVG this package draws — so a browser with scripting off sees the same
// page as everyone else.
var page = template.Must(template.New("page").Parse(pageTmpl))

// refreshSeconds is the meta refresh of spec §11.3. It matches the aggregates
// worker's period: refreshing faster would only redraw the same figures.
const refreshSeconds = 30

// Handler serves the dashboard at GET /. `dashboard: false` never reaches it:
// the server keeps its one-line page instead (spec §11.3).
func Handler(d Deps) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !allowGetHead(w, r) {
			return
		}
		p := build(d, r)
		var b strings.Builder
		if err := page.Execute(&b, p); err != nil {
			http.Error(w, "the dashboard could not be rendered", http.StatusInternalServerError)
			return
		}
		h := w.Header()
		h.Set("Content-Type", "text/html; charset=utf-8")
		// The signed-in page posts its sign-out form to this instance; the
		// public page posts nothing anywhere (step-3 spec §5).
		if p.Operator != nil {
			h.Set("Content-Security-Policy", CSPForms)
		} else {
			h.Set("Content-Security-Policy", CSP)
		}
		h.Set("Cache-Control", "no-store")
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(b.String()))
	})
}

// pageData is what the template is executed with. Everything is preformatted
// here rather than in the template: a figure that is hard to read is a bug in
// Go code, where it can be tested, not in an expression buried in HTML.
type pageData struct {
	CSS             template.CSS
	Version         string
	Uptime          string
	IndexRebuilding bool
	LowDisk         bool
	Store           storeLine
	Downloads       int
	FiguresAt       string
	RefreshSeconds  int
	GuidesURL       string
	// Repos is every repo in the order of the document: the rows of the
	// summary table (defaults first-run spec §5.1). Cards are the ones drawn
	// in full, Idle the ones folded into one closed <details> after them,
	// and IdleSummary that element's line (§5.2).
	Repos       []pageRepo
	Cards, Idle []pageRepo
	IdleSummary string
	// Available is the catalogue's repos that the configuration does not
	// list, and AvailableSummary the line of their closed <details> (§5.3).
	Available        []pageAvailable
	AvailableSummary string
	Events           []pageEvent
	// SignIn is the "Sign in" link of a signed-out page when the instance
	// has an admin UI, "" without one: the page is then exactly step 1's.
	SignIn string
	// Operator is the signed-in page's top bar, nil on the public page.
	Operator *pageOperator
}

// pageOperator is what the signed-in variant adds at the top (step-3 spec
// §5): the operator's pages and the sign-out form with its token.
type pageOperator struct {
	Links  []NavLink
	Logout string
	Token  string
}

type storeLine struct {
	Size      string
	Max       string // "" when there is no limit
	Percent   int    // of max_size, -1 without one
	DiskFree  string
	DiskTotal string
	DiskKnown bool // false before the first snapshot: "free of 0 B" is worse than nothing
	// Dedup is the line of the shared blob tree (OCI spec §9), "" when the
	// store holds no blob: a line of zeroes would be noise on every
	// instance that serves no image.
	Dedup string
}

type pageRepo struct {
	Name, Format             string
	Unconfigured             bool
	Downloads                int
	Upstreams                []pageUpstream
	Size, Objects, Packages  string
	Day, Total               pageCounters
	Requests, Ratio          template.HTML
	PeakRequests, HoursShown string
	Top                      []PackageDoc
	Platforms                string // "" for a repo that holds no image manifest
	Guide                    *pageGuide
	Links                    []pageLink
	// ObjectsURL and GuidesURL are the repo's links on the signed-in page:
	// its objects in the admin UI, and its entry of the guides index there.
	// Both are "" on the public page.
	ObjectsURL, GuidesURL string
	// LastUsed is the summary table's "3h 12m ago", and Warn marks the row
	// of a repo with a bad upstream or gone from the configuration.
	LastUsed string
	Warn     bool
}

type pageUpstream struct {
	Name, State, Detail string
	// Health is the state without the last error: the one word per
	// upstream of the summary table, where a timestamp would not fit.
	Health string
	Bad    bool
	// Budget is Docker Hub's pull budget as the upstream last announced it
	// (OCI spec §7.3), "" for an upstream that announced none.
	Budget string
}

type pageCounters struct {
	Requests, Hits, Misses, Stale, NotFound, Denied, Errors string
	UpstreamRequests, UpstreamErrors                        string
	Ratio                                                   string
	Served, Fetched, Saved                                  string
}

// pageGuide is the snippet the page shows for a repo. Only what the template
// renders is here: the links beside it carry the titles and the URLs.
type pageGuide struct {
	Purpose, Body        string
	MissingSnippetReason string
}

type pageLink struct{ Env, Title, URL string }

// pageAvailable is one built-in repo the configuration does not list: its
// note, and the line that adds it, or the edit that switches it back on when
// it is listed with enabled: false (defaults first-run spec §5.3). Also is
// the oci.default_repo line an oci repo needs when it would be the only one
// on, "" otherwise. There is no guide link: guides exist for listed repos
// only.
type pageAvailable struct {
	Name, Format, Note, Line, Also string
	// Where says where Line goes when Also is set: the two lines go in
	// different places, and pasted together under repos: the second would
	// read as a repo named oci.
	Where string
}

type pageEvent struct {
	When, Level, Where, Message string
	Warn                        bool
}

// build turns the document into what the template shows.
func build(d Deps, r *http.Request) pageData {
	doc := Build(d)
	host := ""
	if r != nil {
		host = guides.HostFrom(r, d.Trusted)
	}
	p := pageData{
		CSS: template.CSS(CSS), Version: doc.Version, Uptime: humanDuration(time.Duration(doc.UptimeSeconds) * time.Second),
		IndexRebuilding: !doc.IndexReady, LowDisk: doc.LowDisk,
		Downloads: doc.DownloadsInFlight, RefreshSeconds: refreshSeconds, GuidesURL: guides.Path,
		Store: storeLine{
			Size: humanBytes(doc.Store.Bytes), Percent: -1,
			DiskFree: humanBytes(int64(doc.Store.DiskFreeBytes)), DiskTotal: humanBytes(int64(doc.Store.DiskTotalBytes)),
		},
		FiguresAt: "not collected yet",
	}
	if doc.Store.MaxBytes > 0 {
		p.Store.Max = humanBytes(doc.Store.MaxBytes)
		p.Store.Percent = percentOf(doc.Store.Bytes, doc.Store.MaxBytes)
	}
	if doc.Store.DiskTotalBytes > 0 {
		p.Store.DiskKnown = true
	}
	if s := doc.Store; s.Blobs > 0 {
		p.Store.Dedup = fmt.Sprintf("%s blobs, %s, referenced %s times, %s saved",
			count(s.Blobs), humanBytes(s.BlobBytes), count(s.BlobReferences), humanBytes(s.BlobSavedBytes))
	}
	if doc.FiguresAt != nil {
		p.FiguresAt = doc.FiguresAt.Format(time.RFC3339)
	}
	if r != nil {
		p.SignIn, p.Operator = operatorOf(d, r)
	}

	// Before the last uses are known, "never" would be a claim the page
	// cannot make; Build decides when they are, for /_status as for here.
	now := d.now()
	var idle []string
	for _, rd := range doc.Repos {
		pr := pageRepo{
			Name: rd.Name, Format: rd.Format, Unconfigured: !rd.Configured, Downloads: rd.DownloadsInFlight,
			Size: humanBytes(rd.Bytes), Objects: count(rd.Objects), Packages: count(rd.Packages),
			Day: countersLine(rd.Day), Total: countersLine(rd.Total), Top: rd.TopPackages,
			Platforms: platformsLine(rd.Platforms),
			LastUsed:  lastUsedString(rd.LastUsed, doc.LastUseKnown, now), Warn: !rd.Configured,
		}
		for _, up := range rd.Upstreams {
			// "up" is the state, and a past failure is said as a past failure.
			// An upstream that refused one connection and has not been asked
			// since is not "recovered": nothing recovered, nobody tried. The
			// message itself is in the title, where it does not push the
			// badges of a repo with several upstreams off the line.
			pu := pageUpstream{Name: up.Name, State: "up"}
			if up.BreakerOpen {
				pu.State, pu.Bad, pr.Warn = "breaker open", true, true
			}
			pu.Health = pu.State
			if up.LastError != "" {
				pu.Detail = up.LastError
				when := ""
				if up.LastErrorAt != nil {
					when = " " + up.LastErrorAt.Format(time.RFC3339)
					pu.Detail += " (" + up.LastErrorAt.Format(time.RFC3339) + ")"
				}
				pu.State += " · last error" + when
			}
			if up.RateLimitLimit != 0 && up.RateLimitRemaining != nil && up.RateLimitAt != nil {
				pu.Budget = fmt.Sprintf("pull budget %s of %s, seen %s",
					count(*up.RateLimitRemaining), count(up.RateLimitLimit), up.RateLimitAt.Format(time.RFC3339))
			}
			pr.Upstreams = append(pr.Upstreams, pu)
		}
		requests := make([]float64, 0, len(rd.Hourly))
		ratios := make([]float64, 0, len(rd.Hourly))
		for _, h := range rd.Hourly {
			requests = append(requests, float64(h.ClientRequests))
			ratios = append(ratios, h.HitRatio) // -1 for an hour with nothing to divide
		}
		peak := 0.0
		for _, v := range requests {
			peak = math.Max(peak, v)
		}
		pr.Requests = sparkline(requests, peak, false)
		pr.Ratio = sparkline(ratios, 1, true)
		pr.PeakRequests = count(int64(peak))
		pr.HoursShown = strconv.Itoa(len(rd.Hourly))
		pr.Guide, pr.Links = guideFor(d, rd.Name, host)
		if p.Operator != nil {
			pr.ObjectsURL = "/_admin/objects?" + url.Values{"repo": {rd.Name}}.Encode()
			pr.GuidesURL = "/_admin/guides#repo-" + rd.Name
		}
		p.Repos = append(p.Repos, pr)
		if rd.Idle {
			p.Idle = append(p.Idle, pr)
			idle = append(idle, rd.Name)
		} else {
			p.Cards = append(p.Cards, pr)
		}
	}
	if len(idle) > 0 {
		p.IdleSummary = plural(len(idle), "idle repo", "idle repos") + ": " + strings.Join(idle, ", ")
	}
	p.Available = available(d)
	if len(p.Available) > 0 {
		p.AvailableSummary = plural(len(p.Available), "more built-in repo available", "more built-in repos available")
	}

	for _, e := range doc.Events {
		if p.Operator == nil && e.Message == AdminUIPlainHTTP {
			// An operator's finding, which the public page does not
			// advertise (step-3 spec §4); /_status, a document for
			// monitoring, keeps it.
			continue
		}
		where := e.Repo
		if e.Upstream != "" {
			where = strings.TrimPrefix(where+"/"+e.Upstream, "/")
		}
		p.Events = append(p.Events, pageEvent{
			When: e.Time.Format(time.RFC3339), Level: e.Level, Where: where,
			Message: e.Message, Warn: e.Level == "warn" || e.Level == "error",
		})
	}
	return p
}

// available is the catalogue less the repos the configuration lists, in
// catalogue order: `kissmirror presets` on the page (defaults first-run spec
// §5.3). It edits nothing; it says which line to write.
func available(d Deps) []pageAvailable {
	listed, disabled := map[string]bool{}, map[string]bool{}
	if d.Config != nil {
		for _, r := range d.Config.Repos {
			listed[r.Name] = true
		}
		for _, name := range d.Config.Disabled {
			disabled[name] = true
		}
	}
	var out []pageAvailable
	for _, e := range d.Catalogue {
		if listed[e.Name] {
			continue
		}
		a := pageAvailable{Name: e.Name, Format: e.Format, Note: e.Note, Line: "  " + e.Name + ":"}
		if disabled[e.Name] {
			a.Line = "remove enabled: false from repos." + e.Name
		}
		// The configuration fills default_repo whenever an oci repo is on,
		// so an empty one means this repo would be the first; it then does
		// not load without naming the repo that owns bare /v2/ (spec §2.4),
		// unless it is docker, which the defaults name. The line is the one
		// `kissmirror init` writes.
		if d.Config != nil && d.Config.OCI.DefaultRepo == "" && e.Format == config.FormatOCI && e.Name != "docker" {
			a.Also = "oci: { default_repo: " + e.Name + " }"
			if !disabled[e.Name] {
				a.Where = " under repos:"
			}
		}
		out = append(out, a)
	}
	return out
}

// plural is "1 idle repo" or "3 idle repos".
func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return strconv.Itoa(n) + " " + many
}

// operatorOf decides between the public page and the signed-in one (step-3
// spec §5). Without an admin UI there is neither a link nor a bar. When the
// UI hands out form tokens, the token is the answer: one lookup, so that
// "signed in" and "the token" cannot disagree about a session that expired
// between two questions.
func operatorOf(d Deps, r *http.Request) (string, *pageOperator) {
	if d.Operator == nil {
		return "", nil
	}
	token, signedIn := "", false
	if ft, ok := d.Operator.(FormTokens); ok {
		token = ft.FormToken(r)
		signedIn = token != ""
	} else {
		signedIn = d.Operator.SignedIn(r)
	}
	if !signedIn {
		return LoginPath, nil
	}
	return "", &pageOperator{Links: OperatorNav(), Logout: LogoutPath, Token: token}
}

// guideFor is the repo's default guide — its format's first environment — and
// the links to every guide it has (spec §11.3). A user who has just installed
// KissMirror lands on this page: the snippet to copy must be on it.
func guideFor(d Deps, repo, host string) (*pageGuide, []pageLink) {
	if d.Guides == nil || d.Config == nil {
		return nil, nil
	}
	cfgRepo := d.Config.Repo(repo)
	if cfgRepo == nil {
		return nil, nil
	}
	envs := d.Guides.Envs(cfgRepo.Format)
	links := make([]pageLink, 0, len(envs))
	for _, env := range envs {
		links = append(links, pageLink{Env: env, Title: env, URL: guides.Path + repo + "/" + env})
	}
	if len(envs) == 0 {
		return nil, nil
	}
	env := envs[0]
	g, err := d.Guides.Render(cfgRepo.Format, env, guides.DataForHost(host, cfgRepo, d.Config.OCI.DefaultRepo))
	if err != nil {
		// A broken template must not take the page with it; the guides
		// endpoint reports it in its own way.
		return &pageGuide{MissingSnippetReason: "this guide could not be rendered"}, links
	}
	pg := &pageGuide{Purpose: g.Purpose}
	if len(g.Snippets) > 0 {
		pg.Body = g.Snippets[0].Body
	} else {
		pg.MissingSnippetReason = "this guide has no snippet yet"
	}
	for i, l := range links {
		if l.Env == env {
			links[i].Title = g.Title
		}
	}
	return pg, links
}

// platformsLine is a repo's platforms, the most common first: the line that
// tells an operator that arm64 runners pull through this instance (OCI spec
// §8). Ties are broken by name, so that the line does not shuffle on every
// refresh.
func platformsLine(platforms map[string]int64) string {
	names := make([]string, 0, len(platforms))
	for name := range platforms {
		names = append(names, name)
	}
	sort.Slice(names, func(i, j int) bool {
		a, b := platforms[names[i]], platforms[names[j]]
		return a > b || (a == b && names[i] < names[j])
	})
	parts := make([]string, len(names))
	for i, name := range names {
		parts[i] = name + " (" + count(platforms[name]) + ")"
	}
	return strings.Join(parts, " · ")
}

func countersLine(c CountersDoc) pageCounters {
	return pageCounters{
		Requests: count(c.ClientRequests), Hits: count(c.Hits), Misses: count(c.Misses),
		Stale: count(c.Stale), NotFound: count(c.NotFound), Denied: count(c.Denied), Errors: count(c.Errors),
		UpstreamRequests: count(c.UpstreamRequests), UpstreamErrors: count(c.UpstreamErrors),
		Ratio:   percentString(c.HitRatio),
		Served:  humanBytes(c.BytesFromCache + c.BytesFromUpstream),
		Fetched: humanBytes(c.BytesFetched), Saved: humanBytes(c.BytesSaved),
	}
}

// sparkline draws one series as an SVG polyline, on the server (spec §11.3).
// A point below zero is a gap — an hour whose ratio has nothing to divide —
// and breaks the line rather than dropping it to the floor, which would read
// as an outage that did not happen.
func sparkline(values []float64, max float64, asRatio bool) template.HTML {
	const w, h, pad = 280.0, 44.0, 3.0
	if len(values) == 0 {
		return template.HTML(`<svg class="spark" viewBox="0 0 280 44" role="img" aria-label="no history"></svg>`)
	}
	if max <= 0 {
		max = 1
	}
	step := (w - 2*pad) / math.Max(1, float64(len(values)-1))
	var segments []string
	var current []string
	flush := func() {
		if len(current) > 1 {
			segments = append(segments, `<polyline points="`+strings.Join(current, " ")+`"/>`)
		} else if len(current) == 1 {
			// One lonely point still deserves a mark, or an instance with a
			// single hour of traffic draws an empty box.
			f := strings.Fields(strings.ReplaceAll(current[0], ",", " "))
			segments = append(segments, `<circle cx="`+f[0]+`" cy="`+f[1]+`" r="1.6"/>`)
		}
		current = nil
	}
	for i, v := range values {
		if v < 0 {
			flush()
			continue
		}
		x := pad + float64(i)*step
		y := h - pad - (v/max)*(h-2*pad)
		current = append(current, num(x)+","+num(y))
	}
	flush()
	label := "requests per hour, peak " + strconv.FormatFloat(max, 'f', -1, 64)
	if asRatio {
		label = "hit ratio per hour, 0 to 100%"
	}
	return template.HTML(`<svg class="spark" viewBox="0 0 280 44" preserveAspectRatio="none" role="img" aria-label="` +
		template.HTMLEscapeString(label) + `">` + strings.Join(segments, "") + `</svg>`)
}

func num(f float64) string { return strconv.FormatFloat(f, 'f', 1, 64) }

// humanBytes prints a size the way an operator reads it. Binary units,
// because that is what `max_size` and `min_free` are parsed in.
func humanBytes(n int64) string {
	if n < 1024 {
		return strconv.FormatInt(n, 10) + " B"
	}
	units := []string{"KiB", "MiB", "GiB", "TiB", "PiB"}
	v := float64(n)
	i := -1
	for v >= 1024 && i < len(units)-1 {
		v /= 1024
		i++
	}
	if v >= 100 {
		return strconv.FormatFloat(v, 'f', 0, 64) + " " + units[i]
	}
	return strconv.FormatFloat(v, 'f', 1, 64) + " " + units[i]
}

// count groups digits so that a seven-figure number can be read at a glance.
func count(n int64) string {
	s := strconv.FormatInt(n, 10)
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	var out []byte
	for i, c := range []byte(s) {
		if i > 0 && (len(s)-i)%3 == 0 {
			out = append(out, ' ')
		}
		out = append(out, c)
	}
	if neg {
		return "-" + string(out)
	}
	return string(out)
}

func percentOf(part, whole int64) int {
	if whole <= 0 {
		return -1
	}
	return int(math.Round(float64(part) / float64(whole) * 100))
}

// percentString renders a ratio, with an em dash for "nothing to divide": a
// fresh instance has no hit ratio, and showing 0 % would read as a failure.
func percentString(r float64) string {
	if r < 0 {
		return "—"
	}
	return fmt.Sprintf("%.1f %%", r*100)
}

// lastUsedString is the summary table's last use: how long ago, "never" for
// a repo that holds nothing, and "unknown" when the figures are not in or
// the index is rebuilding. A last use a moment ahead of the clock (a clock
// that stepped back) is "just now", not a negative duration.
func lastUsedString(at *time.Time, known bool, now time.Time) string {
	switch {
	case !known:
		return "unknown"
	case at == nil:
		return "never"
	}
	d := now.Sub(*at)
	if d < time.Minute {
		return "just now"
	}
	return humanDuration(d) + " ago"
}

// humanDuration is an uptime: the two largest units, which is what an
// operator glances at.
func humanDuration(d time.Duration) string {
	if d < time.Second {
		return "just started"
	}
	days := int(d / (24 * time.Hour))
	hours := int(d/time.Hour) % 24
	minutes := int(d/time.Minute) % 60
	seconds := int(d/time.Second) % 60
	switch {
	case days > 0:
		return fmt.Sprintf("%dd %dh", days, hours)
	case hours > 0:
		return fmt.Sprintf("%dh %dm", hours, minutes)
	case minutes > 0:
		return fmt.Sprintf("%dm %ds", minutes, seconds)
	}
	return fmt.Sprintf("%ds", seconds)
}
```

Replace `internal/dashboard/page.tmpl`:

```
<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta http-equiv="refresh" content="{{.RefreshSeconds}}">
<title>KissMirror</title>
<style>{{.CSS}}</style>
</head>
<body>
<main>
{{- with .Operator}}
<nav class="topbar">
  <a class="home" href="/" aria-current="page">KissMirror</a>
  {{range .Links}}<a href="{{.URL}}">{{.Name}}</a>
  {{end}}<form method="post" action="{{.Logout}}"><input type="hidden" name="csrf" value="{{.Token}}"><button type="submit">sign out</button></form>
</nav>
{{- end}}

<header>
  <h1>KissMirror <span>{{.Version}}</span></h1>
  {{if .IndexRebuilding}}<span class="badge warn">index rebuilding</span>{{end}}
  {{if .LowDisk}}<span class="badge warn">low disk: not caching</span>{{end}}
  {{- with .SignIn}}<a class="signin" href="{{.}}">Sign in</a>{{end}}
</header>

<section class="facts">
  <div class="fact"><small>uptime</small><b>{{.Uptime}}</b></div>
  <div class="fact"><small>store</small><b>{{.Store.Size}}{{if .Store.Max}} / {{.Store.Max}}{{end}}</b></div>
  {{if ge .Store.Percent 0}}<div class="fact"><small>of max_size</small><b>{{.Store.Percent}} %</b></div>{{end}}
  <div class="fact"><small>disk free</small><b>{{.Store.DiskFree}}{{if .Store.DiskKnown}} of {{.Store.DiskTotal}}{{end}}</b></div>
  <div class="fact"><small>downloads in flight</small><b>{{.Downloads}}</b></div>
  <div class="fact"><small>figures</small><b>{{.FiguresAt}}</b></div>
  {{if .Store.Dedup}}<p class="dedup"><b>{{.Store.Dedup}}</b> <span class="muted">by sharing image layers; the store size counts each blob once, each repo's size counts it once per reference</span></p>{{end}}
</section>

{{if .Repos}}
<section class="repo">
  <div style="overflow-x:auto">
  <table class="overview">
    <tr><th>repo</th><th>format</th><th>upstreams</th><th class="n">files</th><th class="n">size</th><th class="n">hit ratio, 24 hours</th><th class="n">last used</th></tr>
    {{range .Repos}}<tr{{if .Warn}} class="warn"{{end}}><td><a href="#repo-{{.Name}}">{{.Name}}</a>{{if .Unconfigured}} <span class="badge warn">no longer configured</span>{{end}}</td><td>{{.Format}}</td><td>{{range .Upstreams}}<span class="badge{{if .Bad}} warn{{end}}" title="{{.Detail}}">{{.Name}}: {{.Health}}</span> {{end}}</td><td class="n">{{.Objects}}</td><td class="n">{{.Size}}</td><td class="n">{{.Day.Ratio}}</td><td class="n">{{.LastUsed}}</td></tr>
    {{end}}
  </table>
  </div>
</section>

{{range .Cards}}{{template "card" .}}{{end}}

{{- if .Idle}}
<details class="fold idle">
  <summary>{{.IdleSummary}}</summary>
  {{range .Idle}}{{template "card" .}}{{end}}
</details>
{{- end}}
{{else}}
<section class="repo"><p class="muted">No repository is enabled.</p></section>
{{end}}

{{- if .Available}}
<details class="fold available">
  <summary>{{.AvailableSummary}}</summary>
  <div style="overflow-x:auto">
  <table>
    <tr><th>repo</th><th>format</th><th>when to use it</th><th>add to the configuration</th></tr>
    {{range .Available}}<tr><td>{{.Name}}</td><td>{{.Format}}</td><td>{{.Note}}</td><td><code>{{.Line}}</code>{{.Where}}{{with .Also}}<br><code>{{.}}</code> at the top level{{end}}</td></tr>
    {{end}}
  </table>
  </div>
</details>
{{- end}}

<h3>recent events</h3>
{{if .Events}}
<div style="overflow-x:auto">
<table class="events">
  <tr><th>when</th><th>level</th><th>where</th><th>what</th></tr>
  {{range .Events}}<tr{{if .Warn}} class="warn"{{end}}><td>{{.When}}</td><td>{{.Level}}</td><td>{{.Where}}</td><td>{{.Message}}</td></tr>{{end}}
</table>
</div>
{{else}}
<p class="muted">Nothing notable has happened.</p>
{{end}}

<footer>
  {{if .Operator}}Signed in: the operator's pages are in the bar at the top, and each repo links to its objects.{{else}}Read-only; every change goes through the admin listener on loopback.{{end}}
  This page refreshes every {{.RefreshSeconds}} seconds.
  <a href="{{.GuidesURL}}">Integration guides</a> · <a href="/_status">/_status</a> · <a href="/_metrics">/_metrics</a>
</footer>

</main>
</body>
</html>

{{- /* One repo's card: drawn open among the others, or inside the fold of
     idle repos (defaults first-run spec §5.2), unchanged either way. */}}
{{define "card"}}
<section class="repo" id="repo-{{.Name}}">
  <div class="repo-head">
    <h2>{{.Name}}</h2>
    {{if .Format}}<span class="badge">{{.Format}}</span>{{end}}
    {{if .Unconfigured}}<span class="badge warn">no longer configured</span>{{end}}
    {{range .Upstreams}}<span class="badge{{if .Bad}} warn{{end}}" title="{{.Detail}}">{{.Name}}: {{.State}}</span>{{end}}
    {{if gt .Downloads 0}}<span class="badge">{{.Downloads}} downloading</span>{{end}}
    {{- if .ObjectsURL}}<span class="links"><a href="{{.ObjectsURL}}">objects</a><a href="{{.GuidesURL}}">guides</a></span>{{end}}
  </div>

  <h3>store</h3>
  <div class="grid">
    <div class="fact"><small>size</small><b>{{.Size}}</b></div>
    <div class="fact"><small>files</small><b>{{if .ObjectsURL}}<a href="{{.ObjectsURL}}">{{.Objects}}</a>{{else}}{{.Objects}}{{end}}</b></div>
    <div class="fact"><small>packages</small><b>{{.Packages}}</b></div>
  </div>
  {{if .Platforms}}<p class="muted">platforms: {{.Platforms}}</p>{{end}}
  {{range .Upstreams}}{{if .Budget}}<p class="muted">{{.Name}}: {{.Budget}}</p>{{end}}{{end}}

  <h3>traffic</h3>
  <div style="overflow-x:auto">
  <table>
    <tr><th>period</th><th class="n">requests</th><th class="n">hit ratio</th><th class="n">hits</th><th class="n">misses</th><th class="n">stale</th><th class="n">not found</th><th class="n">denied</th><th class="n">errors</th><th class="n">upstream</th><th class="n">up. errors</th><th class="n">served</th><th class="n">fetched</th><th class="n">saved</th></tr>
    <tr><th>24 hours</th><td class="n">{{.Day.Requests}}</td><td class="n">{{.Day.Ratio}}</td><td class="n">{{.Day.Hits}}</td><td class="n">{{.Day.Misses}}</td><td class="n">{{.Day.Stale}}</td><td class="n">{{.Day.NotFound}}</td><td class="n">{{.Day.Denied}}</td><td class="n">{{.Day.Errors}}</td><td class="n">{{.Day.UpstreamRequests}}</td><td class="n">{{.Day.UpstreamErrors}}</td><td class="n">{{.Day.Served}}</td><td class="n">{{.Day.Fetched}}</td><td class="n">{{.Day.Saved}}</td></tr>
    <tr><th>all time</th><td class="n">{{.Total.Requests}}</td><td class="n">{{.Total.Ratio}}</td><td class="n">{{.Total.Hits}}</td><td class="n">{{.Total.Misses}}</td><td class="n">{{.Total.Stale}}</td><td class="n">{{.Total.NotFound}}</td><td class="n">{{.Total.Denied}}</td><td class="n">{{.Total.Errors}}</td><td class="n">{{.Total.UpstreamRequests}}</td><td class="n">{{.Total.UpstreamErrors}}</td><td class="n">{{.Total.Served}}</td><td class="n">{{.Total.Fetched}}</td><td class="n">{{.Total.Saved}}</td></tr>
  </table>
  </div>

  <h3>last {{.HoursShown}} hours</h3>
  <div class="sparks">
    <div class="sparkbox"><small class="muted">requests per hour — peak {{.PeakRequests}}</small>{{.Requests}}</div>
    <div class="sparkbox"><small class="muted">hit ratio per hour — 0 to 100 %</small>{{.Ratio}}</div>
  </div>

  {{if .Top}}
  <h3>most downloaded packages</h3>
  <table>
    <tr><th>package</th><th class="n">downloads</th></tr>
    {{range .Top}}<tr><td>{{.Name}}</td><td class="n">{{.Hits}}</td></tr>{{end}}
  </table>
  {{end}}

  {{with .Guide}}
  <h3>point a client at this repo</h3>
  {{if .Purpose}}<p class="muted">{{.Purpose}}</p>{{end}}
  {{if .Body}}<pre>{{.Body}}</pre>{{else}}<p class="muted">{{.MissingSnippetReason}}</p>{{end}}
  {{end}}
  {{if .Links}}
  <div class="links">{{range .Links}}<a href="{{.URL}}">{{.Title}}</a>{{end}}</div>
  {{end}}
</section>
{{end}}
```

Replace `internal/dashboard/style.go`:

```go
package dashboard

// CSS is the dashboard's stylesheet, shared with the admin UI so that its
// pages look like the page they grow out of (step-3 spec §5). It is a
// constant rather than a file the pages link to: a stylesheet fetched by URL
// would need the CSP to allow a fetch, and the page must fetch nothing.
const CSS = `:root {
  color-scheme: light dark;
  --bg: #fbfbfa; --panel: #ffffff; --ink: #1c1c1a; --dim: #6b6b64;
  --line: #e2e1dc; --accent: #2f6f4f; --warn: #a1421f; --spark: #2f6f4f;
}
@media (prefers-color-scheme: dark) {
  :root {
    --bg: #16171a; --panel: #1d1e22; --ink: #e8e8e4; --dim: #9a9a93;
    --line: #2c2e33; --accent: #6fbf95; --warn: #e28a6b; --spark: #6fbf95;
  }
}
* { box-sizing: border-box; }
body {
  margin: 0; padding: 1.5rem 1rem 3rem; background: var(--bg); color: var(--ink);
  font: 15px/1.5 system-ui, -apple-system, "Segoe UI", Roboto, sans-serif;
}
main { max-width: 68rem; margin: 0 auto; }
h1 { font-size: 1.35rem; margin: 0; letter-spacing: -0.01em; }
h1 span { color: var(--dim); font-weight: 400; font-size: 0.85rem; margin-left: 0.5rem; }
h2 { font-size: 1.05rem; margin: 0; }
h3 { font-size: 0.8rem; margin: 1.2rem 0 0.4rem; text-transform: uppercase; letter-spacing: 0.08em; color: var(--dim); }
a { color: var(--accent); }
header { display: flex; flex-wrap: wrap; align-items: baseline; gap: 0.75rem; margin-bottom: 1rem; }
.facts { display: flex; flex-wrap: wrap; gap: 0.5rem 1.5rem; padding: 0.85rem 1rem; margin-bottom: 1.5rem;
  background: var(--panel); border: 1px solid var(--line); border-radius: 8px; }
.fact { display: flex; flex-direction: column; min-width: 7rem; }
.fact b { font-weight: 600; font-variant-numeric: tabular-nums; }
.fact small { color: var(--dim); font-size: 0.75rem; text-transform: uppercase; letter-spacing: 0.06em; }
.badge { display: inline-block; padding: 0.1rem 0.5rem; border-radius: 999px; font-size: 0.75rem;
  border: 1px solid var(--line); color: var(--dim); }
.badge.warn { color: var(--warn); border-color: var(--warn); }
.repo { background: var(--panel); border: 1px solid var(--line); border-radius: 8px;
  padding: 1rem 1.15rem 1.25rem; margin-bottom: 1.25rem; }
.repo-head { display: flex; flex-wrap: wrap; align-items: baseline; gap: 0.6rem; }
.grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(9rem, 1fr)); gap: 0.6rem 1rem; }
.sparks { display: grid; grid-template-columns: repeat(auto-fit, minmax(16rem, 1fr)); gap: 1rem; }
.spark { width: 100%; height: 44px; display: block; }
.spark polyline { fill: none; stroke: var(--spark); stroke-width: 1.6; stroke-linejoin: round; stroke-linecap: round; vector-effect: non-scaling-stroke; }
.spark circle { fill: var(--spark); }
.sparkbox { border: 1px solid var(--line); border-radius: 6px; padding: 0.5rem 0.6rem; }
table { border-collapse: collapse; width: 100%; font-variant-numeric: tabular-nums; }
th, td { text-align: left; padding: 0.25rem 0.6rem 0.25rem 0; border-bottom: 1px solid var(--line); font-size: 0.9rem; }
th { color: var(--dim); font-weight: 500; font-size: 0.78rem; text-transform: uppercase; letter-spacing: 0.06em; }
td.n, th.n { text-align: right; }
pre { background: var(--bg); border: 1px solid var(--line); border-radius: 6px; padding: 0.7rem 0.8rem;
  overflow-x: auto; font: 13px/1.5 ui-monospace, SFMono-Regular, Menlo, Consolas, monospace; }
.links { display: flex; flex-wrap: wrap; gap: 0.4rem 0.9rem; font-size: 0.85rem; }
.muted { color: var(--dim); }
.dedup { flex-basis: 100%; margin: 0.25rem 0 0; font-size: 0.9rem; }
footer { color: var(--dim); font-size: 0.8rem; margin-top: 2rem; }
.events td:first-child { white-space: nowrap; color: var(--dim); font-size: 0.8rem; }
.events tr.warn td:last-child { color: var(--warn); }
/* A long message must wrap inside its column rather than widen the document:
   on a phone the whole page would otherwise scroll sideways. The box scrolls
   too, for the timestamp column, which cannot be broken. */
.events td:last-child { overflow-wrap: anywhere; }
/* The summary table, the fold of idle repos and the list of built-in repos
   not listed (defaults first-run spec §5). <details> is HTML's own
   disclosure: folding takes no script. */
.overview td { white-space: nowrap; }
.overview .badge { margin: 0.05rem 0.2rem 0.05rem 0; }
.overview tr.warn td:first-child a { color: var(--warn); }
details.fold { margin-bottom: 1.25rem; }
details.fold > summary { cursor: pointer; color: var(--dim); padding: 0.35rem 0; }
details.fold[open] > summary { margin-bottom: 0.6rem; }
details.available { background: var(--panel); border: 1px solid var(--line); border-radius: 8px; padding: 0.4rem 1.15rem; }
/* The line to add keeps its leading spaces ("  npm:"). Scoped: the admin UI
   draws from this sheet, and its inline <code> must still wrap. */
details.available code { font: 13px/1.5 ui-monospace, SFMono-Regular, Menlo, Consolas, monospace; white-space: pre; }
/* The operator's top bar and forms (step-3 spec §5): the signed-in
   dashboard and every page of the admin UI draw them from this sheet. */
nav.topbar { display: flex; flex-wrap: wrap; align-items: center; gap: 0.35rem 1rem; padding: 0.55rem 0.9rem;
  margin-bottom: 1.25rem; background: var(--panel); border: 1px solid var(--line); border-radius: 8px; font-size: 0.9rem; }
nav.topbar a { text-decoration: none; }
nav.topbar a[aria-current] { color: var(--ink); font-weight: 600; }
nav.topbar .home { color: var(--ink); font-weight: 600; margin-right: 0.5rem; }
nav.topbar form { margin: 0 0 0 auto; }
button, input, select { font: inherit; }
button { padding: 0.3rem 0.85rem; border: 1px solid var(--line); border-radius: 6px;
  background: var(--panel); color: var(--ink); cursor: pointer; }
button:hover { border-color: var(--accent); }
button.danger { color: var(--warn); border-color: var(--warn); }
input[type=text], input[type=password], input[type=search], input[type=number] { padding: 0.3rem 0.5rem;
  border: 1px solid var(--line); border-radius: 6px; background: var(--bg); color: var(--ink); }
.signin { margin-left: auto; font-size: 0.85rem; }
`

// CSP is the dashboard's Content-Security-Policy: the machine-readable form
// of "works in an air gap". The page's own inline style, and nothing else;
// it is what would catch an external font, image or script slipping into a
// template. Inline SVG is part of the document, not a fetch, so nothing has
// to allow it. It posts no form anywhere, which is what form-action 'none'
// says of the public page (step-3 spec §5).
const CSP = "default-src 'none'; style-src 'unsafe-inline'; base-uri 'none'; " +
	"form-action 'none'; frame-ancestors 'none'"

// CSPForms is CSP for a page with forms: the signed-in dashboard, every page
// of the admin UI and its login page post to this instance and nowhere else
// (step-3 spec §5). Everything else is the same policy.
const CSPForms = "default-src 'none'; style-src 'unsafe-inline'; base-uri 'none'; " +
	"form-action 'self'; frame-ancestors 'none'"

// HumanBytes prints a size the way the dashboard does, for the admin UI's
// pages: one figure must read the same on both.
func HumanBytes(n int64) string { return humanBytes(n) }

// Count prints a number the way the dashboard does, digits grouped.
func Count(n int64) string { return count(n) }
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
		// The built-in repos not listed, which the page offers with the line
		// to add (defaults first-run spec §5.3).
		Catalogue: config.Catalogue(),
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

Run: `gofmt -l . ; go vet ./... && CGO_ENABLED=1 go test -race -count=1 ./internal/dashboard/ ./cmd/kissmirror/`
Expected: `gofmt` prints nothing, `vet` is silent, PASS.

- [ ] **Step 5: Commit**

```bash
git add cmd/kissmirror/serve_cmd.go cmd/kissmirror/serve_defaults_test.go internal/dashboard/overview_test.go internal/dashboard/page.go internal/dashboard/page.tmpl internal/dashboard/status.go internal/dashboard/status_test.go internal/dashboard/style.go internal/dashboard/style_test.go
git commit -m "feat(dashboard,cmd): /_status carries each repo's last use and whether it is idle; the page opens with a summary table, folds idle repos, and lists the built-in repos not listed with the line to add; serve hands the dashboard the catalogue"
```

---

## Amendments, rulings and notes

- **Spec §11** records every amendment the drafting and its reviews made (the error wording and the checks on disabled, differing-format and list-shaped repos; `config show` writing the active repos only; `presets --config` without `data`; `init`'s header and alignment; the summary's name order and columns; when a repo folds; the oci default in the line to add; the start-up line's shape). It was committed before this plan (`127bb76`, `c255f4b`).
- **Rulings of the drafting that the spec leaves to the code:** `checkAliases` compares aliases against the names in the file only, so that a catalogue entry added by an upgrade cannot break a valid file; `Config.Disabled` includes the user's own repos; a `format: ""` on a catalogue name is the ordinary invalid-format error; the exact 7-day boundary is not idle; "unknown", "never" and "just now" in the last-used column.
- **Rebased on Plan G** (`7985ec3`): `npm` is a catalogue entry with the note "the public npm registry"; Plan G's tests that relied on it being on by default now list it (`npm_test.go`, `serve_npm_test.go`, `client_config_cmd_test.go`, `config_cmd_test.go`); the live suite's `start` takes the built-in repos a test lists, and `TestLiveNPM` lists `npm` (run against registry.npmjs.org after the rebase: 70 hits, 0 B from the upstream on the warm run).
- **Rollout:** the private deploy repo must list, in the same deploy, the repos the VM serves today; after this plan an unlisted built-in repo does not exist there. Plan H (apt) is drafted against this plan: its ten repos go into `catalogue:` with notes, and its configuration test checks that they exist only when listed.
- **Known, not this plan's:** `demo/runner`'s fake buildkitd is given one second to answer, which fails under a whole-tree `go test ./...` on a loaded machine (on main before this plan too); it passes alone.
- **Execution (2026-09-25):** the five tasks were transcribed byte for byte and reviewed clean. The final review found `main` had moved on (Plan H apt, Plan J bench), so `main` was merged into the branch (80b23f2), the ten apt repos joined the catalogue with notes, and Plan H's and Plan J's tests stopped writing `builtin_repos`. Fixes after the final review: `/_status` `last_used` null while unknown (3824339), a test of the list with no repo active (5f014b1), no empty `title` (e89189c), the apt guides naming only listed repos with a warning per missing companion (d390b61, 043f89a; the user chose "the guide adapts and warns"), a comment reflow (9dfd50a). The code blocks above are the pre-merge tasks; the branch history is the record of the merge and the fixes. Spec §11.1 records the amendments and the open follow-ups.

