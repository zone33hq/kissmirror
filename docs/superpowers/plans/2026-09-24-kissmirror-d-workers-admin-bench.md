# KissMirror Plan D — Workers, Admin, Dashboard, Packaging and the Benchmark Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Finish step 1 of KissMirror: the housekeeping workers (cleanup, statistics, aggregates, disk watch, reconcile, rebuild), the loopback admin API and the `admin` CLI, the read-only dashboard and `/_status`, packaging (systemd, Docker, Grafana), the offline `index verify`/`restamp`, the crash and live suites and the figures test, a load generator with `make bench`, and a two-VM Scaleway benchmark (`bench/scaleway`, Terraform + `run.sh`) that records the throughput figure per release.

**Architecture:** `internal/workers` holds one pass function per job plus a ticker loop over an injectable clock; every delete goes through `cache.Engine.Delete` under the object's lock, and a pass that finds the index not ready waits. `internal/admin` is an `http.Handler` on the loopback listener plus the client the CLI uses; it depends on neither the workers nor the dashboard (a closure runs cleanup). `internal/dashboard` renders `/_status` (JSON, `v: 1`) and the page from a snapshot the aggregates worker refreshes every 30 s, plus the in-memory tallies since the last statistics flush, so that `/_status`, `/_metrics` and the stats table agree at every instant; the page is `html/template`, embedded CSS, server-drawn SVG sparklines, no script, no external resource. `internal/server` gains the second listener, `/`, `/_status`, one log line for non-repo requests and `trusted_proxies`. The store learns to tell an absent object from one whose stamp is wrong (`ErrNotDescribed`), which is what keeps reconcile from deleting a restored store. The load generator (`test/bench/loadgen`) assigns a class per client (180 on small files, 20 on large) and cancels at the deadline, so the figure is bytes over the duration; `bench/scaleway` deploys two POP2-HC-48C-96G instances (9.6 Gbit/s), seeds, runs HTTP then HTTPS, and writes `out/run-<ts>/results.md` (`RECORD=1` copies it to `bench/results/`).

**Tech Stack:** Go 1.26, standard library only for the new packages; `gopkg.in/yaml.v3`, `modernc.org/sqlite` as before. Terraform ≥ 1.5 with the Scaleway provider (`~> 2.40`, locked), `python3` for the report, Docker for the suites. No new Go dependency.

**Spec:** `docs/superpowers/specs/2026-09-18-kissmirror-core-raw-pypi-design.md` — §4.5 (the stamp check), §9.2–9.3, §10, §11.1–11.6, §13.1 (crash tests, live end-to-end, benchmark, figures test), §13.2 items 6–11; HA design §8 (the reference node, the 10 GbE acceptance). The footer of Plan C ("What later plans build on", "Plan D will have to work around") names what this plan changes in the server and the index.

**How this plan was made:** as Plans B and C — three drafting agents (workers; admin, dashboard, server, packaging; the load generator, the Scaleway benchmark, the suites), one whole-draft review by the strongest model (it rendered the dashboard in a browser, probed the admin API, read the Terraform against the provider's schema and found the reconcile defect with a probe), one fix round in two halves, one scoped re-review; each task checked on a clean checkout (its tests fail before its code, the package builds, vets and passes after it); the tree run under the race detector on macOS and Linux; `make bench` run locally; `terraform validate` on the benchmark. **The plan is assembled from those files: every code block is the file that was tested.** The plan was then executed task by task (Haiku transcription, byte-compared against the draft after every task, a review after each — Opus for the engine, server, security and data-loss tasks — a whole-branch review by the strongest model with a live probe of the binary, and ONE fix wave); the code blocks below are the repository after that wave (see "Amendments after the reviews" at the end). The Scaleway benchmark itself is applied for the first time by the controller after the merge, with the user's go-ahead (about EUR 1–1.50 per run).

## Global Constraints

- Go `1.26`. Module path `github.com/jonhicks/kissmirror`. **No new dependency**: the standard library, `gopkg.in/yaml.v3` and `modernc.org/sqlite` only.
- The binary builds with `CGO_ENABLED=0`; only the race-detector test run sets `CGO_ENABLED=1`. `go vet` is silent with and without `-tags e2e,live,crash,bench`, on darwin and `GOOS=linux`.
- Tests pass on macOS and on Linux, as root and as a plain user. A task that touches `internal/workers`, `internal/server` or `internal/cache` is run several times under `-race` (`-count=5` at least) before it is committed. **No sleep as synchronisation in tests** (fake clocks, `eventually`).
- **The store is the truth, the index is disposable.** A worker that needs the index waits for `Ready()`; cleanup never runs against an index that does not describe the store; reconcile removes only orphans older than one hour and never a pair whose object merely lost its stamp (`ErrNotDescribed`).
- Every delete goes through `cache.Engine.Delete` (the object's lock), so housekeeping never races a commit. Nothing started by a worker outlives `Workers.Close`; `serve` closes workers → engine → index → store.
- The dashboard is read-only: no script, no external resource, a CSP; every state change goes through the loopback admin listener and the CLI. The admin API requires `Content-Type: application/json` on every POST and refuses, on every request, a cross-site `Origin`/`Sec-Fetch-Site` and a `Host` that is not its own (loopback, `localhost` or the configured `admin_listen`), because loopback is a credential against the network, not against the operator's browser.
- Secrets, `Authorization` headers and upstream query strings never appear in a log, an event, `/_status`, the dashboard or a report. `X-Forwarded-*` is honoured only from `trusted_proxies`; `X-Forwarded-For` is read rightmost-untrusted (the first address, from the right, that is not a trusted proxy) and must parse as an IP.
- Metric names and labels are those of §11.4 exactly; labels never carry a package name or a path.
- Errors are prefixed with the package name (`workers: …`, `admin: …`, `dashboard: …`).
- `bench/scaleway` reads credentials only from the repository's `.env` (`SCW_*` lines) and never prints them; Terraform state, plugins and `out/` are git-ignored, the lock file is committed. `run.sh` prompts before `apply` and `destroy` unless `YES=1`.
- Commit after every task with a conventional-commit message. A trailer comes after a blank line (`git commit -m "<subject>" -m "<trailer>"`).
- **Code blocks introduced by ``Create `path`:`` or ``Replace `path`:`` are complete files.** Write them exactly as given; a replaced file is overwritten whole. Some blocks are templates, YAML, HCL, shell, Python, JSON, a unit file or the Makefile: same rule.

---

## File Structure

One line per file the plan creates or replaces (tests sit beside their code; the task number says where):

```
internal/index/index.go                              (replaced) Task 1
internal/index/objects.go                            (replaced) Task 1
internal/index/queries.go                            (replaced) Task 1
internal/index/stats.go                              (replaced) Task 1
internal/index/late.go                               (replaced) Task 1
internal/index/late_query.go                         Task 1
internal/store/store.go                              (replaced) Task 1
internal/store/fs.go                                 (replaced) Task 1
internal/store/fs_ops.go                             (replaced) Task 1
internal/store/fs_walk.go                            (replaced) Task 1
internal/cache/access.go                             (replaced) Task 1
internal/cache/engine.go                             (replaced) Task 1
internal/workers/workers.go                          Task 2
internal/workers/stamps.go                           Task 2
internal/workers/stats.go                            Task 2
internal/workers/aggregates.go                       Task 2
internal/workers/diskwatch.go                        Task 2
internal/workers/cleanup.go                          Task 2
internal/workers/reconcile.go                        Task 2
internal/workers/rebuild.go                          Task 2
cmd/kissmirror/index_cmd.go                          (replaced) Task 3
internal/config/config.go                            (replaced) Task 4
internal/config/raw.go                               (replaced) Task 4
internal/config/resolve.go                           (replaced) Task 4
internal/config/show.go                              (replaced) Task 4
internal/config/defaults.yaml                        (replaced) Task 4
internal/guides/guides.go                            (replaced) Task 4
internal/guides/http.go                              (replaced) Task 4
internal/admin/api.go                                Task 5
internal/admin/client.go                             Task 5
internal/dashboard/status.go                         Task 6
internal/dashboard/page.go                           Task 6
internal/dashboard/page.tmpl                         Task 6
internal/server/server.go                            (replaced) Task 7
internal/server/log.go                               (replaced) Task 7
internal/server/middleware.go                        (replaced) Task 7
internal/server/writer.go                            (replaced) Task 7
internal/server/admin.go                             Task 7
cmd/kissmirror/serve_cmd.go                          (replaced) Task 7
cmd/kissmirror/admin_cmd.go                          Task 8
contrib/systemd/kissmirror.service                   Task 8
contrib/docker/Dockerfile                            Task 8
contrib/grafana/kissmirror.json                      Task 8
test/bench/loadgen/main.go                           Task 9
test/bench/loadgen/seed.go                           Task 9
test/bench/loadgen/run.go                            Task 9
test/bench/loadgen/stats.go                          Task 9
test/bench/loadgen/promdelta.go                      Task 9
test/bench/loadgen/report.go                         Task 9
test/bench/local.sh                                  Task 9
bench/scaleway/versions.tf                           Task 11
bench/scaleway/variables.tf                          Task 11
bench/scaleway/main.tf                               Task 11
bench/scaleway/outputs.tf                            Task 11
bench/scaleway/cloud-init/server.yaml.tftpl          Task 11
bench/scaleway/cloud-init/client.yaml.tftpl          Task 11
bench/scaleway/run.sh                                Task 11
bench/scaleway/report.py                             Task 11
bench/scaleway/README.md                             Task 11
bench/scaleway/.terraform.lock.hcl                   Task 11
bench/results/README.md                              Task 11
Makefile                                             (replaced) Task 11
.gitignore                                           (replaced) Task 11
```

---

### Task 1: Foundations for housekeeping: what the store, the index and the engine must tell the workers

Housekeeping needs distinctions the read path never did. The store learns to tell an absent object from one that is there but does not carry its sidecar's stamp (`ErrNotDescribed`, wrapping `ErrNotFound` so the engine's miss path is unchanged): `Orphans` leaves such a pair alone and counts it in `Notices`, because a data directory restored with a backup tool that lost nanosecond modification times must be repaired by `index restamp`, never deleted by reconcile. `Orphan` carries its `ModTime` and `RemoveOrphan` refuses a file that changed since it was reported (`ErrOrphanChanged`). The index's `Reset` clears its completion flag before deleting the rows, in one transaction (Plan A's parked item), gains `Page` (a keyed scan a writer can use, where `Each` holds a read transaction), `ReconciledAt`/`SetReconciledAt` (so a weekly job survives restarts), `Counters.Sub/ClampZero/IsZero`, `ErrNoIndex`, and `Late` delegates every query the workers and the admin API make (`List`/`Search` in `late_query.go`) and takes a try-lock in `Fill(ctx) bool` so two rebuilds never run at once. The engine gains `Stamps.Restore` (a failed access batch goes back into the sharded map, never lost) and `DeleteRowIfGone` (re-`Stat` under the object's lock, delete the row only when the object is really absent). `FS` exposes `MetaRoot`, `ObjectRoot`, `ObjectPath` for the offline commands.

**Files:**
- Replace: `internal/index/index.go`
- Replace: `internal/index/objects.go`
- Replace: `internal/index/queries.go`
- Replace: `internal/index/stats.go`
- Replace: `internal/index/late.go`
- Create: `internal/index/late_query.go`
- Replace: `internal/store/store.go`
- Replace: `internal/store/fs.go`
- Replace: `internal/store/fs_ops.go`
- Replace: `internal/store/fs_walk.go`
- Replace: `internal/cache/access.go`
- Replace: `internal/cache/engine.go`
- Test: `internal/index/objects_test.go`
- Test: `internal/index/queries_test.go`
- Test: `internal/index/late_test.go`
- Test: `internal/store/fs_walk_test.go`
- Test: `internal/cache/deleterow_test.go`
- Test: `internal/cache/access_test.go`

**Interfaces:**
- Consumes: Plans A–C.
- Produces: `store.ErrNotDescribed`, `store.ErrOrphanChanged`, `store.Notices{Undescribed int}` (returned by `(*FS).Orphans(ctx, olderThan, fn) (Notices, error)`), `Orphan.ModTime`, `(*FS).MetaRoot/ObjectRoot/ObjectPath`; `index.ErrNoIndex`, `(*Index).Page(after Row, limit int) ([]Row, error)`, `ReconciledAt() (time.Time, error)`, `SetReconciledAt(time.Time) error`, `(*Counters).Sub(Counters)`, `ClampZero()`, `(Counters).IsZero() bool`; `(*Late)`: `ApplyAccess`, `AddStats`, `PruneStats`, `HourlyStats`, `WindowStats`, `Totals`, `Aggregates`, `TopPackages`, `Unused`, `LRU`, `TotalSize`, `Get`, `Page`, `Each`, `List`, `Search`, `ReconciledAt`, `SetReconciledAt` (each answering `ErrNoIndex` — or empty and nil for reads — while there is no index), `Fill(ctx) bool` (false when one was already under way); `cache.(*Stamps).Restore(batch []index.Access)`, `cache.(*Engine).DeleteRowIfGone(ctx, id) (bool, error)`.

- [ ] **Step 1: Write the failing tests**

Replace `internal/index/objects_test.go`:

```go
package index

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/store"
)

var t0 = time.Date(2026, 9, 18, 12, 0, 0, 0, time.UTC)

func row(repo, upstream, key, kind, name string, size int64, lastAccess time.Time) Row {
	return Row{
		Repo: repo, Upstream: upstream, Key: key, Kind: kind, Name: name,
		Size: size, SHA256: strings.Repeat("ab", 32), FetchedAt: t0, LastAccess: lastAccess,
	}
}

func mustUpsert(t *testing.T, ix *Index, rows ...Row) {
	t.Helper()
	for _, r := range rows {
		if err := ix.Upsert(r); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRowFromMeta(t *testing.T) {
	m := &store.Meta{
		Repo: "pypi", Upstream: "pypi.org", Key: "files/pkg/pkg-1.0.whl", Kind: store.KindFile,
		Name: "pkg", Size: 7, SHA256: strings.Repeat("ab", 32),
		FetchedAt: t0.Add(123 * time.Millisecond),
	}
	got := RowFromMeta(m, t0.Add(time.Hour))
	want := Row{
		Repo: "pypi", Upstream: "pypi.org", Key: "files/pkg/pkg-1.0.whl", Kind: "file", Name: "pkg",
		Size: 7, SHA256: m.SHA256, FetchedAt: m.FetchedAt, LastAccess: t0.Add(time.Hour),
	}
	if got != want {
		t.Fatalf("got %+v", got)
	}
}

func TestUpsertGetDelete(t *testing.T) {
	ix := newIndex(t)
	r := row("pypi", "pypi.org", "files/pkg/pkg-1.0.whl", "file", "pkg", 7, t0)
	mustUpsert(t, ix, r)
	got, ok, err := ix.Get(r.Repo, r.Upstream, r.Key)
	if err != nil || !ok || got != r {
		t.Fatalf("got %+v, %v, %v", got, ok, err)
	}
	if _, ok, _ := ix.Get("pypi", "pypi.org", "absent"); ok {
		t.Error("an absent row was found")
	}
	if err := ix.Delete(r.Repo, r.Upstream, r.Key); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := ix.Get(r.Repo, r.Upstream, r.Key); ok {
		t.Error("the row survived Delete")
	}
	if err := ix.Delete(r.Repo, r.Upstream, r.Key); err != nil {
		t.Errorf("deleting twice: %v", err)
	}
}

func TestUpsertKeepsHitsAndTheLaterAccess(t *testing.T) {
	ix := newIndex(t)
	r := row("pypi", "pypi.org", "simple/pkg/page", "page", "pkg", 10, t0)
	mustUpsert(t, ix, r)
	if err := ix.ApplyAccess([]Access{{Repo: r.Repo, Upstream: r.Upstream, Key: r.Key, At: t0.Add(2 * time.Hour), Hits: 5}}); err != nil {
		t.Fatal(err)
	}
	// The page is fetched again: new size, and an older access time than
	// the one on record.
	r.Size, r.LastAccess = 20, t0.Add(time.Hour)
	mustUpsert(t, ix, r)
	got, _, _ := ix.Get(r.Repo, r.Upstream, r.Key)
	if got.Size != 20 || got.Hits != 5 || !got.LastAccess.Equal(t0.Add(2*time.Hour)) {
		t.Fatalf("got %+v", got)
	}
}

func TestApplyAccess(t *testing.T) {
	ix := newIndex(t)
	a := row("pypi", "pypi.org", "files/a/a-1.whl", "file", "a", 1, t0)
	b := row("pypi", "pypi.org", "files/b/b-1.whl", "file", "b", 1, t0)
	mustUpsert(t, ix, a, b)
	err := ix.ApplyAccess([]Access{
		{Repo: "pypi", Upstream: "pypi.org", Key: a.Key, At: t0.Add(time.Minute), Hits: 3},
		{Repo: "pypi", Upstream: "pypi.org", Key: a.Key, At: t0.Add(time.Second), Hits: 1},
		{Repo: "pypi", Upstream: "pypi.org", Key: "files/unknown", At: t0, Hits: 9},
	})
	if err != nil {
		t.Fatal(err)
	}
	gotA, _, _ := ix.Get("pypi", "pypi.org", a.Key)
	gotB, _, _ := ix.Get("pypi", "pypi.org", b.Key)
	if gotA.Hits != 4 || !gotA.LastAccess.Equal(t0.Add(time.Minute)) {
		t.Errorf("a: %+v", gotA)
	}
	if gotB.Hits != 0 || !gotB.LastAccess.Equal(t0) {
		t.Errorf("b: %+v", gotB)
	}
	if err := ix.ApplyAccess(nil); err != nil {
		t.Errorf("an empty batch: %v", err)
	}
}

func TestEachAndReset(t *testing.T) {
	ix := newIndex(t)
	mustUpsert(t, ix,
		row("pypi", "pypi.org", "files/a/a-1.whl", "file", "a", 1, t0),
		row("tools", "up", "x/y", "raw", "", 1, t0))
	if err := setComplete(ix.w, 1); err != nil {
		t.Fatal(err)
	}
	var keys []string
	err := ix.Each(context.Background(), func(r Row) error {
		keys = append(keys, r.Repo+"/"+r.Key)
		return nil
	})
	if err != nil || len(keys) != 2 || keys[0] != "pypi/files/a/a-1.whl" || keys[1] != "tools/x/y" {
		t.Fatalf("keys %v, %v", keys, err)
	}
	if err := ix.Reset(); err != nil {
		t.Fatal(err)
	}
	if ix.Ready() || tableCount(t, ix, "objects") != 0 {
		t.Fatal("Reset must empty the table and mark the index not ready")
	}
}

// TestAnInterruptedResetLeavesTheIndexNotReady is the order of the two
// statements of Reset: the flag goes first, so that a process that dies
// between them — or a transaction that never commits — comes back to an
// index that asks to be rebuilt, never to one that calls itself complete and
// holds nothing.
func TestAnInterruptedResetLeavesTheIndexNotReady(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	ix, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	mustUpsert(t, ix, row("tools", "up", "x/y", "raw", "", 1, t0))
	if err := setComplete(ix.w, 1); err != nil {
		t.Fatal(err)
	}
	// The first half of Reset, and then the crash.
	if err := setComplete(ix.w, 0); err != nil {
		t.Fatal(err)
	}
	ix.Close()

	ix, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer ix.Close()
	if ix.Ready() {
		t.Error("an index whose completion flag was cleared must not be ready")
	}
	if n := tableCount(t, ix, "objects"); n != 1 {
		t.Errorf("objects = %d, want 1: the rows an interrupted Reset left are harmless, the flag is what matters", n)
	}
}

// TestResetIsOneTransaction checks that nothing of a Reset that failed is
// applied: the rows and the flag move together.
func TestResetIsOneTransaction(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	ix, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	mustUpsert(t, ix, row("tools", "up", "x/y", "raw", "", 1, t0))
	if err := setComplete(ix.w, 1); err != nil {
		t.Fatal(err)
	}
	if err := ix.Reset(); err != nil {
		t.Fatal(err)
	}
	ix.Close()

	ix, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer ix.Close()
	if ix.Ready() || tableCount(t, ix, "objects") != 0 {
		t.Fatalf("after a Reset that committed: ready %v, objects %d", ix.Ready(), tableCount(t, ix, "objects"))
	}
}
```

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
	want := []Aggregate{
		{Repo: "pypi", Bytes: 3400, Objects: 4, Packages: 2},
		{Repo: "tools", Bytes: 50000, Objects: 1, Packages: 0},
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

Replace `internal/index/late_test.go`:

```go
package index

import (
	"context"
	"errors"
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
	// The two writes whose content exists nowhere else say so, instead: their
	// callers keep the period and the batch and write them after the open.
	if err := l.AddStats(1, map[string]Counters{"pypi": {ClientRequests: 1}}); !errors.Is(err, ErrNoIndex) {
		t.Errorf("AddStats without an index = %v, want ErrNoIndex", err)
	}
	if err := l.ApplyAccess([]Access{{Repo: "pypi", Upstream: "up", Key: "a"}}); !errors.Is(err, ErrNoIndex) {
		t.Errorf("ApplyAccess without an index = %v, want ErrNoIndex", err)
	}
}

// The weekly reconcile's schedule outlives the process: it is the data
// directory's, or an instance restarted every week never reconciles.
func TestReconciledAtIsRemembered(t *testing.T) {
	path := filepath.Join(t.TempDir(), "index.sqlite")
	ix, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if at, err := ix.ReconciledAt(); err != nil || !at.IsZero() {
		t.Fatalf("a new index = %s, %v, want the zero time", at, err)
	}
	when := time.Date(2026, 9, 18, 11, 30, 0, 0, time.UTC)
	if err := ix.SetReconciledAt(when); err != nil {
		t.Fatal(err)
	}
	ix.Close()

	again, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	if at, err := again.ReconciledAt(); err != nil || !at.Equal(when) {
		t.Fatalf("after a restart = %s, %v, want %s", at, err, when)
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

// The other half of the same ruling: a rebuild after a late open that is cut
// short by a shutdown must be retried at the next start. The file on disk said
// "complete" before the walk began, so the flag has to go down first, or the
// next process opens an index that calls itself ready and has no row for
// anything committed during the outage.
func TestARebuildInterruptedAfterALateOpenIsRetried(t *testing.T) {
	st := newStore(t)
	path := filepath.Join(t.TempDir(), "index.sqlite")
	putObject(t, st, store.ID{Repo: "pypi", Upstream: "up", Key: "files/requests/r-1.whl"}, store.KindFile, "requests", "wheel")

	// An index that was built once and calls itself complete.
	first, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := first.Rebuild(context.Background(), st, time.Now()); err != nil {
		t.Fatal(err)
	}
	first.Close()

	l, _ := newLate(t, path, st)
	// What a late open leaves behind: a ready index, and every write made
	// while it was absent gone.
	if err := l.open(true); err != nil {
		t.Fatal(err)
	}
	putObject(t, st, store.ID{Repo: "pypi", Upstream: "up", Key: "files/flask/f-1.whl"}, store.KindFile, "flask", "wheel")

	// The rebuild is cut short, the way a SIGTERM cuts it.
	stopped, cancel := context.WithCancel(context.Background())
	cancel()
	l.Fill(stopped)
	l.Close()

	again, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	if again.Ready() {
		t.Fatal("the index opened ready after a rebuild that never finished")
	}
	// The rows of the interrupted rebuild are kept: upserts are idempotent and
	// the hits of what is there are worth more than a clean slate.
	names, err := again.Names("pypi")
	if err != nil {
		t.Fatal(err)
	}
	if len(names) != 1 || names[0] != "requests" {
		t.Errorf("names %v: the rows of the interrupted rebuild were dropped", names)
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

Replace `internal/store/fs_walk_test.go`:

```go
package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

func rawID(key string) ID { return ID{Repo: "tools", Upstream: "up", Key: key} }

// must fails the test when a step of its setup fails.
func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// age sets the modification time of a file two hours back, past OrphanGrace.
func age(t *testing.T, path string) {
	t.Helper()
	old := time.Now().Add(-2 * time.Hour)
	must(t, os.Chtimes(path, old, old))
}

func walkKeys(t *testing.T, s *FS) []string {
	t.Helper()
	var keys []string
	err := s.Walk(ctx, func(m *Meta) error {
		keys = append(keys, m.ID().String())
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(keys)
	return keys
}

func TestWalk(t *testing.T) {
	s := newFS(t)
	if keys := walkKeys(t, s); len(keys) != 0 {
		t.Fatalf("empty store: %v", keys)
	}
	put(t, s, wheel, "abc")
	put(t, s, rawID("a/b.tar.gz"), "abc")
	put(t, s, rawID("gone"), "abc")
	put(t, s, rawID("restamped"), "abc")
	must(t, os.Remove(s.objectPath(rawID("gone"))))
	old := time.Now().Add(-time.Hour)
	must(t, os.Chtimes(s.objectPath(rawID("restamped")), old, old))
	must(t, os.WriteFile(filepath.Join(s.Root(), "meta", "tools", "up", "junk.json"), []byte("{"), 0o644))
	must(t, os.WriteFile(filepath.Join(s.Root(), "meta", "tools", "up", "README"), []byte("stray"), 0o644))

	want := []string{wheel.String(), "tools/up/a/b.tar.gz"}
	sort.Strings(want)
	got := walkKeys(t, s)
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("walk: %v, want %v", got, want)
	}
}

func TestWalkStops(t *testing.T) {
	s := newFS(t)
	put(t, s, rawID("a"), "abc")
	put(t, s, rawID("b"), "abc")
	stop := errors.New("stop")
	if err := s.Walk(ctx, func(*Meta) error { return stop }); !errors.Is(err, stop) {
		t.Fatalf("got %v", err)
	}
}

func orphans(t *testing.T, s *FS, olderThan time.Duration) map[string]string {
	t.Helper()
	found := map[string]string{}
	_, err := s.Orphans(ctx, olderThan, func(o Orphan) error {
		rel, _ := filepath.Rel(s.Root(), o.Path)
		found[filepath.ToSlash(rel)] = o.Reason
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func TestOrphans(t *testing.T) {
	s := newFS(t)
	put(t, s, rawID("healthy"), "abc")
	put(t, s, rawID("no-object"), "abc")
	put(t, s, rawID("no-sidecar"), "abc")
	must(t, os.Remove(s.objectPath(rawID("no-object"))))
	must(t, os.Remove(s.metaPath(rawID("no-sidecar"))))
	must(t, os.WriteFile(filepath.Join(s.Root(), "meta", "tools", "up", "junk.json"), []byte("{"), 0o644))

	// Everything is young: a commit may be in progress.
	if found := orphans(t, s, OrphanGrace); len(found) != 0 {
		t.Fatalf("young orphans must be left alone: %v", found)
	}
	want := map[string]string{
		"meta/tools/up/no-object.json": ReasonNoObject,
		"meta/tools/up/junk.json":      ReasonUnreadable,
		"objects/tools/up/no-sidecar":  ReasonNoSidecar,
	}
	found := orphans(t, s, 0)
	if len(found) != len(want) {
		t.Fatalf("orphans: %v, want %v", found, want)
	}
	for path, reason := range want {
		if found[path] != reason {
			t.Errorf("%s: %q, want %q", path, found[path], reason)
		}
	}
	for path := range found {
		if err := s.RemoveOrphan(ctx, Orphan{Path: filepath.Join(s.Root(), filepath.FromSlash(path))}); err != nil {
			t.Fatal(err)
		}
	}
	if found := orphans(t, s, 0); len(found) != 0 {
		t.Fatalf("after removal: %v", found)
	}
	if _, err := s.Stat(ctx, rawID("healthy")); err != nil {
		t.Errorf("the healthy object must survive: %v", err)
	}
}

// TestOrphansLeaveAPairWhoseObjectLostItsStamp is the store half of the one
// failure that could delete a whole cache: a data directory restored by a
// backup tool that rounds modification times to the second. Both files are
// there, the object simply no longer carries the sidecar's fetched_at. It is
// not an orphan on either side — it is what `index restamp` repairs — and the
// walk only counts it.
func TestOrphansLeaveAPairWhoseObjectLostItsStamp(t *testing.T) {
	s := newFS(t)
	id := rawID("restored.tar.gz")
	put(t, s, id, "abc")
	object, sidecar := s.objectPath(id), s.metaPath(id)
	// What tar's default format does: the nanoseconds go.
	m, err := s.readMeta(id)
	must(t, err)
	rounded := m.FetchedAt.Truncate(time.Second)
	if rounded.Equal(m.FetchedAt) {
		rounded = rounded.Add(-time.Second)
	}
	must(t, os.Chtimes(object, rounded, rounded))
	// Both files are two hours old, past the grace period.
	age(t, object)
	age(t, sidecar)
	must(t, os.Chtimes(object, rounded, rounded))

	if _, err := s.Stat(ctx, id); !errors.Is(err, ErrNotDescribed) {
		t.Fatalf("Stat = %v, want ErrNotDescribed", err)
	}
	if !errors.Is(ErrNotDescribed, ErrNotFound) {
		t.Fatal("ErrNotDescribed must still be a cache miss")
	}
	var reported []Orphan
	notices, err := s.Orphans(ctx, 0, func(o Orphan) error {
		reported = append(reported, o)
		return nil
	})
	must(t, err)
	if len(reported) != 0 {
		t.Fatalf("a restamped pair was reported as garbage: %v", reported)
	}
	if notices.Undescribed != 1 {
		t.Errorf("Undescribed = %d, want 1", notices.Undescribed)
	}
	for _, path := range []string{object, sidecar} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("%s: %v", path, err)
		}
	}
	if keys := walkKeys(t, s); len(keys) != 0 {
		t.Errorf("Walk must still skip the pair: %v", keys)
	}
}

func TestRemoveOrphanStaysInside(t *testing.T) {
	s := newFS(t)
	outside := filepath.Join(t.TempDir(), "precious")
	must(t, os.WriteFile(outside, []byte("x"), 0o644))
	format := filepath.Join(s.Root(), "kissmirror.json")
	put(t, s, rawID("dir/file"), "abc")
	for _, path := range []string{
		outside,
		format,
		filepath.Join(s.Root(), "objects", "..", "kissmirror.json"),
		filepath.Join(s.Root(), "objects") + "/../kissmirror.json",
		filepath.Join(s.Root(), "objects", "tools", "up", "dir"), // a directory
	} {
		if err := s.RemoveOrphan(ctx, Orphan{Path: path}); err == nil {
			t.Errorf("RemoveOrphan(%q): want an error", path)
		}
	}
	for _, path := range []string{outside, format} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("a file outside the trees was touched: %v", err)
		}
	}
	if _, err := s.Stat(ctx, rawID("dir/file")); err != nil {
		t.Errorf("dir/file must survive: %v", err)
	}
	if err := s.RemoveOrphan(ctx, Orphan{Path: filepath.Join(s.Root(), "objects", "gone")}); err != nil {
		t.Errorf("a missing orphan is not an error: %v", err)
	}
}

// TestRemoveOrphanRefusesAFileThatChanged is what protects a live object
// from a list of orphans that is minutes old: reconcile paces itself, and a
// commit can write a real sidecar at the path of one it reported.
func TestRemoveOrphanRefusesAFileThatChanged(t *testing.T) {
	s := newFS(t)
	put(t, s, rawID("no-sidecar"), "abc")
	must(t, os.Remove(s.metaPath(rawID("no-sidecar"))))

	var reported Orphan
	_, err := s.Orphans(ctx, 0, func(o Orphan) error {
		reported = o
		return nil
	})
	must(t, err)
	if reported.ModTime.IsZero() {
		t.Fatal("an orphan must carry the modification time it was reported with")
	}
	// The file is written again: it is a new file at an old path now.
	later := reported.ModTime.Add(time.Second)
	must(t, os.Chtimes(reported.Path, later, later))
	if err := s.RemoveOrphan(ctx, reported); !errors.Is(err, ErrOrphanChanged) {
		t.Fatalf("RemoveOrphan = %v, want ErrOrphanChanged", err)
	}
	if _, err := os.Stat(reported.Path); err != nil {
		t.Fatalf("the file was removed anyway: %v", err)
	}
	reported.ModTime = later
	if err := s.RemoveOrphan(ctx, reported); err != nil {
		t.Fatalf("the same orphan, reported again: %v", err)
	}
}

func TestDiskUsage(t *testing.T) {
	s := newFS(t)
	u, err := s.DiskUsage(ctx)
	if err != nil || u.TotalBytes == 0 || u.FreeBytes > u.TotalBytes {
		t.Fatalf("%+v, %v", u, err)
	}
	// A cache of many small files can run out of inodes while the bytes
	// still look healthy. Some filesystems (btrfs) report no inode count at
	// all, and report 0 for both.
	if u.FreeInodes > u.TotalInodes {
		t.Fatalf("inodes: %+v", u)
	}
}

// A sidecar that cannot be examined is never an orphan: what Orphans
// reports gets deleted.
func TestOrphansNeverReportWhatTheyCannotExamine(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads every file")
	}
	s := newFS(t)
	put(t, s, rawID("locked"), "abc")
	sidecar := s.metaPath(rawID("locked"))
	age(t, sidecar)
	must(t, os.Chmod(sidecar, 0o000))
	t.Cleanup(func() { os.Chmod(sidecar, 0o600) })

	var reported []Orphan
	_, err := s.Orphans(ctx, OrphanGrace, func(o Orphan) error {
		reported = append(reported, o)
		return nil
	})
	if len(reported) != 0 {
		t.Fatalf("reported %v", reported)
	}
	if err == nil || !strings.Contains(err.Error(), "1 entries could not be examined") {
		t.Fatalf("got %v, want an error that counts the entry", err)
	}
	if keys := walkKeys(t, s); len(keys) != 0 {
		t.Errorf("Walk must skip what it cannot examine: %v", keys)
	}
}

// A sidecar written by a later version of the format is not garbage.
func TestNewerSidecarsAreLeftAlone(t *testing.T) {
	s := newFS(t)
	put(t, s, rawID("future"), "abc")
	sidecar := s.metaPath(rawID("future"))
	b, err := os.ReadFile(sidecar)
	must(t, err)
	newer := strings.Replace(string(b), `"v": 1`, `"v": 2`, 1)
	if newer == string(b) {
		t.Fatal("the sidecar does not hold \"v\": 1")
	}
	must(t, os.WriteFile(sidecar, []byte(newer), 0o600))
	age(t, sidecar)
	age(t, s.objectPath(rawID("future")))

	if found := orphans(t, s, OrphanGrace); len(found) != 0 {
		t.Fatalf("a newer sidecar or its object was reported: %v", found)
	}
	if keys := walkKeys(t, s); len(keys) != 0 {
		t.Errorf("this version cannot describe it, so Walk skips it: %v", keys)
	}
	if _, err := s.Stat(ctx, rawID("future")); !errors.Is(err, ErrNotFound) {
		t.Errorf("Stat: %v, want ErrNotFound", err)
	}
}

// An object whose kind a later version introduced is a normal object here:
// it is walked, it opens, and reconcile must not report it as an orphan.
func TestUnknownKindIsAFullObject(t *testing.T) {
	s := newFS(t)
	id := rawID("blob")
	put(t, s, id, "abc")
	sidecar := s.metaPath(id)
	b, err := os.ReadFile(sidecar)
	must(t, err)
	unknown := strings.Replace(string(b), `"kind": "file"`, `"kind": "blob"`, 1)
	if unknown == string(b) {
		t.Fatal("the sidecar does not hold \"kind\": \"file\"")
	}
	must(t, os.WriteFile(sidecar, []byte(unknown), 0o600))

	if found := orphans(t, s, 0); len(found) != 0 {
		t.Fatalf("an unknown kind was reported as an orphan: %v", found)
	}
	if keys := walkKeys(t, s); len(keys) != 1 || keys[0] != id.String() {
		t.Fatalf("Walk: %v", keys)
	}
	obj, m, err := s.Open(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	defer obj.Close()
	if m.Kind != "blob" {
		t.Errorf("kind: %q", m.Kind)
	}
}

func TestWalkAndOrphansStopWhenCancelled(t *testing.T) {
	s := newFS(t)
	put(t, s, rawID("a"), "abc")
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := s.Walk(cancelled, func(*Meta) error { return nil }); !errors.Is(err, context.Canceled) {
		t.Errorf("Walk: %v", err)
	}
	if _, err := s.Orphans(cancelled, 0, func(Orphan) error { return nil }); !errors.Is(err, context.Canceled) {
		t.Errorf("Orphans: %v", err)
	}
}
```

Create `internal/cache/deleterow_test.go`:

```go
package cache

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/store"
)

// TestDeleteRowIfGone is reconcile's delete. The row of an object that is
// really gone goes; the row of one that is there stays, and so does the row
// of one whose stamp a backup broke — that file is on disk, takes room, and
// `index restamp` repairs it.
func TestDeleteRowIfGone(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	ctx := context.Background()

	live := store.ID{Repo: "tools", Upstream: "up", Key: "live.bin"}
	gone := store.ID{Repo: "tools", Upstream: "up", Key: "gone.bin"}
	restamped := store.ID{Repo: "tools", Upstream: "up", Key: "restamped.bin"}
	for _, id := range []store.ID{live, gone, restamped} {
		commitObject(t, g, id, "bytes")
	}
	if err := g.st.Delete(ctx, gone); err != nil {
		t.Fatal(err)
	}
	// What a restore that rounds modification times leaves behind.
	m, err := g.st.Stat(ctx, restamped)
	if err != nil {
		t.Fatal(err)
	}
	rounded := m.FetchedAt.Truncate(time.Second).Add(-time.Second)
	if err := os.Chtimes(g.st.ObjectPath(restamped), rounded, rounded); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		id   store.ID
		want bool
	}{{live, false}, {gone, true}, {restamped, false}} {
		removed, err := g.eng.DeleteRowIfGone(ctx, tc.id)
		if err != nil {
			t.Fatalf("%s: %v", tc.id, err)
		}
		if removed != tc.want {
			t.Errorf("DeleteRowIfGone(%s) = %v, want %v", tc.id, removed, tc.want)
		}
		if _, ok, err := g.ix.Get(tc.id.Repo, tc.id.Upstream, tc.id.Key); err != nil || ok == tc.want {
			t.Errorf("%s: row present %v, want %v", tc.id, ok, !tc.want)
		}
	}
}

// commitObject stores one object with its row, the way a fill does.
func commitObject(t *testing.T, g *rig, id store.ID, body string) {
	t.Helper()
	tmp, err := g.st.TempFile()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tmp.WriteString(body); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(body))
	m := &store.Meta{
		Kind: store.KindRaw, Size: int64(len(body)), ContentType: "application/octet-stream",
		SHA256: hex.EncodeToString(sum[:]),
		URL:    "https://up.invalid/" + id.Key, FetchedAt: g.clock.now(), CheckedAt: g.clock.now(),
	}
	if err := g.st.Commit(context.Background(), id, tmp, m); err != nil {
		t.Fatal(err)
	}
	if err := g.ix.Upsert(index.RowFromMeta(m, g.clock.now())); err != nil {
		t.Fatal(err)
	}
}
```

Create `internal/cache/access_test.go`:

```go
package cache

import (
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/store"
)

// Record and Restore share one merge rule: hits add up and the later access
// time wins, whichever of the two put the entry there.
func TestStampsMergeHitsAndKeepTheLatestAccess(t *testing.T) {
	at := time.Date(2026, 9, 18, 11, 30, 0, 0, time.UTC)
	id := store.ID{Repo: "tools", Upstream: "up", Key: "a.txt"}
	s := newStamps()

	s.Record(id, at)
	s.Record(id, at.Add(-time.Hour)) // an older stamp never moves the time back
	s.Record(id, at.Add(time.Minute))
	// What a failed flush puts back: the batch of an earlier drain, merged
	// with everything recorded since.
	s.Restore([]index.Access{{Repo: id.Repo, Upstream: id.Upstream, Key: id.Key,
		At: at.Add(2 * time.Minute), Hits: 4}})

	batch := s.Drain()
	if len(batch) != 1 {
		t.Fatalf("the batch holds one entry per object: %+v", batch)
	}
	if got := batch[0]; got.Hits != 7 || !got.At.Equal(at.Add(2*time.Minute)) {
		t.Fatalf("%+v: three hits plus the four put back, at the latest access", got)
	}
	if rest := s.Drain(); len(rest) != 0 {
		t.Fatalf("a drain empties the batch: %+v", rest)
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./internal/index/ ./internal/store/ ./internal/cache/`
Expected: FAIL to build with `undefined: ErrNotDescribed`, `ix.Page undefined`, `e.DeleteRowIfGone undefined` and others.

- [ ] **Step 3: Write the implementation**

Replace `internal/index/index.go`:

```go
// Package index is the disposable SQLite cache of the sidecars, plus the
// hourly statistics (spec §9). Serving a page or a file never uses it; only
// listing, search, statistics and cleanup do. It is never migrated: a table
// whose version differs is dropped and rebuilt.
package index

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// FileName is the name of the index inside the data directory.
const FileName = "index.sqlite"

const (
	objectsVersion = 1
	statsVersion   = 1
	readers        = 4
	// completeName is the row of the schema table that says whether a
	// rebuild ever finished: 1 after Rebuild, 0 from the creation of the
	// objects table and from Reset. The table alone cannot say it, because
	// an interrupted rebuild leaves a table that exists and describes only
	// part of the store.
	completeName = "objects_complete"
	// reconciledName is the row of the schema table that holds the Unix time
	// of the last finished reconcile pass. The schema table is a name/integer
	// store and this is an integer about the store's own state, so it needs
	// no table of its own; it survives a restart, which is the point — an
	// instance restarted every week for updates would otherwise never
	// reconcile.
	reconciledName = "reconciled_at"
	// walLimit caps the WAL file. SQLite never shrinks one without it, and
	// a long cursor whose callback writes can grow it without end.
	walLimit = 64 << 20
)

const createObjects = `
CREATE TABLE objects (
  repo        TEXT NOT NULL,
  upstream    TEXT NOT NULL,
  key         TEXT NOT NULL,
  kind        TEXT NOT NULL,
  name        TEXT NOT NULL DEFAULT '',
  size        INTEGER NOT NULL,
  sha256      TEXT NOT NULL,
  fetched_at  INTEGER NOT NULL,
  last_access INTEGER NOT NULL,
  hits        INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (repo, upstream, key)
) WITHOUT ROWID;
CREATE INDEX objects_lru      ON objects (last_access);
CREATE INDEX objects_repo_lru ON objects (repo, last_access);
CREATE INDEX objects_name     ON objects (repo, name);
`

const createStats = `
CREATE TABLE stats (
  repo                TEXT NOT NULL,
  hour                INTEGER NOT NULL,
  client_requests     INTEGER NOT NULL DEFAULT 0,
  hits                INTEGER NOT NULL DEFAULT 0,
  misses              INTEGER NOT NULL DEFAULT 0,
  stale               INTEGER NOT NULL DEFAULT 0,
  notfound            INTEGER NOT NULL DEFAULT 0,
  passthrough         INTEGER NOT NULL DEFAULT 0,
  denied              INTEGER NOT NULL DEFAULT 0,
  errors              INTEGER NOT NULL DEFAULT 0,
  upstream_requests   INTEGER NOT NULL DEFAULT 0,
  upstream_errors     INTEGER NOT NULL DEFAULT 0,
  bytes_from_cache    INTEGER NOT NULL DEFAULT 0,
  bytes_from_upstream INTEGER NOT NULL DEFAULT 0,
  bytes_fetched       INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (repo, hour)
) WITHOUT ROWID;
`

// Index wraps one SQLite database through two handles: w, a single writer
// connection (SQLite has one writer anyway), and r, a pool of readers. WAL
// lets the readers run beside the writer without blocking either way.
type Index struct {
	w, r     *sql.DB
	ready    atomic.Bool
	replaced error
}

func dsn(path string) string {
	return "file:" + escapePath(path) +
		"?_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=busy_timeout(5000)" +
		fmt.Sprintf("&_pragma=journal_size_limit(%d)", walLimit)
}

// escapePath hides from the URI of the DSN the three characters it reads
// itself: '?' and '#' end the path, and '%' starts an escape. A data
// directory is a name the user chose, so it can hold any of them.
func escapePath(path string) string {
	return strings.NewReplacer("%", "%25", "?", "%3f", "#", "%23").Replace(path)
}

// Open opens or creates the index. A file that SQLite cannot read as a
// database is a lost cache, not a failure: it is removed and a new one is
// created, and Replaced tells the caller. Every other failure (a lock held by
// another program, a full disk, a permission problem) is returned, and the
// file is left alone: a good index must not be destroyed because the moment
// was bad.
func Open(path string) (*Index, error) {
	ix, err := open(path)
	if err == nil {
		return ix, nil
	}
	if !unusable(err) {
		return nil, fmt.Errorf("index: %w", err)
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		os.Remove(path + suffix)
	}
	ix, retryErr := open(path)
	if retryErr != nil {
		return nil, fmt.Errorf("index: %w (after removing an unusable file: %v)", retryErr, err)
	}
	ix.replaced = err
	return ix, nil
}

// unusable reports whether err says that the file is not a database that
// SQLite can read: not a database at all, or a corrupt one.
func unusable(err error) bool {
	var se *sqlite.Error
	if !errors.As(err, &se) {
		return false
	}
	switch se.Code() & 0xff { // the primary result code
	case sqlite3.SQLITE_NOTADB, sqlite3.SQLITE_CORRUPT:
		return true
	}
	return false
}

// Replaced returns the error that made Open replace the file it found, or
// nil. The caller reports it: a replaced index has lost its statistics.
func (ix *Index) Replaced() error { return ix.replaced }

func open(path string) (*Index, error) {
	w, err := sql.Open("sqlite", dsn(path))
	if err != nil {
		return nil, err
	}
	w.SetMaxOpenConns(1)
	r, err := sql.Open("sqlite", dsn(path))
	if err != nil {
		w.Close()
		return nil, err
	}
	r.SetMaxOpenConns(readers)
	// Idle readers are kept: a connection that is closed and opened again
	// loses its pragmas, journal_size_limit among them.
	r.SetMaxIdleConns(readers)
	ix := &Index{w: w, r: r}
	if err := ix.init(); err != nil {
		ix.Close()
		return nil, err
	}
	return ix, nil
}

func (ix *Index) init() error {
	tx, err := ix.w.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS schema (name TEXT PRIMARY KEY, version INTEGER NOT NULL)`); err != nil {
		return err
	}
	objectsKept, err := ensureTable(tx, "objects", objectsVersion, createObjects)
	if err != nil {
		return err
	}
	// A table that was just created describes nothing yet.
	if !objectsKept {
		if err := setComplete(tx, 0); err != nil {
			return err
		}
	}
	if _, err := ensureTable(tx, "stats", statsVersion, createStats); err != nil {
		return err
	}
	var complete int
	err = tx.QueryRow(`SELECT version FROM schema WHERE name = ?`, completeName).Scan(&complete)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	// The rows of an unfinished rebuild are kept: upserts are idempotent, so
	// the next rebuild completes them. Only Ready is withheld.
	ix.ready.Store(objectsKept && complete == 1)
	return nil
}

// setComplete records whether the objects table describes the whole store.
func setComplete(e interface {
	Exec(query string, args ...any) (sql.Result, error)
}, version int) error {
	_, err := e.Exec(`INSERT INTO schema (name, version) VALUES (?, ?)
		ON CONFLICT (name) DO UPDATE SET version = excluded.version`, completeName, version)
	return err
}

// ReconciledAt returns when the last reconcile pass finished, or the zero
// time when none ever did here. It is read once per process and then kept in
// memory by the worker.
//
// The answer is in UTC, like every other time this package hands back, which
// is also what makes the zero time round-trip: a stored time.Time{}.Unix()
// reads back as a time whose IsZero is true, so the "never reconciled"
// sentinel survives a write of it.
func (ix *Index) ReconciledAt() (time.Time, error) {
	var at int64
	err := ix.r.QueryRow(`SELECT version FROM schema WHERE name = ?`, reconciledName).Scan(&at)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("index: %w", err)
	}
	return time.Unix(at, 0).UTC(), nil
}

// markIncomplete records that the objects table no longer describes the whole
// store, keeping every row: the rows are still right, there are only too few
// of them. It is what a rebuild that must be retried after an interruption
// leaves behind (Late.fill).
func (ix *Index) markIncomplete() error {
	if err := setComplete(ix.w, 0); err != nil {
		return fmt.Errorf("index: %w", err)
	}
	ix.ready.Store(false)
	return nil
}

// SetReconciledAt records when a reconcile pass finished.
func (ix *Index) SetReconciledAt(at time.Time) error {
	_, err := ix.w.Exec(`INSERT INTO schema (name, version) VALUES (?, ?)
		ON CONFLICT (name) DO UPDATE SET version = excluded.version`, reconciledName, at.Unix())
	if err != nil {
		return fmt.Errorf("index: %w", err)
	}
	return nil
}

// ensureTable keeps the table when it exists at the wanted version, and
// otherwise drops and recreates it. name is one of our own constants.
func ensureTable(tx *sql.Tx, name string, version int, ddl string) (kept bool, err error) {
	var have, exists int
	err = tx.QueryRow(`SELECT version FROM schema WHERE name = ?`, name).Scan(&have)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	err = tx.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, name).Scan(&exists)
	if err != nil {
		return false, err
	}
	if have == version && exists == 1 {
		return true, nil
	}
	if _, err := tx.Exec(`DROP TABLE IF EXISTS ` + name); err != nil {
		return false, err
	}
	if _, err := tx.Exec(ddl); err != nil {
		return false, err
	}
	_, err = tx.Exec(`INSERT INTO schema (name, version) VALUES (?, ?)
		ON CONFLICT (name) DO UPDATE SET version = excluded.version`, name, version)
	return false, err
}

// Ready reports whether the objects table describes the store: the table
// was kept at this version, and a rebuild has finished at least once. Both
// halves are read from the database, so an interrupted rebuild is still
// unfinished after a restart. Cleanup and the store figures wait for it;
// serving never does.
func (ix *Index) Ready() bool { return ix.ready.Load() }

// Close closes both handles.
func (ix *Index) Close() error {
	return errors.Join(ix.r.Close(), ix.w.Close())
}
```

Replace `internal/index/objects.go`:

```go
package index

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/jonhicks/kissmirror/internal/store"
)

// Row is one cached object as the index sees it. Times have second
// precision and are in UTC.
type Row struct {
	Repo, Upstream, Key string
	Kind, Name          string
	Size                int64
	SHA256              string
	FetchedAt           time.Time
	LastAccess          time.Time
	Hits                int64
}

// RowFromMeta projects a sidecar onto a Row.
func RowFromMeta(m *store.Meta, lastAccess time.Time) Row {
	return Row{
		Repo: m.Repo, Upstream: m.Upstream, Key: m.Key, Kind: string(m.Kind), Name: m.Name,
		Size: m.Size, SHA256: m.SHA256, FetchedAt: m.FetchedAt, LastAccess: lastAccess,
	}
}

// Access is what serving an object adds to its row.
type Access struct {
	Repo, Upstream, Key string
	At                  time.Time
	Hits                int64
}

const rowColumns = "repo, upstream, key, kind, name, size, sha256, fetched_at, last_access, hits"

// A refreshed object keeps its hits and the later of the two access times.
const upsertSQL = `
INSERT INTO objects (repo, upstream, key, kind, name, size, sha256, fetched_at, last_access, hits)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 0)
ON CONFLICT (repo, upstream, key) DO UPDATE SET
  kind = excluded.kind, name = excluded.name, size = excluded.size, sha256 = excluded.sha256,
  fetched_at = excluded.fetched_at, last_access = MAX(last_access, excluded.last_access)`

func scanRow(s interface{ Scan(...any) error }) (Row, error) {
	var r Row
	var fetched, accessed int64
	err := s.Scan(&r.Repo, &r.Upstream, &r.Key, &r.Kind, &r.Name, &r.Size, &r.SHA256, &fetched, &accessed, &r.Hits)
	r.FetchedAt, r.LastAccess = time.Unix(fetched, 0).UTC(), time.Unix(accessed, 0).UTC()
	return r, err
}

// queryRows runs a query that selects rowColumns.
func (ix *Index) queryRows(query string, args ...any) ([]Row, error) {
	rows, err := ix.r.Query(query, args...)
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
		out = append(out, r)
	}
	return out, rows.Err()
}

// Upsert records an object right after its commit.
func (ix *Index) Upsert(row Row) error { return ix.upsertAll([]Row{row}) }

// upsertAll writes the rows in one transaction.
func (ix *Index) upsertAll(rows []Row) error {
	tx, err := ix.w.Begin()
	if err != nil {
		return fmt.Errorf("index: %w", err)
	}
	defer tx.Rollback()
	stmt, err := tx.Prepare(upsertSQL)
	if err != nil {
		return fmt.Errorf("index: %w", err)
	}
	defer stmt.Close()
	for _, r := range rows {
		_, err := stmt.Exec(r.Repo, r.Upstream, r.Key, r.Kind, r.Name, r.Size, r.SHA256,
			r.FetchedAt.Unix(), r.LastAccess.Unix())
		if err != nil {
			return fmt.Errorf("index: upsert %s/%s/%s: %w", r.Repo, r.Upstream, r.Key, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("index: %w", err)
	}
	return nil
}

// Delete forgets an object. A missing row is not an error.
func (ix *Index) Delete(repo, upstream, key string) error {
	_, err := ix.w.Exec(`DELETE FROM objects WHERE repo = ? AND upstream = ? AND key = ?`, repo, upstream, key)
	if err != nil {
		return fmt.Errorf("index: delete %s/%s/%s: %w", repo, upstream, key, err)
	}
	return nil
}

// Get returns one row.
func (ix *Index) Get(repo, upstream, key string) (Row, bool, error) {
	r, err := scanRow(ix.r.QueryRow(`SELECT `+rowColumns+` FROM objects WHERE repo = ? AND upstream = ? AND key = ?`,
		repo, upstream, key))
	if errors.Is(err, sql.ErrNoRows) {
		return Row{}, false, nil
	}
	if err != nil {
		return Row{}, false, fmt.Errorf("index: %w", err)
	}
	return r, true, nil
}

// ApplyAccess adds a batch of access stamps in one transaction. Stamps of
// objects the index does not know are skipped.
func (ix *Index) ApplyAccess(batch []Access) error {
	if len(batch) == 0 {
		return nil
	}
	tx, err := ix.w.Begin()
	if err != nil {
		return fmt.Errorf("index: %w", err)
	}
	defer tx.Rollback()
	stmt, err := tx.Prepare(`UPDATE objects SET last_access = MAX(last_access, ?), hits = hits + ?
		WHERE repo = ? AND upstream = ? AND key = ?`)
	if err != nil {
		return fmt.Errorf("index: %w", err)
	}
	defer stmt.Close()
	for _, a := range batch {
		if _, err := stmt.Exec(a.At.Unix(), a.Hits, a.Repo, a.Upstream, a.Key); err != nil {
			return fmt.Errorf("index: access %s/%s/%s: %w", a.Repo, a.Upstream, a.Key, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("index: %w", err)
	}
	return nil
}

// Each calls fn for every row, ordered by repo, upstream and key. The
// callback must be quick and must not write in bulk: the cursor holds a
// read transaction open, so every write made under it stays in the WAL,
// which cannot be checkpointed until the cursor is closed. A long scan that
// writes must page by key instead — read a page, close the cursor, write,
// then read the next page from the last key. That is a requirement on the
// reconcile worker of Plan D.
func (ix *Index) Each(ctx context.Context, fn func(Row) error) error {
	rows, err := ix.r.QueryContext(ctx, `SELECT `+rowColumns+` FROM objects ORDER BY repo, upstream, key`)
	if err != nil {
		return fmt.Errorf("index: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		r, err := scanRow(rows)
		if err != nil {
			return fmt.Errorf("index: %w", err)
		}
		if err := fn(r); err != nil {
			return err
		}
	}
	return rows.Err()
}

// Reset empties the objects table and marks the index not ready, before an
// explicit rebuild. The statistics are kept.
//
// The flag is cleared before the rows go, and both happen in one
// transaction: the other order leaves, for the instant between the two
// statements and for ever if the process dies there, a table that is empty
// and a flag that says it describes the whole store — an index that calls
// itself complete and knows nothing. This way round the worst case is rows
// that are still there under a flag that says "rebuild me", which is what a
// rebuild fixes anyway (upserts are idempotent).
func (ix *Index) Reset() error {
	// In memory too, before anything is deleted: nothing may read this index
	// as complete once Reset has begun.
	ix.ready.Store(false)
	tx, err := ix.w.Begin()
	if err != nil {
		return fmt.Errorf("index: reset: %w", err)
	}
	defer tx.Rollback()
	if err := setComplete(tx, 0); err != nil {
		return fmt.Errorf("index: reset: %w", err)
	}
	if _, err := tx.Exec(`DELETE FROM objects`); err != nil {
		return fmt.Errorf("index: reset: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("index: reset: %w", err)
	}
	return nil
}
```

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

// TotalSize returns the bytes of every indexed object.
func (ix *Index) TotalSize() (int64, error) {
	var n int64
	if err := ix.r.QueryRow(`SELECT COALESCE(SUM(size), 0) FROM objects`).Scan(&n); err != nil {
		return 0, fmt.Errorf("index: %w", err)
	}
	return n, nil
}

// Aggregate is the store figures of one repo.
type Aggregate struct {
	Repo                     string
	Bytes, Objects, Packages int64
}

// Aggregates returns the figures of every repo that has objects, sorted by
// repo. Packages counts the distinct non-empty names.
func (ix *Index) Aggregates() ([]Aggregate, error) {
	rows, err := ix.r.Query(`SELECT repo, COALESCE(SUM(size), 0), COUNT(*), COUNT(DISTINCT NULLIF(name, ''))
		FROM objects GROUP BY repo ORDER BY repo`)
	if err != nil {
		return nil, fmt.Errorf("index: %w", err)
	}
	defer rows.Close()
	var out []Aggregate
	for rows.Next() {
		var a Aggregate
		if err := rows.Scan(&a.Repo, &a.Bytes, &a.Objects, &a.Packages); err != nil {
			return nil, fmt.Errorf("index: %w", err)
		}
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

Replace `internal/index/stats.go`:

```go
package index

import (
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// Counters is what one repo counted during a period (spec §6.8, §9.1).
type Counters struct {
	ClientRequests, Hits, Misses, Stale, NotFound, Passthrough, Denied, Errors int64
	UpstreamRequests, UpstreamErrors                                           int64
	BytesFromCache, BytesFromUpstream, BytesFetched                            int64
}

// statColumns are the columns of the stats table, in the order of fields.
var statColumns = []string{
	"client_requests", "hits", "misses", "stale", "notfound", "passthrough", "denied", "errors",
	"upstream_requests", "upstream_errors", "bytes_from_cache", "bytes_from_upstream", "bytes_fetched",
}

// fields returns pointers to the counters, in the order of statColumns.
func (c *Counters) fields() []*int64 {
	return []*int64{
		&c.ClientRequests, &c.Hits, &c.Misses, &c.Stale, &c.NotFound, &c.Passthrough, &c.Denied, &c.Errors,
		&c.UpstreamRequests, &c.UpstreamErrors, &c.BytesFromCache, &c.BytesFromUpstream, &c.BytesFetched,
	}
}

// Add adds o to c.
func (c *Counters) Add(o Counters) {
	theirs := o.fields()
	for i, mine := range c.fields() {
		*mine += *theirs[i]
	}
}

// Sub subtracts o from c. The statistics worker uses it to turn two
// snapshots of the process's tallies, which only ever grow, into the delta
// of one period.
func (c *Counters) Sub(o Counters) {
	theirs := o.fields()
	for i, mine := range c.fields() {
		*mine -= *theirs[i]
	}
}

// ClampZero raises every negative counter to zero. A difference of two
// snapshots is negative only when the two were not taken of the same thing —
// a flush that landed between two reads — and a negative figure on a
// dashboard is worse than one that is a second stale.
func (c *Counters) ClampZero() {
	for _, p := range c.fields() {
		if *p < 0 {
			*p = 0
		}
	}
}

// IsZero reports whether nothing was counted.
func (c Counters) IsZero() bool { return c == Counters{} }

// scanDest returns the Scan destinations for the stat columns.
func (c *Counters) scanDest() []any {
	dest := make([]any, 0, len(statColumns))
	for _, p := range c.fields() {
		dest = append(dest, p)
	}
	return dest
}

// allTime is the hour of the all-time row.
const allTime = 0

// HourOf returns the Unix hour of t.
func HourOf(t time.Time) int64 { return t.Unix() / 3600 }

var (
	addStatsSQL = func() string {
		sets := make([]string, len(statColumns))
		for i, c := range statColumns {
			sets[i] = c + " = " + c + " + excluded." + c
		}
		return "INSERT INTO stats (repo, hour, " + strings.Join(statColumns, ", ") + ") VALUES (?, ?" +
			strings.Repeat(", ?", len(statColumns)) + ") ON CONFLICT (repo, hour) DO UPDATE SET " + strings.Join(sets, ", ")
	}()
	sumStatsSQL = func() string {
		sums := make([]string, len(statColumns))
		for i, c := range statColumns {
			sums[i] = "COALESCE(SUM(" + c + "), 0)"
		}
		return "SELECT " + strings.Join(sums, ", ") + " FROM stats WHERE repo = ? AND hour >= ? AND hour > 0"
	}()
)

// AddStats adds each repo's delta to the row of the hour and to the
// all-time row, in one transaction.
func (ix *Index) AddStats(hour int64, deltas map[string]Counters) error {
	if hour <= allTime {
		return fmt.Errorf("index: stats: hour %d is reserved", hour)
	}
	repos := make([]string, 0, len(deltas))
	for repo := range deltas {
		repos = append(repos, repo)
	}
	sort.Strings(repos)
	tx, err := ix.w.Begin()
	if err != nil {
		return fmt.Errorf("index: %w", err)
	}
	defer tx.Rollback()
	stmt, err := tx.Prepare(addStatsSQL)
	if err != nil {
		return fmt.Errorf("index: %w", err)
	}
	defer stmt.Close()
	for _, repo := range repos {
		delta := deltas[repo]
		for _, h := range []int64{hour, allTime} {
			args := []any{repo, h}
			for _, p := range delta.fields() {
				args = append(args, *p)
			}
			if _, err := stmt.Exec(args...); err != nil {
				return fmt.Errorf("index: stats of %s: %w", repo, err)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("index: %w", err)
	}
	return nil
}

// HourlyStats returns the rows of a repo from fromHour to toHour, both
// included. The all-time row is never part of the result.
func (ix *Index) HourlyStats(repo string, fromHour, toHour int64) (map[int64]Counters, error) {
	rows, err := ix.r.Query("SELECT hour, "+strings.Join(statColumns, ", ")+
		" FROM stats WHERE repo = ? AND hour >= ? AND hour <= ? AND hour > 0", repo, fromHour, toHour)
	if err != nil {
		return nil, fmt.Errorf("index: %w", err)
	}
	defer rows.Close()
	out := map[int64]Counters{}
	for rows.Next() {
		var hour int64
		var c Counters
		if err := rows.Scan(append([]any{&hour}, c.scanDest()...)...); err != nil {
			return nil, fmt.Errorf("index: %w", err)
		}
		out[hour] = c
	}
	return out, rows.Err()
}

// WindowStats returns the sum of the hourly rows of a repo from fromHour on.
func (ix *Index) WindowStats(repo string, fromHour int64) (Counters, error) {
	var c Counters
	if err := ix.r.QueryRow(sumStatsSQL, repo, fromHour).Scan(c.scanDest()...); err != nil {
		return Counters{}, fmt.Errorf("index: %w", err)
	}
	return c, nil
}

// Totals returns the all-time row of a repo.
func (ix *Index) Totals(repo string) (Counters, error) {
	var c Counters
	err := ix.r.QueryRow("SELECT "+strings.Join(statColumns, ", ")+" FROM stats WHERE repo = ? AND hour = 0", repo).
		Scan(c.scanDest()...)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return Counters{}, fmt.Errorf("index: %w", err)
	}
	return c, nil
}

// PruneStats deletes the hourly rows before the given hour. The all-time
// row stays.
func (ix *Index) PruneStats(beforeHour int64) error {
	if _, err := ix.w.Exec(`DELETE FROM stats WHERE hour > 0 AND hour < ?`, beforeHour); err != nil {
		return fmt.Errorf("index: prune stats: %w", err)
	}
	return nil
}
```

Replace `internal/index/late.go`:

```go
package index

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/jonhicks/kissmirror/internal/metrics"
	"github.com/jonhicks/kissmirror/internal/store"
)

// RetryInterval is how long Late waits before trying to open the index again.
// It is a variable so that a test can shorten it; nothing else changes it.
var RetryInterval = 30 * time.Second

// ErrNoIndex says that there is no index open to write to. It is returned by
// the two writes whose caller keeps what it could not write — the access
// stamps and the hourly statistics — so that a minute of traffic before a
// late open is not silently lost. The writes that a rebuild finds again
// (Upsert, Delete) still return nil: the index is a cache of the sidecars.
var ErrNoIndex = errors.New("index: there is no index open")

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

	// filling is the single-flight guard of Fill. It is separate from mu,
	// which is only ever held for the length of a field read: a rebuild walks
	// the whole store, and holding mu for that would block every query.
	filling sync.Mutex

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

// The rest of the index, for the workers and the dashboard (the admin API's
// own queries are in late_query.go).
// Every query answers "nothing, and that is not an error" while there is no
// index: the callers that must not act on an empty answer ask Ready first,
// which is false in that state, so a single nil check here is enough and no
// caller ever holds a handle across a rebuild.
//
// The two writes below are the exception: they return ErrNoIndex, because
// what they carry — the access stamps and the counters of a period — exists
// nowhere else, and their callers put it back and write it after the late
// open instead of dropping it.

func (l *Late) ApplyAccess(batch []Access) error {
	if ix := l.get(); ix != nil {
		return ix.ApplyAccess(batch)
	}
	return ErrNoIndex
}

func (l *Late) AddStats(hour int64, deltas map[string]Counters) error {
	if ix := l.get(); ix != nil {
		return ix.AddStats(hour, deltas)
	}
	return ErrNoIndex
}

func (l *Late) PruneStats(beforeHour int64) error {
	if ix := l.get(); ix != nil {
		return ix.PruneStats(beforeHour)
	}
	return nil
}

func (l *Late) HourlyStats(repo string, fromHour, toHour int64) (map[int64]Counters, error) {
	if ix := l.get(); ix != nil {
		return ix.HourlyStats(repo, fromHour, toHour)
	}
	return nil, nil
}

func (l *Late) WindowStats(repo string, fromHour int64) (Counters, error) {
	if ix := l.get(); ix != nil {
		return ix.WindowStats(repo, fromHour)
	}
	return Counters{}, nil
}

func (l *Late) Totals(repo string) (Counters, error) {
	if ix := l.get(); ix != nil {
		return ix.Totals(repo)
	}
	return Counters{}, nil
}

func (l *Late) Aggregates() ([]Aggregate, error) {
	if ix := l.get(); ix != nil {
		return ix.Aggregates()
	}
	return nil, nil
}

func (l *Late) TopPackages(repo string, n int) ([]NameHits, error) {
	if ix := l.get(); ix != nil {
		return ix.TopPackages(repo, n)
	}
	return nil, nil
}

func (l *Late) Unused(repo string, before time.Time, limit int) ([]Row, error) {
	if ix := l.get(); ix != nil {
		return ix.Unused(repo, before, limit)
	}
	return nil, nil
}

func (l *Late) LRU(limit int) ([]Row, error) {
	if ix := l.get(); ix != nil {
		return ix.LRU(limit)
	}
	return nil, nil
}

func (l *Late) TotalSize() (int64, error) {
	if ix := l.get(); ix != nil {
		return ix.TotalSize()
	}
	return 0, nil
}

func (l *Late) Get(repo, upstream, key string) (Row, bool, error) {
	if ix := l.get(); ix != nil {
		return ix.Get(repo, upstream, key)
	}
	return Row{}, false, nil
}

func (l *Late) Page(after Row, limit int) ([]Row, error) {
	if ix := l.get(); ix != nil {
		return ix.Page(after, limit)
	}
	return nil, nil
}

func (l *Late) Each(ctx context.Context, fn func(Row) error) error {
	if ix := l.get(); ix != nil {
		return ix.Each(ctx, fn)
	}
	return nil
}

// ReconciledAt and SetReconciledAt carry the weekly reconcile's schedule
// across restarts. Without an index there is nothing recorded and nothing to
// record: the worker then falls back to "an hour after this start".
func (l *Late) ReconciledAt() (time.Time, error) {
	if ix := l.get(); ix != nil {
		return ix.ReconciledAt()
	}
	return time.Time{}, nil
}

func (l *Late) SetReconciledAt(at time.Time) error {
	if ix := l.get(); ix != nil {
		return ix.SetReconciledAt(at)
	}
	return nil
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
//
// It reports whether this call was the one that held the guard. One rebuild
// at a time, and the guard lives here rather than in the worker because this
// holder starts a rebuild of its own: Start fills in the background, and the
// rebuild worker's first tick a minute later finds an index that is still not
// ready. Without the try-lock those two walk the store at once, on exactly
// the stores whose rebuild takes longer than a minute.
//
// A second caller returns false at once rather than queueing a second walk;
// there is nothing to wait for, since the pass that is running will leave the
// index ready or not ready, and the worker tries again a minute later.
func (l *Late) Fill(ctx context.Context) bool {
	if !l.filling.TryLock() {
		return false
	}
	defer l.filling.Unlock()
	l.fill(ctx)
	return true
}

func (l *Late) fill(ctx context.Context) {
	l.mu.Lock()
	ix, dirty := l.ix, l.dirty
	l.dirty = false
	l.mu.Unlock()
	if ix == nil || (ix.Ready() && !dirty) {
		return
	}
	if dirty {
		// The index on disk calls itself complete and is not: every object
		// committed while there was no index has no row, and only this walk
		// will find them. The flag goes down before the walk starts, so that a
		// stop in the middle is retried at the next open instead of opening
		// clean and missing all of them until the weekly reconcile. The rows
		// stay: they are right, there are only too few of them.
		if err := ix.markIncomplete(); err != nil {
			l.log.Warn("the index could not be marked for a rebuild; an interrupted one will not be retried", "err", err)
		}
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

Create `internal/index/late_query.go`:

```go
package index

// The queries the admin API runs against the index a running instance holds.
// They live beside Names on Late for the same reason: a caller that only
// wants to read the index must not have to know whether one is open yet.
//
// An absent index answers empty rather than failing. The caller knows the
// difference — Ready() — and the admin API turns "not ready" into 503 or
// into a walk of the store, which is a decision about the request, not
// about the query (spec §11.2).

// List is Index.List of the index that is open, or nothing.
func (l *Late) List(repo, upstream, pattern string, limit int) ([]Row, error) {
	if ix := l.get(); ix != nil {
		return ix.List(repo, upstream, pattern, limit)
	}
	return nil, nil
}

// Search is Index.Search of the index that is open, or nothing.
func (l *Late) Search(text string, limit int) ([]Row, error) {
	if ix := l.get(); ix != nil {
		return ix.Search(text, limit)
	}
	return nil, nil
}
```

Replace `internal/store/store.go`:

```go
package store

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"
)

var (
	// ErrNotFound means the object is not cached: absent, incomplete, not
	// described by its sidecar, or not carrying its sidecar's stamp.
	ErrNotFound = errors.New("store: not found")
	// ErrNotDescribed is the half of ErrNotFound where the object is on disk
	// but does not carry its sidecar's size and modification time (the stamp
	// of spec §4.5): a backup that rounded timestamps, a copy made without
	// -a, or a crash between the sidecar rename and the object rename.
	//
	// It wraps ErrNotFound, so nothing that asks "is this cached?" changes:
	// the object is not served and is fetched again. What it buys is the one
	// caller that must not treat it as "the object is gone" — reconcile,
	// which would otherwise delete a whole restorable store. `kissmirror
	// index restamp` is what repairs it.
	ErrNotDescribed = fmt.Errorf("%w: the object does not carry its sidecar's stamp", ErrNotFound)
	// ErrConflict means the object cannot be stored because its path is
	// both a file and a directory (spec §4.3). The caller serves it
	// without caching.
	ErrConflict = errors.New("store: the path is both a file and a directory")
	// ErrLocked means another process owns the data directory.
	ErrLocked = errors.New("store: the data directory is in use by another process")
	// ErrOrphanChanged means the file an Orphan named was written again
	// between the report and the removal, so it is no longer the orphan that
	// was reported and must be left alone.
	ErrOrphanChanged = errors.New("store: the orphan changed since it was reported")
)

// OrphanGrace is how old an orphan must be before reconcile removes it
// (spec §9.3): a younger one can be a commit in progress.
const OrphanGrace = time.Hour

// Object is the bytes of a cached object. For the filesystem backend its
// dynamic type is *os.File, which lets http.ServeContent use sendfile; do
// not wrap it.
type Object interface {
	io.ReadSeekCloser
}

// Orphan is a file of the store that does not belong to a complete,
// described object. Path is opaque to callers: it is the backend's own name
// for the file, and only RemoveOrphan of the same store understands it.
//
// ModTime is what the file carried when it was reported. Reconcile paces
// itself, so minutes can pass between the report and the removal, and in
// those minutes a commit can write a live sidecar at exactly that path;
// RemoveOrphan refuses then, rather than delete somebody's object.
type Orphan struct {
	Path    string
	Reason  string
	ModTime time.Time
}

// Usage is what the storage of the data directory has left. Inodes matter
// as much as bytes: a cache of many small files can run out of them while
// the free space still looks healthy. A filesystem that has no fixed inode
// count reports zero for both inode fields.
type Usage struct {
	FreeBytes, TotalBytes   uint64
	FreeInodes, TotalInodes uint64
}

// Notices is what a walk of the store saw and deliberately did nothing
// about. It is the walk's report to an operator, not a list of work.
type Notices struct {
	// Undescribed counts the pairs whose sidecar and object are both there
	// but whose object does not carry the sidecar's stamp (ErrNotDescribed).
	// Neither file is an orphan — the pair is left alone, exactly like a
	// sidecar written by a newer version — and `kissmirror index restamp`
	// repairs the whole store in one pass.
	Undescribed int
}

// Reasons of an Orphan.
const (
	ReasonUnreadable = "unreadable sidecar"
	ReasonNoObject   = "sidecar without a described object"
	ReasonNoSidecar  = "object without a sidecar"
)

// Store is where cached objects live. Downloads in progress always live on
// local disk, whatever the backend: TempFile returns a local file, and
// Commit takes ownership of it.
//
// The store orders its renames into the trees against the pruning of empty
// directories, and nothing else: two operations on the same ID are the
// caller's business, and the caller serializes them.
type Store interface {
	// Open returns the object and its sidecar, or ErrNotFound.
	Open(ctx context.Context, id ID) (Object, *Meta, error)
	// Stat returns the sidecar of a cached object, or ErrNotFound.
	Stat(ctx context.Context, id ID) (*Meta, error)
	// TempFile creates a local file for a download in progress. The caller
	// then calls Commit or Discard.
	TempFile() (*os.File, error)
	// Commit stores the finished temporary file under id and describes it
	// with m. It closes tmp, and removes it on failure. It fills the
	// identifier fields of m and may adjust m.FetchedAt to what the backend
	// kept. It returns ErrConflict for a path that cannot be stored.
	Commit(ctx context.Context, id ID, tmp *os.File, m *Meta) error
	// PutMeta rewrites the sidecar of a cached object, to bump CheckedAt.
	// The caller must not change FetchedAt.
	PutMeta(ctx context.Context, id ID, m *Meta) error
	// Delete removes an object and its sidecar. A missing object is not an
	// error.
	Delete(ctx context.Context, id ID) error
	// Walk calls fn for every complete, described object.
	Walk(ctx context.Context, fn func(*Meta) error) error
	// Orphans calls fn for every orphan older than olderThan, and returns
	// what it saw and left alone.
	Orphans(ctx context.Context, olderThan time.Duration, fn func(Orphan) error) (Notices, error)
	// RemoveOrphan removes what Orphans reported, by the Path of that same
	// store. It returns ErrOrphanChanged when the file was written again
	// since the report.
	RemoveOrphan(ctx context.Context, o Orphan) error
	// DiskUsage returns what the underlying storage has left.
	DiskUsage(ctx context.Context) (Usage, error)
	Close() error
}

// Discard closes and removes a temporary file that will not be committed.
func Discard(tmp *os.File) {
	tmp.Close()
	os.Remove(tmp.Name())
}
```

Replace `internal/store/fs.go`:

```go
package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

const (
	// FormatVersion is the version of the data directory layout.
	FormatVersion = 1
	formatFile    = "kissmirror.json"
	lockName      = ".lock"
)

// FSOptions tunes OpenFS.
type FSOptions struct {
	// AllowCaseInsensitive accepts a case-insensitive filesystem. It is
	// for development on macOS only.
	AllowCaseInsensitive bool
}

// FS is the filesystem backend (spec §4): objects/<repo>/<upstream>/<key>,
// meta/<repo>/<upstream>/<key>.json and tmp/ under one data directory.
type FS struct {
	root, objects, meta, tmp string
	lock                     *os.File
	// mu orders the renames into the trees (read side) against the pruning
	// of empty directories (write side), so that a directory cannot vanish
	// between its creation and the rename that fills it. One process owns
	// the data directory, so a lock inside the process is enough.
	mu sync.RWMutex
}

// OpenFS prepares the data directory and takes its lock. Nothing but the
// root itself is created before the format check has said that this
// directory is ours: `--data /` must not turn the root of the filesystem
// into a cache.
func OpenFS(dir string, opts FSOptions) (*FS, error) {
	root, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}
	s := &FS{
		root:    root,
		objects: filepath.Join(root, "objects"),
		meta:    filepath.Join(root, "meta"),
		tmp:     filepath.Join(root, "tmp"),
	}
	// 0750 applies to a directory this call creates; an existing one keeps
	// the mode its owner chose, so MkdirAll and never a chmod.
	if err := os.MkdirAll(root, 0o750); err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}
	// The lock comes before anything that writes, so that a second process
	// never empties the tmp/ of the first.
	if s.lock, err = lockFile(filepath.Join(root, lockName)); err != nil {
		return nil, err
	}
	if err := s.prepare(opts); err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

func (s *FS) prepare(opts FSOptions) error {
	if err := s.checkFormat(); err != nil {
		return err
	}
	// The three trees keep the 0755 of every directory inside the store;
	// the root above them is what keeps other users out.
	for _, d := range []string{s.objects, s.meta, s.tmp} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return fmt.Errorf("store: %w", err)
		}
	}
	if err := s.cleanTmp(); err != nil {
		return err
	}
	insensitive, err := caseInsensitive(s.tmp)
	if err != nil {
		return fmt.Errorf("store: %w", err)
	}
	if insensitive && !opts.AllowCaseInsensitive {
		return errors.New("store: the data directory is on a case-insensitive filesystem; use a case-sensitive one (--allow-case-insensitive-fs is for development only)")
	}
	return nil
}

// cleanTmp removes the temporary files of an interrupted run: regular files
// named as TempFile and writeSidecar name theirs, and nothing else. A
// symlinked tmp/ is refused rather than followed, and RemoveAll is never
// used: whatever else lives here belongs to somebody.
func (s *FS) cleanTmp() error {
	fi, err := os.Lstat(s.tmp)
	if err != nil {
		return fmt.Errorf("store: %w", err)
	}
	if !fi.IsDir() {
		return fmt.Errorf("store: %s is not a directory", s.tmp)
	}
	entries, err := os.ReadDir(s.tmp)
	if err != nil {
		return fmt.Errorf("store: %w", err)
	}
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, "dl-") && !strings.HasPrefix(name, "meta-") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			if absent(err) {
				continue
			}
			return fmt.Errorf("store: %w", err)
		}
		if !info.Mode().IsRegular() {
			continue
		}
		if err := os.Remove(filepath.Join(s.tmp, name)); err != nil && !absent(err) {
			return fmt.Errorf("store: %w", err)
		}
	}
	return nil
}

// checkFormat checks the format file of an existing data directory, and
// writes one for a new directory. A directory without a format file is
// adopted only when it holds nothing but the lock and the lost+found of a
// freshly formatted volume: anything else is somebody's data.
func (s *FS) checkFormat() error {
	path := filepath.Join(s.root, formatFile)
	b, err := os.ReadFile(path)
	switch {
	case err != nil && !errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("store: %w", err)
	// An empty file is a write that never finished; it is not a format.
	case err != nil || len(bytes.TrimSpace(b)) == 0:
		if err := s.checkEmpty(); err != nil {
			return err
		}
		return s.writeFormat(path)
	}
	var doc struct {
		Format int `json:"format"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		return fmt.Errorf("store: %s: %w", path, err)
	}
	if doc.Format != FormatVersion {
		return fmt.Errorf("store: %s: data directory format %d is not supported by this version (want %d)", path, doc.Format, FormatVersion)
	}
	return nil
}

// checkEmpty reports whether the root can be adopted as a new data
// directory: the lock this process just took, the lost+found of a fresh
// volume and the empty format file are all it may hold.
func (s *FS) checkEmpty() error {
	entries, err := os.ReadDir(s.root)
	if err != nil {
		return fmt.Errorf("store: %w", err)
	}
	for _, e := range entries {
		switch e.Name() {
		case lockName, "lost+found", formatFile:
		default:
			return fmt.Errorf("store: %s is not empty and not a KissMirror data directory (it holds %q)", s.root, e.Name())
		}
	}
	return nil
}

// writeFormat writes the format file through a temporary file in the root
// and a rename, so that a reader never sees half of it.
func (s *FS) writeFormat(path string) error {
	tmp, err := os.CreateTemp(s.root, "format-*")
	if err != nil {
		return fmt.Errorf("store: %w", err)
	}
	_, err = fmt.Fprintf(tmp, "{\"format\": %d}\n", FormatVersion)
	if err == nil {
		err = tmp.Chmod(0o644)
	}
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		os.Remove(tmp.Name())
		return fmt.Errorf("store: %w", err)
	}
	return nil
}

// caseInsensitive reports whether dir is on a case-insensitive filesystem.
func caseInsensitive(dir string) (bool, error) {
	probe := filepath.Join(dir, ".CaseProbe")
	if err := os.WriteFile(probe, nil, 0o600); err != nil {
		return false, err
	}
	defer os.Remove(probe)
	_, err := os.Lstat(filepath.Join(dir, ".caseprobe"))
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	}
	return false, err
}

// Root returns the absolute data directory.
func (s *FS) Root() string { return s.root }

// MetaRoot and ObjectRoot are the two trees of spec §4.1, and ObjectPath is
// where the object of an id lives. The offline `index verify` and `index
// restamp` commands need them: the fault they repair — an object whose
// modification time is no longer its sidecar's fetched_at, after a restore
// by a backup tool that rounds timestamps — is invisible to Walk, which
// skips such a pair, and Orphans only counts it in its Notices, because
// neither file is garbage. Nothing else walks the trees by hand.
func (s *FS) MetaRoot() string   { return s.meta }
func (s *FS) ObjectRoot() string { return s.objects }

func (s *FS) ObjectPath(id ID) string { return s.objectPath(id) }

// Close releases the lock.
func (s *FS) Close() error {
	if s.lock == nil {
		return nil
	}
	err := s.lock.Close()
	s.lock = nil
	return err
}

func (s *FS) objectPath(id ID) string {
	return filepath.Join(s.objects, id.Repo, id.Upstream, filepath.FromSlash(id.Key))
}

func (s *FS) metaPath(id ID) string {
	return filepath.Join(s.meta, id.Repo, id.Upstream, filepath.FromSlash(id.Key)) + ".json"
}
```

Replace `internal/store/fs_ops.go`:

```go
package store

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// absent reports whether err means "there is nothing at this path": the
// path does not exist, a parent is a file, or the path is a directory.
func absent(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) || errors.Is(err, syscall.EISDIR)
}

// described reports whether the file is the one the sidecar describes: a
// regular file of the right size that carries the sidecar's stamp.
func described(fi os.FileInfo, m *Meta) bool {
	return fi.Mode().IsRegular() && fi.Size() == m.Size && fi.ModTime().Equal(m.FetchedAt)
}

// failed wraps an error of an operation on id. A conflict keeps the bare
// sentinel in front, so that the package prefix appears once.
func failed(op string, id ID, err error) error {
	if errors.Is(err, ErrConflict) {
		return fmt.Errorf("%w: %s", ErrConflict, id)
	}
	return fmt.Errorf("store: %s %s: %w", op, id, err)
}

// TempFile creates a file in tmp/ for a download in progress. It has mode
// 0600 and keeps it once committed, like the sidecars: a cache can hold
// private packages, so only the service's user reads the data directory.
// The data root is created 0750 for the same reason, and OpenFS cleans tmp/
// by this "dl-" prefix, so a temporary file must keep the name it is given.
func (s *FS) TempFile() (*os.File, error) {
	f, err := os.CreateTemp(s.tmp, "dl-*")
	if err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}
	return f, nil
}

// Commit implements the protocol of spec §4.5: fsync the bytes, write the
// sidecar, rename the object into place. The rename is the commit point.
func (s *FS) Commit(ctx context.Context, id ID, tmp *os.File, m *Meta) (err error) {
	name := tmp.Name()
	defer func() {
		tmp.Close()
		if err != nil {
			os.Remove(name)
		}
	}()
	if err = id.Validate(); err != nil {
		return err
	}
	if m.FetchedAt.IsZero() {
		return fmt.Errorf("store: commit %s: fetched_at is not set", id)
	}
	// The stamp: the object carries fetched_at as its modification time.
	// It is set before the fsync, which then makes it durable, and it is
	// read back, so that the sidecar records exactly what this filesystem
	// kept, whatever its timestamp precision.
	if err = os.Chtimes(name, m.FetchedAt, m.FetchedAt); err != nil {
		return failed("commit", id, err)
	}
	if err = tmp.Sync(); err != nil {
		return failed("commit", id, err)
	}
	fi, err := tmp.Stat()
	if err != nil {
		return failed("commit", id, err)
	}
	if fi.Size() != m.Size {
		return fmt.Errorf("store: commit %s: the file has %d bytes, the sidecar says %d", id, fi.Size(), m.Size)
	}
	m.V, m.Repo, m.Upstream, m.Key = MetaVersion, id.Repo, id.Upstream, id.Key
	m.FetchedAt = fi.ModTime().UTC()
	// The sidecar is validated before anything is created on disk.
	sidecar, err := m.Encode()
	if err != nil {
		return err
	}

	object, meta := s.objectPath(id), s.metaPath(id)
	// A failed commit leaves no directory behind. An empty directory is not
	// harmless: it turns a path into a directory, and a valid key of that
	// name would then be refused as a conflict (spec §4.3).
	defer func() {
		if err != nil {
			s.prune(filepath.Dir(object), s.objects)
			s.prune(filepath.Dir(meta), s.meta)
		}
	}()
	// A conflict in the objects tree is refused before the sidecar is written.
	if err = s.room(object); err != nil {
		return failed("commit", id, err)
	}
	if err = s.writeSidecar(id, sidecar); err != nil {
		return err
	}
	if err = s.renameInto(name, object); err != nil {
		os.Remove(meta)
		return failed("commit", id, err)
	}
	return nil
}

// makeRoom creates the parent directory of path and checks that path itself
// is not a directory. A path that is both a file and a directory gives
// ErrConflict. The caller holds the read side of s.mu: creating directories
// while prune removes their parents fails in ways that depend on the system.
func makeRoom(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		if errors.Is(err, syscall.ENOTDIR) || errors.Is(err, fs.ErrExist) {
			return ErrConflict
		}
		return err
	}
	if fi, err := os.Lstat(path); err == nil && fi.IsDir() {
		return ErrConflict
	}
	return nil
}

// room is makeRoom under the read side of s.mu.
func (s *FS) room(path string) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return makeRoom(path)
}

// renameInto moves a finished temporary file to its place in a tree. It
// holds the read side of s.mu from the creation of the directory to the
// rename, so that prune, the write side, cannot remove the directory in
// between. Once the rename is done the directory is not empty, and prune
// leaves it alone.
func (s *FS) renameInto(from, to string) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if err := makeRoom(to); err != nil {
		return err
	}
	return os.Rename(from, to)
}

// writeSidecar writes an encoded sidecar: temporary file, fsync, rename.
func (s *FS) writeSidecar(id ID, sidecar []byte) error {
	tmp, err := os.CreateTemp(s.tmp, "meta-*")
	if err != nil {
		return failed("sidecar of", id, err)
	}
	_, err = tmp.Write(sidecar)
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = s.renameInto(tmp.Name(), s.metaPath(id))
	}
	if err != nil {
		os.Remove(tmp.Name())
		return failed("sidecar of", id, err)
	}
	return nil
}

// readMeta returns the sidecar of id, or ErrNotFound when it is missing,
// unreadable or names another object.
func (s *FS) readMeta(id ID) (*Meta, error) {
	b, err := os.ReadFile(s.metaPath(id))
	if err != nil {
		if absent(err) {
			return nil, ErrNotFound
		}
		return nil, failed("sidecar of", id, err)
	}
	m, err := DecodeMeta(b)
	if err != nil || m.ID() != id {
		return nil, ErrNotFound
	}
	return m, nil
}

// Open returns the object and its sidecar. The checks are made on the open
// file, so that they hold for the bytes that are served.
func (s *FS) Open(ctx context.Context, id ID) (Object, *Meta, error) {
	if err := id.Validate(); err != nil {
		return nil, nil, err
	}
	m, err := s.readMeta(id)
	if err != nil {
		return nil, nil, err
	}
	f, err := os.Open(s.objectPath(id))
	if err != nil {
		if absent(err) {
			return nil, nil, ErrNotFound
		}
		return nil, nil, failed("open", id, err)
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, nil, failed("open", id, err)
	}
	if !described(fi, m) {
		f.Close()
		return nil, nil, ErrNotDescribed
	}
	return f, m, nil
}

// Stat returns the sidecar of a cached object.
func (s *FS) Stat(ctx context.Context, id ID) (*Meta, error) {
	if err := id.Validate(); err != nil {
		return nil, err
	}
	m, err := s.readMeta(id)
	if err != nil {
		return nil, err
	}
	if err := s.checkObject(id, m); err != nil {
		return nil, err
	}
	return m, nil
}

// checkObject returns nil when the object of id is described by m. It tells
// the two halves of "not cached" apart: ErrNotFound when the file is not
// there at all, ErrNotDescribed when it is there but does not carry the
// sidecar's size and modification time. ErrNotDescribed wraps ErrNotFound, so
// every caller that only asks "is this cached?" is unaffected; the one that
// must not delete such a pair is reconcile.
func (s *FS) checkObject(id ID, m *Meta) error {
	fi, err := os.Stat(s.objectPath(id))
	if err != nil {
		if absent(err) {
			return ErrNotFound
		}
		return failed("stat", id, err)
	}
	if !described(fi, m) {
		return ErrNotDescribed
	}
	return nil
}

// PutMeta rewrites the sidecar of a cached object.
func (s *FS) PutMeta(ctx context.Context, id ID, m *Meta) error {
	if err := id.Validate(); err != nil {
		return err
	}
	m.V, m.Repo, m.Upstream, m.Key = MetaVersion, id.Repo, id.Upstream, id.Key
	sidecar, err := m.Encode()
	if err != nil {
		return err
	}
	if err := s.checkObject(id, m); err != nil {
		return err
	}
	return s.writeSidecar(id, sidecar)
}

// Delete removes the object, then its sidecar, then the directories that
// became empty.
func (s *FS) Delete(ctx context.Context, id ID) error {
	if err := id.Validate(); err != nil {
		return err
	}
	for _, p := range []struct{ path, root string }{
		{s.objectPath(id), s.objects},
		{s.metaPath(id), s.meta},
	} {
		if fi, err := os.Lstat(p.path); err != nil || fi.IsDir() {
			if err != nil && !absent(err) {
				return failed("delete", id, err)
			}
			continue
		}
		if err := os.Remove(p.path); err != nil && !absent(err) {
			return failed("delete", id, err)
		}
		s.prune(filepath.Dir(p.path), p.root)
	}
	return nil
}

// prune removes dir and its parents while they are empty, up to root. It
// holds the write side of s.mu: see renameInto.
func (s *FS) prune(dir, root string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for dir != root && strings.HasPrefix(dir, root+string(filepath.Separator)) {
		// Rmdir, not os.Remove: dir can be a regular file when a commit was
		// refused as a conflict, and that file is somebody's object.
		if syscall.Rmdir(dir) != nil {
			return
		}
		dir = filepath.Dir(dir)
	}
}
```

Replace `internal/store/fs_walk.go`:

```go
package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

var _ Store = (*FS)(nil)

// sidecarAt examines the sidecar at path. Exactly one of four things comes
// back: the sidecar of a healthy pair (m); a reason, when the file is
// positively an orphan; nothing at all, when the entry must be left alone
// (it vanished, or a newer version wrote it); or an error, when it could
// not be examined. "I could not read this" never becomes a reason: what is
// reported as an orphan gets deleted.
//
// ErrNotDescribed is the one error with a meaning of its own: the object is
// there and does not carry the stamp. That is not an orphan — deleting the
// pair is what would destroy a store restored by a backup tool that rounds
// timestamps — so the caller counts it and leaves both files alone.
func (s *FS) sidecarAt(path string) (m *Meta, reason string, err error) {
	b, err := os.ReadFile(path)
	if err != nil {
		if absent(err) {
			return nil, "", nil
		}
		return nil, "", err
	}
	m, err = DecodeMeta(b)
	if err != nil {
		if newerSidecar(b) {
			return nil, "", nil
		}
		return nil, ReasonUnreadable, nil
	}
	if s.metaPath(m.ID()) != path {
		return nil, ReasonUnreadable, nil
	}
	switch err := s.checkObject(m.ID(), m); {
	case err == nil:
		return m, "", nil
	case errors.Is(err, ErrNotDescribed):
		return nil, "", ErrNotDescribed
	case errors.Is(err, ErrNotFound):
		return nil, ReasonNoObject, nil
	default:
		return nil, "", err
	}
}

// newerSidecar reports whether b is a sidecar written by a later version of
// the format. Such a file is not garbage: this version leaves it alone.
func newerSidecar(b []byte) bool {
	var probe struct {
		V int `json:"v"`
	}
	return json.Unmarshal(b, &probe) == nil && probe.V > MetaVersion
}

// Walk calls fn for every complete, described object. It is a best-effort
// enumeration for the index: entries that vanish during the walk, and
// entries that cannot be examined, are skipped. Orphans is where the latter
// are reported.
func (s *FS) Walk(ctx context.Context, fn func(*Meta) error) error {
	return filepath.WalkDir(s.meta, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if absent(err) {
				return nil
			}
			return fmt.Errorf("store: walk: %w", err)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".json") {
			return nil
		}
		if m, _, _ := s.sidecarAt(path); m != nil {
			return fn(m)
		}
		return nil
	})
}

// Orphans calls fn for every file of meta/ and objects/ that is positively
// not part of a complete, described object and is older than olderThan.
// Files that could not be examined are never reported; the walk goes on, and
// Orphans returns an error that counts them once it is over.
//
// A pair whose object is there but does not carry the stamp is neither: it
// is counted in the Notices and both files are left alone. A whole store in
// that state is the one a backup restored, and `index restamp` repairs it —
// removing it as "sidecars without objects" would be a data loss.
//
// The age is the file's modification time. For a sidecar that is when it
// was written, so the grace period protects a commit in progress. For an
// object it is the fetched_at stamp, which says nothing about when the file
// arrived; that is sound here, because the sidecar is always written first:
// an object without a sidecar is never a commit in progress.
func (s *FS) Orphans(ctx context.Context, olderThan time.Duration, fn func(Orphan) error) (Notices, error) {
	cutoff := time.Now().Add(-olderThan)
	var notices Notices
	var unexamined int
	var first error
	visit := func(root string, check func(path string) (string, error)) error {
		return filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				if absent(err) {
					return nil
				}
				return fmt.Errorf("store: orphans: %w", err)
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			if d.IsDir() {
				return nil
			}
			info, err := d.Info()
			if err != nil || info.ModTime().After(cutoff) {
				return nil
			}
			reason, err := check(path)
			if err != nil {
				if unexamined++; first == nil {
					first = err
				}
				return nil
			}
			if reason != "" {
				return fn(Orphan{Path: path, Reason: reason, ModTime: info.ModTime()})
			}
			return nil
		})
	}
	if err := visit(s.meta, func(path string) (string, error) {
		_, reason, err := s.sidecarAt(path)
		if errors.Is(err, ErrNotDescribed) {
			notices.Undescribed++
			return "", nil
		}
		return reason, err
	}); err != nil {
		return notices, err
	}
	if err := visit(s.objects, func(path string) (string, error) {
		rel, err := filepath.Rel(s.objects, path)
		if err != nil {
			return "", err
		}
		parts := strings.SplitN(filepath.ToSlash(rel), "/", 3)
		if len(parts) < 3 {
			return ReasonNoSidecar, nil
		}
		id := ID{Repo: parts[0], Upstream: parts[1], Key: parts[2]}
		// A sidecar that does not describe this object is reported from the
		// meta tree; once it is gone, the object is reported here.
		if _, err := os.Lstat(s.metaPath(id)); err != nil {
			if absent(err) {
				return ReasonNoSidecar, nil
			}
			return "", err
		}
		return "", nil
	}); err != nil {
		return notices, err
	}
	if unexamined > 0 {
		return notices, fmt.Errorf("store: orphans: %d entries could not be examined and were left alone, the first: %w", unexamined, first)
	}
	return notices, nil
}

// RemoveOrphan removes a file that Orphans reported, and the directories
// that became empty. It refuses any path outside objects/ and meta/, and
// anything that is not a file.
//
// A file whose modification time is no longer the one Orphans reported is
// refused with ErrOrphanChanged: it is a new file at an old path, which a
// commit wrote while the caller was working through its list. An Orphan with
// no ModTime — one the caller built itself rather than received — skips that
// check, because there is nothing to compare against.
func (s *FS) RemoveOrphan(ctx context.Context, o Orphan) error {
	for _, root := range []string{s.objects, s.meta} {
		if !strings.HasPrefix(o.Path, root+string(filepath.Separator)) || filepath.Clean(o.Path) != o.Path {
			continue
		}
		fi, err := os.Lstat(o.Path)
		if err != nil {
			if absent(err) {
				return nil
			}
			return fmt.Errorf("store: remove orphan: %w", err)
		}
		if fi.IsDir() {
			return fmt.Errorf("store: remove orphan: %s is a directory", o.Path)
		}
		if !o.ModTime.IsZero() && !fi.ModTime().Equal(o.ModTime) {
			return fmt.Errorf("%w: %s", ErrOrphanChanged, o.Path)
		}
		if err := os.Remove(o.Path); err != nil && !absent(err) {
			return fmt.Errorf("store: remove orphan: %w", err)
		}
		s.prune(filepath.Dir(o.Path), root)
		return nil
	}
	return fmt.Errorf("store: remove orphan: %s is outside the store", o.Path)
}
```

Replace `internal/cache/access.go`:

```go
package cache

import (
	"sync"
	"time"

	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/store"
)

const stampShards = 64

// The constants of FNV-1a, which shardOf computes inline.
const (
	fnvOffset32 = 2166136261
	fnvPrime32  = 16777619
)

// Stamps batches the access stamps of served objects in memory, until the
// statistics worker drains them into the index (spec §9.2). The map is
// sharded, so that no single mutex limits the hit rate.
type Stamps struct {
	shards [stampShards]struct {
		mu sync.Mutex
		m  map[store.ID]*stamp
	}
}

type stamp struct {
	at   time.Time
	hits int64
}

// newStamps returns an empty batch.
func newStamps() *Stamps {
	s := &Stamps{}
	for i := range s.shards {
		s.shards[i].m = map[store.ID]*stamp{}
	}
	return s
}

// shardOf hashes an id onto a shard with FNV-1a, computed inline: hash/fnv
// allocates a hash on every call, and Record is on the path of every served
// object.
func (s *Stamps) shardOf(id store.ID) uint32 {
	h := uint32(fnvOffset32)
	for _, part := range [3]string{id.Repo, id.Upstream, id.Key} {
		for i := 0; i < len(part); i++ {
			h = (h ^ uint32(part[i])) * fnvPrime32
		}
	}
	return h % stampShards
}

// merge adds hits to an object's entry and keeps the later of the two times.
// It is the one copy of that rule: Record and Restore differ only in how many
// hits they carry, and a change to the merge — a per-object cap, keeping the
// earliest time — must be made once.
func (s *Stamps) merge(id store.ID, at time.Time, hits int64) {
	shard := &s.shards[s.shardOf(id)]
	shard.mu.Lock()
	st := shard.m[id]
	if st == nil {
		st = &stamp{}
		shard.m[id] = st
	}
	st.hits += hits
	if at.After(st.at) {
		st.at = at
	}
	shard.mu.Unlock()
}

// Record notes that an object was served at the given time.
func (s *Stamps) Record(id store.ID, at time.Time) {
	s.merge(id, at, 1)
}

// Restore puts a drained batch back, merging it with what was recorded since
// the drain. It is what the statistics worker calls when the index write
// failed: the stamps are what cleanup evicts by, and a cache that forgets
// them evicts what is in daily use. Putting them back here rather than
// keeping them in the worker bounds the memory: the batch is a map of one
// entry per object, however many flushes failed in a row.
func (s *Stamps) Restore(batch []index.Access) {
	for _, a := range batch {
		s.merge(store.ID{Repo: a.Repo, Upstream: a.Upstream, Key: a.Key}, a.At, a.Hits)
	}
}

// Drain returns the batch, one entry per object, and empties it.
func (s *Stamps) Drain() []index.Access {
	var out []index.Access
	for i := range s.shards {
		shard := &s.shards[i]
		shard.mu.Lock()
		for id, st := range shard.m {
			out = append(out, index.Access{Repo: id.Repo, Upstream: id.Upstream, Key: id.Key, At: st.at, Hits: st.hits})
		}
		shard.m = map[store.ID]*stamp{}
		shard.mu.Unlock()
	}
	return out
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
	sha256 string      // the expected hash, "" when the index page gives none
	held   *store.Meta // the copy held, for a conditional request; nil for none
	meta   store.Meta  // Kind, Name and the default ContentType of the object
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

- [ ] **Step 4: Run the tests**

Run: `gofmt -l . ; go vet ./... && CGO_ENABLED=1 go test -race -count=5 ./internal/index/ ./internal/store/ ./internal/cache/`
Expected: `gofmt` prints nothing, `vet` is silent, PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/cache internal/cache/access.go internal/cache/engine.go internal/index internal/index/index.go internal/index/late.go internal/index/late_test.go internal/index/objects.go internal/index/objects_test.go internal/index/queries.go internal/index/queries_test.go internal/index/stats.go internal/store/fs.go internal/store/fs_ops.go internal/store/fs_walk.go internal/store/fs_walk_test.go internal/store/store.go
git commit -m "feat(store,index,cache): what housekeeping needs: undescribed objects, orphan guards, keyed scans, a late index that answers, stamps that are never lost"
```

---

### Task 2: Workers: one pass function per job, a ticker loop over an injectable clock

Spec §9.2, §9.3 and §10 as a package. Every job is a plain function that runs one pass — `FlushStamps`, `FlushStats`, `PruneStats`, `RefreshAggregates`, `CheckDisk`, `RunCleanup`, `RunReconcile`, `RunRebuild` — plus a loop that calls it on its schedule from a `Clock` a test can drive; the calendar jobs (nightly cleanup at `cleanup.at`, weekly reconcile) tick often and decide whether they are due, so a clock that jumps still runs them once. Cleanup applies the three rules of §10 in order through `engine.Delete` (the object's lock), flushes the stamps first so a just-served object is not evicted, counts what it deleted per rule, waits for a ready index (`ErrIndexNotReady`), makes progress when a delete fails (one warning per object per pass; a failed row does not re-enter the round), and re-reads the filesystem after every batch so a store whose figures do not move cannot empty itself. The disk watch judges bytes and inodes against `min_free` with a 1 % hysteresis, sets and clears the engine's low-disk flag, and triggers cleanup; rule 3 frees bytes and inodes alike (every object deleted returns two inodes) and stops on whichever target is reached last. Reconcile pages the index, adds missing rows, deletes rows whose object is really gone (`DeleteRowIfGone`), removes orphans older than an hour, leaves undescribed pairs alone and says so in one event, and persists its last run. Aggregates publish a `Snapshot` every 30 s (and once at start) with the store figures, the top packages, 24 hourly points, the totals, and `Flushed` — the tallies as of the last statistics flush — so that a reader can add the in-memory delta and agree with `/_metrics` at every instant. Stats attribute the deltas to the hour of the flush and prune rows older than 90 days nightly. `Close` stops every loop, waits, and flushes once more; `serve` closes the workers before the index and the store.

**Files:**
- Create: `internal/workers/workers.go`
- Create: `internal/workers/stamps.go`
- Create: `internal/workers/stats.go`
- Create: `internal/workers/aggregates.go`
- Create: `internal/workers/diskwatch.go`
- Create: `internal/workers/cleanup.go`
- Create: `internal/workers/reconcile.go`
- Create: `internal/workers/rebuild.go`
- Test: `internal/workers/harness_test.go`
- Test: `internal/workers/workers_test.go`
- Test: `internal/workers/stamps_test.go`
- Test: `internal/workers/stats_test.go`
- Test: `internal/workers/aggregates_test.go`
- Test: `internal/workers/diskwatch_test.go`
- Test: `internal/workers/cleanup_test.go`
- Test: `internal/workers/reconcile_test.go`

**Interfaces:**
- Consumes: Task 1; `metrics`, `config` (Plans A–B).
- Produces: `workers.Deps{Config, Store, Index, Engine, Registry, Tallies, Events, Logger, Clock}`, the `Index` and `Engine` interfaces (`*index.Late` and `*cache.Engine` satisfy them), `Clock`/`Ticker`/`SystemClock`; `Start(ctx, Deps) (*Workers, error)`, `(*Workers).Close() error`; `FlushStamps() error`, `FlushStats() error`, `PruneStats() error`, `RefreshAggregates(ctx) error`, `Snapshot() *Snapshot`, `CheckDisk(ctx) (Disk, error)`, `RunCleanup(ctx, reason string) (Report, error)`, `RunReconcile(ctx) (ReconcileReport, error)`, `RunRebuild(ctx) bool`; `Snapshot{At, IndexReady, Repos []RepoFigures, Bytes, MaxBytes, Disk store.Usage, Flushed map[string]metrics.Counts}`, `RepoFigures{Repo, Configured, Bytes, Objects, Packages, Top []index.NameHits, Hourly []HourPoint, Window, Totals index.Counters}`, `HourPoint{Hour, Counters}`, `Snapshotter interface{ Snapshot() *Snapshot }`, `FiguresOf(*Snapshot, repo string) RepoFigures`; `Disk{Usage, Low, Over, CleanupReason}`; `Report{Reason, Deleted, Bytes, ByRule map[string]RuleReport, Failed, DiskTarget}` with JSON tags (`DiskTarget` says which shortage rule 3 worked against: `bytes`, `inodes` or `bytes and inodes`), `RuleReport{Deleted, Bytes}`, `ReconcileReport{Walked, Added, Scanned, Removed, Orphans, Skipped, Unreadable, Undescribed, Errors}`; `ErrIndexNotReady`; the constants `ReasonNightly/Size/Disk/Admin`, `RuleUnused/Size/Disk`. Metric families registered by `Start`: `kissmirror_store_bytes/objects/packages{repo}`, `kissmirror_store_max_bytes`, `kissmirror_disk_free_bytes`, `kissmirror_cleanup_deleted_objects_total{repo,reason}`, `kissmirror_cleanup_deleted_bytes_total{repo,reason}`.

- [ ] **Step 1: Write the failing tests**

Create `internal/workers/harness_test.go`:

```go
package workers

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/metrics"
	"github.com/jonhicks/kissmirror/internal/store"
)

var ctx = context.Background()

// base is where every test's clock starts. The hour is not a round one, so
// that a test that crosses an hour boundary does so on purpose.
var base = time.Date(2026, 9, 18, 11, 30, 0, 0, time.UTC)

// testClock is the workers' clock under a test's hand: it never moves by
// itself, and a tick happens only when the test says so.
type testClock struct {
	mu      sync.Mutex
	now     time.Time
	tickers []*testTicker
	slept   time.Duration
	sleeps  int
}

func newClock() *testClock { return &testClock{now: base} }

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) NewTicker(d time.Duration) Ticker {
	t := &testTicker{c: make(chan time.Time, 1), every: d}
	c.mu.Lock()
	c.tickers = append(c.tickers, t)
	c.mu.Unlock()
	return t
}

// Sleep returns at once: a test must never wait for the pacing of a walk.
func (c *testClock) Sleep(_ context.Context, d time.Duration) {
	c.mu.Lock()
	c.slept += d
	c.sleeps++
	c.mu.Unlock()
}

func (c *testClock) advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func (c *testClock) set(t time.Time) {
	c.mu.Lock()
	c.now = t
	c.mu.Unlock()
}

// tickAll fires every ticker once. A ticker whose buffer is still full is
// skipped, exactly as time.Ticker drops a tick nobody read.
func (c *testClock) tickAll() {
	c.mu.Lock()
	tickers := append([]*testTicker(nil), c.tickers...)
	now := c.now
	c.mu.Unlock()
	for _, t := range tickers {
		if t.stopped.Load() {
			continue
		}
		select {
		case t.c <- now:
		default:
		}
	}
}

func (c *testClock) pauses() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sleeps
}

type testTicker struct {
	c       chan time.Time
	every   time.Duration
	stopped atomic.Bool
}

func (t *testTicker) C() <-chan time.Time { return t.c }
func (t *testTicker) Stop()               { t.stopped.Store(true) }

// testIndex is the real index with three hooks: a failure per call that a
// test wants to see survived, and a Fill it can hold open.
type testIndex struct {
	*index.Index

	mu           sync.Mutex
	applyErr     error
	addStatsErr  error
	fills        int
	fillBusy     bool
	fillEntered  chan struct{}
	fillRelease  chan struct{}
	fillsAtOnce  atomic.Int32
	fillsRunning atomic.Int32
}

func (t *testIndex) ApplyAccess(batch []index.Access) error {
	t.mu.Lock()
	err := t.applyErr
	t.mu.Unlock()
	if err != nil {
		return err
	}
	return t.Index.ApplyAccess(batch)
}

func (t *testIndex) AddStats(hour int64, deltas map[string]index.Counters) error {
	t.mu.Lock()
	err := t.addStatsErr
	t.mu.Unlock()
	if err != nil {
		return err
	}
	return t.Index.AddStats(hour, deltas)
}

// Fill stands in for index.Late.Fill: it records the rebuilds and, when a
// test asked for it, holds one open. The single-flight guard is the real
// Late's — the rebuild worker only reports what Fill said — so this one
// answers whatever the test set, false standing for "another caller holds
// the guard".
func (t *testIndex) Fill(ctx context.Context) bool {
	if n := t.fillsRunning.Add(1); n > t.fillsAtOnce.Load() {
		t.fillsAtOnce.Store(n)
	}
	defer t.fillsRunning.Add(-1)
	t.mu.Lock()
	t.fills++
	entered, release, ran := t.fillEntered, t.fillRelease, !t.fillBusy
	t.mu.Unlock()
	if entered != nil {
		entered <- struct{}{}
		<-release
	}
	return ran
}

// setFillBusy makes Fill answer "another caller holds the guard".
func (t *testIndex) setFillBusy(busy bool) {
	t.mu.Lock()
	t.fillBusy = busy
	t.mu.Unlock()
}

func (t *testIndex) fillCount() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.fills
}

// setFillHooks installs, or removes, the pair of channels that hold a Fill
// open. It goes through the mutex Fill reads them under.
func (t *testIndex) setFillHooks(entered, release chan struct{}) {
	t.mu.Lock()
	t.fillEntered, t.fillRelease = entered, release
	t.mu.Unlock()
}

func (t *testIndex) setApplyErr(err error) {
	t.mu.Lock()
	t.applyErr = err
	t.mu.Unlock()
}

func (t *testIndex) setAddStatsErr(err error) {
	t.mu.Lock()
	t.addStatsErr = err
	t.mu.Unlock()
}

// testStore is the real store with an injectable DiskUsage, which is the
// only way a test can put a filesystem under min_free.
type testStore struct {
	store.Store

	mu    sync.Mutex
	usage *store.Usage
	// freeing says that deleting an object gives its bytes back to the
	// reported free space, as a real filesystem does.
	freeing bool
	err     error
}

func (s *testStore) DiskUsage(ctx context.Context) (store.Usage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return store.Usage{}, s.err
	}
	if s.usage == nil {
		return s.Store.DiskUsage(ctx)
	}
	return *s.usage, nil
}

func (s *testStore) Delete(ctx context.Context, id store.ID) error {
	var size int64
	if m, err := s.Store.Stat(ctx, id); err == nil {
		size = m.Size
	}
	if err := s.Store.Delete(ctx, id); err != nil {
		return err
	}
	s.mu.Lock()
	if s.freeing && s.usage != nil {
		s.usage.FreeBytes += uint64(size)
	}
	s.mu.Unlock()
	return nil
}

func (s *testStore) setUsage(u store.Usage) {
	s.mu.Lock()
	s.usage = &u
	s.mu.Unlock()
}

// testEngine is the real engine with a set of objects whose delete fails, so
// that a test can see cleanup walk past one and keep going.
type testEngine struct {
	Engine
	mu       sync.Mutex
	unusable map[string]bool
	deletes  int
}

func (e *testEngine) Delete(ctx context.Context, id store.ID) error {
	e.mu.Lock()
	e.deletes++
	bad := e.unusable[id.String()]
	e.mu.Unlock()
	if bad {
		return errors.New("test: this object cannot be deleted")
	}
	return e.Engine.Delete(ctx, id)
}

func (e *testEngine) refuse(ids ...store.ID) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.unusable == nil {
		e.unusable = map[string]bool{}
	}
	for _, id := range ids {
		e.unusable[id.String()] = true
	}
}

// rig is a real store, a real index and a real engine in a temporary
// directory, with the workers' clock in the test's hand.
type rig struct {
	t       *testing.T
	dir     string
	fs      *store.FS
	st      *testStore
	ix      *testIndex
	eng     *testEngine
	reg     *metrics.Registry
	tallies *metrics.Tallies
	events  *metrics.Events
	clock   *testClock
	cfg     *config.Config
	deps    Deps
	w       *Workers
}

// newRig builds everything but the workers: a test may change the
// configuration or the dependencies before it calls start.
func newRig(t *testing.T) *rig {
	t.Helper()
	dir := t.TempDir()
	fs, err := store.OpenFS(dir, store.FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { fs.Close() })
	ixdb, err := index.Open(filepath.Join(dir, index.FileName))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ixdb.Close() })

	g := &rig{
		t: t, dir: dir, fs: fs,
		st:      &testStore{Store: fs},
		ix:      &testIndex{Index: ixdb},
		reg:     metrics.NewRegistry(),
		tallies: metrics.NewTallies(),
		events:  metrics.NewEvents(),
		clock:   newClock(),
	}
	g.cfg = &config.Config{
		Data: dir,
		Cleanup: config.Cleanup{
			UnusedDays: 90,
			MinFree:    config.MinFree{Percent: 5},
			At:         config.ClockTime{Hour: 3},
		},
		Repos: []*config.Repo{{
			Name: "tools", Format: config.FormatRaw, UnusedDays: 90,
			Upstreams: []*config.Upstream{{
				Name: "up", URL: "http://upstream.invalid/", TTL: config.TTL{D: time.Hour}, MaxDownloads: 4,
			}},
		}},
	}
	engine, err := cache.New(cache.Options{
		Config: g.cfg, Store: g.st, Index: g.ix, Registry: g.reg,
		Tallies: g.tallies, Events: g.events, Now: g.clock.Now,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(engine.Close)
	g.eng = &testEngine{Engine: engine}
	g.deps = Deps{
		Config: g.cfg, Store: g.st, Index: g.ix, Engine: g.eng,
		Registry: g.reg, Tallies: g.tallies, Events: g.events, Clock: g.clock,
	}
	return g
}

// start builds the workers and waits for the passes that run before their
// first tick, so that a test that sets a disk usage or reads a figure cannot
// race them. Close runs before the index and the store close, because the
// last flush writes to both.
func (g *rig) start() *Workers {
	g.t.Helper()
	w, err := Start(ctx, g.deps)
	if err != nil {
		g.t.Fatal(err)
	}
	g.t.Cleanup(func() { w.Close() })
	g.w = w
	w.firstPasses.Wait()
	return w
}

// put commits an object of the given size and returns its id. The content is
// deterministic, so two objects of the same size differ only by their key.
func (g *rig) put(repo, upstream, key string, size int) store.ID {
	g.t.Helper()
	id := store.ID{Repo: repo, Upstream: upstream, Key: key}
	body := strings.Repeat(key+"-", size/(len(key)+1)+1)[:size]
	tmp, err := g.fs.TempFile()
	if err != nil {
		g.t.Fatal(err)
	}
	if _, err := tmp.WriteString(body); err != nil {
		g.t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(body))
	m := &store.Meta{
		Kind: store.KindRaw, Name: "", URL: "https://upstream.invalid/" + key,
		Size: int64(size), SHA256: hex.EncodeToString(sum[:]), ContentType: "application/octet-stream",
		FetchedAt: g.clock.Now(), CheckedAt: g.clock.Now(),
	}
	if err := g.fs.Commit(ctx, id, tmp, m); err != nil {
		g.t.Fatal(err)
	}
	return id
}

// index fills the index from the store and marks it ready, with every row
// last read at the given time.
func (g *rig) index(lastAccess time.Time) {
	g.t.Helper()
	if _, err := g.ix.Rebuild(ctx, g.fs, lastAccess); err != nil {
		g.t.Fatal(err)
	}
}

// touch moves an object's last access forward, the way serving it does.
func (g *rig) touch(id store.ID, at time.Time) {
	g.t.Helper()
	err := g.ix.Index.ApplyAccess([]index.Access{
		{Repo: id.Repo, Upstream: id.Upstream, Key: id.Key, At: at, Hits: 1},
	})
	if err != nil {
		g.t.Fatal(err)
	}
}

func (g *rig) has(id store.ID) bool {
	_, err := g.fs.Stat(ctx, id)
	return err == nil
}

func (g *rig) row(id store.ID) (index.Row, bool) {
	g.t.Helper()
	row, ok, err := g.ix.Get(id.Repo, id.Upstream, id.Key)
	if err != nil {
		g.t.Fatal(err)
	}
	return row, ok
}

func (g *rig) rows() int {
	g.t.Helper()
	all, err := g.ix.Page(index.Row{}, 0)
	if err != nil {
		g.t.Fatal(err)
	}
	return len(all)
}

func (g *rig) totalSize() int64 {
	g.t.Helper()
	n, err := g.ix.TotalSize()
	if err != nil {
		g.t.Fatal(err)
	}
	return n
}

// metric returns the value of one series of the registry, by the line the
// text format writes for it.
func (g *rig) metric(line string) string {
	g.t.Helper()
	var b strings.Builder
	if err := g.reg.WriteText(&b); err != nil {
		g.t.Fatal(err)
	}
	for _, l := range strings.Split(b.String(), "\n") {
		if name, value, ok := strings.Cut(l, " "); ok && name == line {
			return value
		}
	}
	return ""
}

func (g *rig) eventsAbout(text string) int {
	n := 0
	for _, e := range g.events.Recent() {
		if strings.Contains(e.Message, text) {
			n++
		}
	}
	return n
}

// eventually waits for something another goroutine brings about. It is only
// ever used for the ticker loops; every pass is called directly.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

// fileCount counts the files under one tree of the data directory.
func (g *rig) fileCount(tree string) int {
	g.t.Helper()
	n := 0
	err := filepath.WalkDir(filepath.Join(g.dir, tree), func(_ string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			n++
		}
		return nil
	})
	if err != nil {
		g.t.Fatal(err)
	}
	return n
}
```

Create `internal/workers/workers_test.go`:

```go
package workers

import (
	"context"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/metrics"
	"github.com/jonhicks/kissmirror/internal/store"
)

func TestStartRequiresItsDependencies(t *testing.T) {
	g := newRig(t)
	full := g.deps
	for name, broken := range map[string]func(d *Deps){
		"Config":   func(d *Deps) { d.Config = nil },
		"Store":    func(d *Deps) { d.Store = nil },
		"Index":    func(d *Deps) { d.Index = nil },
		"Engine":   func(d *Deps) { d.Engine = nil },
		"Registry": func(d *Deps) { d.Registry = nil },
		"Tallies":  func(d *Deps) { d.Tallies = nil },
		"Events":   func(d *Deps) { d.Events = nil },
	} {
		d := full
		broken(&d)
		if _, err := Start(ctx, d); err == nil {
			t.Errorf("Start without %s returned no error", name)
		}
	}
}

func TestTheLoopsRunTheirPasses(t *testing.T) {
	g := newRig(t)
	id := g.put("tools", "up", "a.txt", 100)
	g.index(base.Add(-time.Hour))
	g.st.setUsage(store.Usage{FreeBytes: 900, TotalBytes: 1000, FreeInodes: 900, TotalInodes: 1000})
	w := g.start()

	g.eng.Stamps().Record(id, base)
	g.clock.tickAll()

	eventually(t, "the stamps loop to write the access time", func() bool {
		row, ok := g.row(id)
		return ok && row.Hits == 1
	})
	eventually(t, "the aggregates loop to publish a snapshot", func() bool {
		return w.Snapshot().IndexReady && len(w.Snapshot().Repos) == 1
	})
	eventually(t, "the disk loop to set the free-space gauge", func() bool {
		return g.metric("kissmirror_disk_free_bytes") == "900"
	})
	eventually(t, "the rebuild loop to ask for a fill", func() bool {
		return g.ix.fillCount() > 0
	})
}

func TestCloseStopsEveryLoopAndLeavesNothingBehind(t *testing.T) {
	g := newRig(t)
	g.index(base)
	w := g.start()
	g.clock.tickAll()

	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if n := w.live.Load(); n != 0 {
		t.Fatalf("%d loops are still running after Close", n)
	}
	g.clock.mu.Lock()
	tickers := append([]*testTicker(nil), g.clock.tickers...)
	g.clock.mu.Unlock()
	if len(tickers) == 0 {
		t.Fatal("no ticker was created")
	}
	for _, ticker := range tickers {
		if !ticker.stopped.Load() {
			t.Errorf("the ticker of %s was not stopped", ticker.every)
		}
	}
	// Closing twice must not hang or panic: a shutdown that failed halfway
	// runs the deferred Close of the command as well as its own.
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
}

// TestRebuildReportsWhatTheIndexSaid: the worker owns no guard of its own. It
// asks the index to fill and passes on the answer, which is what the loop
// logs nothing about and what a test of the loop can see.
func TestRebuildReportsWhatTheIndexSaid(t *testing.T) {
	g := newRig(t)
	w := g.start()
	if !w.RunRebuild(ctx) {
		t.Error("RunRebuild = false although the index filled")
	}
	g.ix.setFillBusy(true)
	if w.RunRebuild(ctx) {
		t.Error("RunRebuild = true although a rebuild was already under way")
	}
}

// TestRebuildDoesNotJoinTheFillTheIndexStartedItself is the failure the guard
// exists for: `serve` calls index.Late.Start, which fills in its own
// goroutine, and the rebuild worker's first tick comes a minute later — while
// that fill is still walking a large store. Both would walk meta/ and both
// would upsert. The guard is the Late's, so this test uses a real one, over a
// store whose Walk is held open.
func TestRebuildDoesNotJoinTheFillTheIndexStartedItself(t *testing.T) {
	g := newRig(t)
	g.put("tools", "up", "a.txt", 100)

	walking, release := make(chan struct{}, 1), make(chan struct{})
	held := &heldWalkStore{Store: g.fs, walking: walking, release: release}
	late := index.NewLate(filepath.Join(g.dir, "late.sqlite"), held, nil, g.events, g.reg, g.clock.Now)
	t.Cleanup(late.Close)
	g.deps.Index = late
	w := g.start()

	// The fill Start began is inside the store walk and holds the guard.
	late.Start(ctx)
	<-walking
	if w.RunRebuild(ctx) {
		t.Error("the rebuild worker walked the store while the index was already filling it")
	}
	close(release)

	eventually(t, "the fill the index started to finish", late.Ready)
	if n := held.walks.Load(); n != 1 {
		t.Errorf("the store was walked %d times, want 1", n)
	}
	// The guard is released afterwards: the loop must be able to try again a
	// minute later, which is what a failed rebuild relies on.
	if !w.RunRebuild(ctx) {
		t.Error("the guard was not released")
	}
}

// heldWalkStore counts the walks of the store and holds the first one open
// until the test lets it go.
type heldWalkStore struct {
	store.Store
	walks   atomic.Int64
	walking chan struct{}
	release chan struct{}
	once    sync.Once
}

func (s *heldWalkStore) Walk(ctx context.Context, fn func(*store.Meta) error) error {
	s.walks.Add(1)
	s.once.Do(func() {
		s.walking <- struct{}{}
		<-s.release
	})
	return s.Store.Walk(ctx, fn)
}

// TestTheFiguresAreInBeforeTheFirstTick: until the two publishing passes have
// run, /_status says the store holds nothing and the free-disk gauge is zero
// — a dashboard that is wrong for the first minute of every instance's life,
// and a cliff at the start of every graph. They run once in their own
// goroutine, so Start still does not wait for a table scan.
func TestTheFiguresAreInBeforeTheFirstTick(t *testing.T) {
	g := newRig(t)
	g.put("tools", "up", "a.txt", 100)
	g.index(base)
	g.st.setUsage(store.Usage{FreeBytes: 900, TotalBytes: 1000, FreeInodes: 900, TotalInodes: 1000})
	w := g.start() // no tickAll anywhere in this test

	snap := w.Snapshot()
	if !snap.IndexReady || len(snap.Repos) != 1 || snap.Bytes != 100 {
		t.Fatalf("snapshot = %+v: the first aggregates pass did not run", snap)
	}
	if snap.Disk.FreeBytes != 900 {
		t.Errorf("disk free = %d, want 900", snap.Disk.FreeBytes)
	}
	if v := g.metric("kissmirror_disk_free_bytes"); v != "900" {
		t.Errorf("kissmirror_disk_free_bytes = %q, want 900: the gauge must not start at zero", v)
	}
}

// The first look at the disk sets the gauge and the flag; the cleanup it can
// ask for waits for the first tick. An instance that deleted objects a second
// after its port bound would surprise the operator who just started it.
func TestTheFirstLookAtTheDiskDeletesNothing(t *testing.T) {
	g := newRig(t)
	g.cfg.Cleanup.MaxSize = 150
	id := g.put("tools", "up", "a.txt", 100)
	g.put("tools", "up", "b.txt", 100)
	g.index(base)
	g.st.setUsage(store.Usage{FreeBytes: 10, TotalBytes: 1000, FreeInodes: 900, TotalInodes: 1000})
	g.start()

	if !g.has(id) {
		t.Error("the first look deleted an object")
	}
	if !lowDisk(g) {
		t.Error("the first look must still set the low-disk flag")
	}
	// The tick that follows is the one that cleans up.
	g.clock.tickAll()
	eventually(t, "the disk watch to run a cleanup", func() bool { return !g.has(id) })
}

// TestTheReconcileScheduleBelongsToTheDataDirectory: the pass is weekly, and
// an instance restarted every week for updates would never reach the seventh
// day if the count started at every start. The last pass is recorded in the
// index and read back by the next process.
func TestTheReconcileScheduleBelongsToTheDataDirectory(t *testing.T) {
	g := newRig(t)
	g.index(base)
	w := g.start()

	// Nothing recorded yet: the first pass waits an hour after this start,
	// late enough not to compete with a rebuild.
	w.reconcilePass(ctx)
	if at, err := g.ix.ReconciledAt(); err != nil || !at.IsZero() {
		t.Fatalf("ReconciledAt = %s, %v: a pass ran in the first hour", at, err)
	}
	g.clock.advance(firstReconcileDelay)
	w.reconcilePass(ctx)
	at, err := g.ix.ReconciledAt()
	if err != nil {
		t.Fatal(err)
	}
	if want := g.clock.Now(); !at.Equal(want.Truncate(time.Second)) {
		t.Fatalf("ReconciledAt = %s, want %s", at, want)
	}

	// A restart, two days later: a new set of workers over the same data
	// directory. The week is not up, so nothing runs.
	g.reg = metrics.NewRegistry()
	g.deps.Registry = g.reg
	g.clock.advance(48 * time.Hour)
	restarted := g.start()
	restarted.reconcilePass(ctx)
	if again, _ := g.ix.ReconciledAt(); !again.Equal(at) {
		t.Errorf("ReconciledAt = %s, want the recorded %s: the week is not up", again, at)
	}
	g.clock.advance(reconcilePeriod)
	restarted.reconcilePass(ctx)
	if again, _ := g.ix.ReconciledAt(); !again.After(at) {
		t.Errorf("ReconciledAt = %s: the week is up and the pass must run", again)
	}
}
```

Create `internal/workers/stamps_test.go`:

```go
package workers

import (
	"errors"
	"testing"
	"time"
)

func TestFlushStampsWritesTheAccessTimesAndHits(t *testing.T) {
	g := newRig(t)
	id := g.put("tools", "up", "a.txt", 16)
	g.index(base.Add(-time.Hour))
	w := g.start()

	served := base.Add(30 * time.Minute)
	g.eng.Stamps().Record(id, served)
	g.eng.Stamps().Record(id, served.Add(time.Minute))
	if err := w.FlushStamps(); err != nil {
		t.Fatal(err)
	}
	row, ok := g.row(id)
	if !ok {
		t.Fatal("the row is gone")
	}
	if row.Hits != 2 {
		t.Errorf("hits = %d, want 2", row.Hits)
	}
	if want := served.Add(time.Minute).Truncate(time.Second); !row.LastAccess.Equal(want) {
		t.Errorf("last access = %s, want %s", row.LastAccess, want)
	}
}

func TestFlushStampsWithNothingToDoWritesNothing(t *testing.T) {
	g := newRig(t)
	w := g.start()
	g.ix.setApplyErr(errors.New("no write must happen"))
	if err := w.FlushStamps(); err != nil {
		t.Fatalf("an empty batch must not reach the index: %v", err)
	}
}

func TestAFailedStampsBatchIsRecordedAgain(t *testing.T) {
	g := newRig(t)
	id := g.put("tools", "up", "a.txt", 16)
	g.index(base.Add(-time.Hour))
	w := g.start()

	broken := errors.New("the index is having a bad day")
	g.ix.setApplyErr(broken)
	g.eng.Stamps().Record(id, base)
	g.eng.Stamps().Record(id, base)
	if err := w.FlushStamps(); !errors.Is(err, broken) {
		t.Fatalf("FlushStamps = %v, want the index's error", err)
	}
	if row, _ := g.row(id); row.Hits != 0 {
		t.Fatalf("hits = %d, want 0: nothing was written", row.Hits)
	}

	// The stamps of the failed batch are back in the engine's batch, where
	// the hits recorded since are added to them.
	g.eng.Stamps().Record(id, base.Add(time.Minute))
	g.ix.setApplyErr(nil)
	if err := w.FlushStamps(); err != nil {
		t.Fatal(err)
	}
	row, _ := g.row(id)
	if row.Hits != 3 {
		t.Errorf("hits = %d, want 3: two from the failed batch and one from after it", row.Hits)
	}
	if want := base.Add(time.Minute); !row.LastAccess.Equal(want) {
		t.Errorf("last access = %s, want %s", row.LastAccess, want)
	}
}

func TestCloseFlushesTheStampsOneLastTime(t *testing.T) {
	g := newRig(t)
	id := g.put("tools", "up", "a.txt", 16)
	g.index(base.Add(-time.Hour))
	w := g.start()

	g.eng.Stamps().Record(id, base)
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if row, _ := g.row(id); row.Hits != 1 {
		t.Errorf("hits = %d, want 1: Close flushes what was batched", row.Hits)
	}
}
```

Create `internal/workers/stats_test.go`:

```go
package workers

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/metrics"
)

func TestFlushStatsWritesTheDeltaIntoTheHourOfTheFlush(t *testing.T) {
	g := newRig(t)
	w := g.start()

	// base is 11:30, so the first flush lands in the hour of 11:00 and the
	// second, after the clock has crossed noon, in the hour of 12:00.
	g.tallies.Add("tools", metrics.Counts{ClientRequests: 3, Hits: 2, BytesFromCache: 100})
	if err := w.FlushStats(); err != nil {
		t.Fatal(err)
	}
	firstHour := index.HourOf(base)

	g.clock.advance(31 * time.Minute)
	g.tallies.Add("tools", metrics.Counts{ClientRequests: 1, Misses: 1, BytesFromUpstream: 50})
	if err := w.FlushStats(); err != nil {
		t.Fatal(err)
	}
	secondHour := index.HourOf(g.clock.Now())
	if firstHour == secondHour {
		t.Fatal("the test did not cross an hour boundary")
	}

	hourly, err := g.ix.HourlyStats("tools", firstHour, secondHour)
	if err != nil {
		t.Fatal(err)
	}
	if c := hourly[firstHour]; c.ClientRequests != 3 || c.Hits != 2 || c.BytesFromCache != 100 {
		t.Errorf("the first hour holds %+v", c)
	}
	// The second row holds only what was counted since the first flush: the
	// tallies grow for ever, the rows hold periods.
	if c := hourly[secondHour]; c.ClientRequests != 1 || c.Misses != 1 || c.Hits != 0 || c.BytesFromUpstream != 50 {
		t.Errorf("the second hour holds %+v", c)
	}
	totals, err := g.ix.Totals("tools")
	if err != nil {
		t.Fatal(err)
	}
	if totals.ClientRequests != 4 || totals.Hits != 2 || totals.Misses != 1 {
		t.Errorf("the all-time row holds %+v", totals)
	}
}

func TestFlushStatsWithoutTrafficWritesNothing(t *testing.T) {
	g := newRig(t)
	w := g.start()
	g.ix.setAddStatsErr(errors.New("no write must happen"))
	if err := w.FlushStats(); err != nil {
		t.Fatalf("an empty delta must not reach the index: %v", err)
	}
	g.ix.setAddStatsErr(nil)

	g.tallies.Add("tools", metrics.Counts{ClientRequests: 1})
	if err := w.FlushStats(); err != nil {
		t.Fatal(err)
	}
	g.ix.setAddStatsErr(errors.New("no write must happen"))
	if err := w.FlushStats(); err != nil {
		t.Fatalf("a second flush with nothing new must not reach the index: %v", err)
	}
}

func TestAFailedStatsFlushKeepsTheDeltaForTheNextOne(t *testing.T) {
	g := newRig(t)
	w := g.start()

	broken := errors.New("the index is having a bad day")
	g.ix.setAddStatsErr(broken)
	g.tallies.Add("tools", metrics.Counts{ClientRequests: 5})
	if err := w.FlushStats(); !errors.Is(err, broken) {
		t.Fatalf("FlushStats = %v, want the index's error", err)
	}
	g.ix.setAddStatsErr(nil)
	g.tallies.Add("tools", metrics.Counts{ClientRequests: 2})
	if err := w.FlushStats(); err != nil {
		t.Fatal(err)
	}
	totals, _ := g.ix.Totals("tools")
	if totals.ClientRequests != 7 {
		t.Errorf("client requests = %d, want 7: the failed period is written by the next flush", totals.ClientRequests)
	}
}

func TestPruneStatsKeepsNinetyDaysAndTheAllTimeRow(t *testing.T) {
	g := newRig(t)
	w := g.start()

	old := index.HourOf(base.Add(-100 * 24 * time.Hour))
	recent := index.HourOf(base.Add(-time.Hour))
	for _, hour := range []int64{old, recent} {
		if err := g.ix.AddStats(hour, map[string]index.Counters{"tools": {ClientRequests: 1}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.PruneStats(); err != nil {
		t.Fatal(err)
	}
	hourly, err := g.ix.HourlyStats("tools", old, recent)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := hourly[old]; ok {
		t.Error("a row older than ninety days survived the prune")
	}
	if _, ok := hourly[recent]; !ok {
		t.Error("a row of the last hour was pruned")
	}
	if totals, _ := g.ix.Totals("tools"); totals.ClientRequests != 2 {
		t.Errorf("the all-time row holds %+v: the prune must not touch it", totals)
	}
}

// absentIndex is an index that is open for reading but has nowhere to write
// the two figures that exist nowhere else, which is what index.Late answers
// between a failed open at start and the open that succeeds.
type absentIndex struct {
	Index
	mu     sync.Mutex
	absent bool
}

func (a *absentIndex) setAbsent(v bool) {
	a.mu.Lock()
	a.absent = v
	a.mu.Unlock()
}

func (a *absentIndex) gone() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.absent
}

func (a *absentIndex) AddStats(hour int64, deltas map[string]index.Counters) error {
	if a.gone() {
		return index.ErrNoIndex
	}
	return a.Index.AddStats(hour, deltas)
}

func (a *absentIndex) ApplyAccess(batch []index.Access) error {
	if a.gone() {
		return index.ErrNoIndex
	}
	return a.Index.ApplyAccess(batch)
}

// The counters of a period exist nowhere but in the delta the flush computes:
// dropping them because the index is not open yet loses that minute of
// traffic from the history for ever. The mark does not move, so the next
// flush after the late open writes the whole period.
func TestStatisticsWaitForAnIndexThatIsNotOpenYet(t *testing.T) {
	g := newRig(t)
	absent := &absentIndex{Index: g.ix, absent: true}
	g.deps.Index = absent
	w := g.start()

	g.tallies.Add("tools", metrics.Counts{ClientRequests: 3, Hits: 2})
	if err := w.FlushStats(); !errors.Is(err, index.ErrNoIndex) {
		t.Fatalf("FlushStats = %v, want index.ErrNoIndex", err)
	}
	absent.setAbsent(false)
	g.tallies.Add("tools", metrics.Counts{ClientRequests: 1, Misses: 1})
	if err := w.FlushStats(); err != nil {
		t.Fatal(err)
	}
	totals, err := g.ix.Totals("tools")
	if err != nil {
		t.Fatal(err)
	}
	if totals.ClientRequests != 4 || totals.Hits != 2 || totals.Misses != 1 {
		t.Errorf("all-time row = %+v: the period before the index opened was lost", totals)
	}
}

// The same for the access stamps: they are what cleanup evicts by, and a
// cache that forgets them throws away what is in daily use. The batch goes
// back to the engine, where the hits recorded since are added to it.
func TestTheStampsWaitForAnIndexThatIsNotOpenYet(t *testing.T) {
	g := newRig(t)
	id := g.put("tools", "up", "a.txt", 16)
	g.index(base.Add(-time.Hour))
	absent := &absentIndex{Index: g.ix, absent: true}
	g.deps.Index = absent
	w := g.start()

	g.eng.Stamps().Record(id, base)
	g.eng.Stamps().Record(id, base)
	if err := w.FlushStamps(); !errors.Is(err, index.ErrNoIndex) {
		t.Fatalf("FlushStamps = %v, want index.ErrNoIndex", err)
	}
	absent.setAbsent(false)
	g.eng.Stamps().Record(id, base.Add(time.Minute))
	if err := w.FlushStamps(); err != nil {
		t.Fatal(err)
	}
	if row, _ := g.row(id); row.Hits != 3 {
		t.Errorf("hits = %d, want 3: the two recorded before the index opened and the one after", row.Hits)
	}
}
```

Create `internal/workers/aggregates_test.go`:

```go
package workers

import (
	"errors"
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
```

Create `internal/workers/diskwatch_test.go`:

```go
package workers

import (
	"errors"
	"testing"

	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/store"
)

// usage is a filesystem of 1000 units with the given free bytes and inodes.
func usage(freeBytes, freeInodes uint64) store.Usage {
	return store.Usage{FreeBytes: freeBytes, TotalBytes: 1000, FreeInodes: freeInodes, TotalInodes: 1000}
}

func TestCheckDiskFlipsTheFlagOnBytes(t *testing.T) {
	g := newRig(t) // min_free is 5% of 1000, so 50, and the margin is 10
	w := g.start()

	g.st.setUsage(usage(200, 900))
	if d, err := w.CheckDisk(ctx); err != nil || d.Low || d.CleanupReason != "" {
		t.Fatalf("a healthy disk: %+v, %v", d, err)
	}
	if lowDisk(g) {
		t.Fatal("the flag is set on a healthy disk")
	}

	g.st.setUsage(usage(40, 900))
	d, err := w.CheckDisk(ctx)
	if err != nil || !d.Low || d.CleanupReason != ReasonDisk {
		t.Fatalf("under min_free: %+v, %v", d, err)
	}
	if !lowDisk(g) {
		t.Fatal("the flag must be set under min_free")
	}

	// Back over min_free but inside the margin: the flag stays, or it would
	// flap and raise two events a minute.
	g.st.setUsage(usage(55, 900))
	if _, err := w.CheckDisk(ctx); err != nil {
		t.Fatal(err)
	}
	if !lowDisk(g) {
		t.Fatal("the flag must stay inside the one per cent margin")
	}

	g.st.setUsage(usage(61, 900))
	if _, err := w.CheckDisk(ctx); err != nil {
		t.Fatal(err)
	}
	if lowDisk(g) {
		t.Fatal("the flag must be cleared above min_free plus the margin")
	}
	if v := g.metric("kissmirror_disk_free_bytes"); v != "61" {
		t.Errorf("kissmirror_disk_free_bytes = %q", v)
	}
}

func TestCheckDiskFlipsTheFlagOnInodes(t *testing.T) {
	g := newRig(t)
	w := g.start()

	// Plenty of bytes, no inodes left: a cache of small files runs out of
	// them first, and a commit then fails on a filesystem that is not full.
	g.st.setUsage(usage(900, 40))
	d, err := w.CheckDisk(ctx)
	if err != nil || !d.Low || d.CleanupReason != ReasonDisk {
		t.Fatalf("under min_free in inodes: %+v, %v", d, err)
	}
	if !lowDisk(g) {
		t.Fatal("the flag must be set when the inodes are low")
	}

	g.st.setUsage(usage(900, 55))
	if _, err := w.CheckDisk(ctx); err != nil {
		t.Fatal(err)
	}
	if !lowDisk(g) {
		t.Fatal("the flag must stay inside the margin on inodes too")
	}

	g.st.setUsage(usage(900, 61))
	if _, err := w.CheckDisk(ctx); err != nil {
		t.Fatal(err)
	}
	if lowDisk(g) {
		t.Fatal("the flag must be cleared once the inodes are back")
	}
}

func TestCheckDiskIgnoresInodesWhereThereAreNone(t *testing.T) {
	g := newRig(t)
	w := g.start()
	// A filesystem with no fixed inode count reports zero for both fields.
	g.st.setUsage(store.Usage{FreeBytes: 900, TotalBytes: 1000})
	if d, err := w.CheckDisk(ctx); err != nil || d.Low {
		t.Fatalf("%+v, %v", d, err)
	}
	if lowDisk(g) {
		t.Fatal("zero inodes out of zero must not read as a full disk")
	}
}

func TestCheckDiskAsksForCleanupWhenTheStoreIsOverMaxSize(t *testing.T) {
	g := newRig(t)
	g.cfg.Cleanup.MaxSize = 150
	g.put("tools", "up", "a.txt", 100)
	g.put("tools", "up", "b.txt", 100)
	g.index(base)
	w := g.start()

	g.st.setUsage(usage(900, 900))
	d, err := w.CheckDisk(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !d.Over || d.CleanupReason != ReasonSize {
		t.Fatalf("200 bytes over a 150-byte limit: %+v", d)
	}
	if d.Low {
		t.Error("the disk is fine: only the size rule applies")
	}
}

func TestCheckDiskReportsAFilesystemItCannotRead(t *testing.T) {
	g := newRig(t)
	w := g.start()
	g.st.mu.Lock()
	g.st.err = errors.New("statfs said no")
	g.st.mu.Unlock()
	if _, err := w.CheckDisk(ctx); err == nil {
		t.Fatal("a filesystem that cannot be read must be reported")
	}
}

// lowDisk reads the engine's flag through the status it publishes.
func lowDisk(g *rig) bool {
	type statuser interface{ Status() cache.Status }
	return g.eng.Engine.(statuser).Status().LowDisk
}
```

Create `internal/workers/cleanup_test.go`:

```go
package workers

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/store"
)

// contextDone returns a context that is already over.
func contextDone() (context.Context, context.CancelFunc) {
	c, cancel := context.WithCancel(ctx)
	cancel()
	return c, cancel
}

func configClockTime(hour, minute int) config.ClockTime {
	return config.ClockTime{Hour: hour, Minute: minute}
}

func TestCleanupRule1DeletesWhatWentUnused(t *testing.T) {
	g := newRig(t)
	old := g.put("tools", "up", "old.txt", 100)
	fresh := g.put("tools", "up", "fresh.txt", 100)
	// Every row was last read a hundred days ago; the fresh one was read
	// again this morning.
	g.index(base.Add(-100 * 24 * time.Hour))
	g.touch(fresh, base)
	w := g.start()

	rep, err := w.RunCleanup(ctx, ReasonNightly)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Deleted != 1 || rep.Bytes != 100 || rep.ByRule[RuleUnused].Deleted != 1 {
		t.Fatalf("report = %+v", rep)
	}
	if g.has(old) {
		t.Error("the object nobody read for a hundred days is still there")
	}
	if !g.has(fresh) {
		t.Error("the object read this morning was deleted")
	}
	if _, ok := g.row(old); ok {
		t.Error("the row of the deleted object is still in the index")
	}
	if v := g.metric(`kissmirror_cleanup_deleted_objects_total{repo="tools",reason="unused"}`); v != "1" {
		t.Errorf("deleted objects counter = %q", v)
	}
	if v := g.metric(`kissmirror_cleanup_deleted_bytes_total{repo="tools",reason="unused"}`); v != "100" {
		t.Errorf("deleted bytes counter = %q", v)
	}
}

func TestCleanupRule1KeepsForEverWithUnusedDaysZero(t *testing.T) {
	g := newRig(t)
	g.cfg.Repos[0].UnusedDays = 0
	id := g.put("tools", "up", "old.txt", 100)
	g.index(base.Add(-1000 * 24 * time.Hour))
	w := g.start()

	rep, err := w.RunCleanup(ctx, ReasonNightly)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Deleted != 0 || !g.has(id) {
		t.Fatalf("unused_days 0 keeps for ever: %+v", rep)
	}
}

func TestCleanupRule2StopsAtNinetyPerCentOfMaxSize(t *testing.T) {
	g := newRig(t)
	// Ten objects of 100 bytes against a limit of 500: the store must come
	// down to 450, which is four objects, and the four least recently read
	// must be the ones that go.
	g.cfg.Cleanup.MaxSize = 500
	g.cfg.Repos[0].UnusedDays = 0 // rule 1 must not do rule 2's work
	var ids []store.ID
	for _, key := range []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j"} {
		ids = append(ids, g.put("tools", "up", key+".txt", 100))
	}
	g.index(base)
	for i, id := range ids {
		g.touch(id, base.Add(time.Duration(i)*time.Minute))
	}
	w := g.start()

	rep, err := w.RunCleanup(ctx, ReasonSize)
	if err != nil {
		t.Fatal(err)
	}
	if total := g.totalSize(); total > 450 {
		t.Fatalf("the store holds %d bytes, want at most 90%% of 500", total)
	}
	if total := g.totalSize(); total != 400 {
		t.Fatalf("the store holds %d bytes, want 400: one object more than the target", total)
	}
	if rep.ByRule[RuleSize].Deleted != 6 || rep.Deleted != 6 {
		t.Fatalf("report = %+v", rep)
	}
	for _, id := range ids[:6] {
		if g.has(id) {
			t.Errorf("%s was read longest ago and is still there", id)
		}
	}
	for _, id := range ids[6:] {
		if !g.has(id) {
			t.Errorf("%s was read most recently and was deleted", id)
		}
	}
}

func TestCleanupRule2DoesNothingUnderMaxSize(t *testing.T) {
	g := newRig(t)
	g.cfg.Cleanup.MaxSize = 500
	g.cfg.Repos[0].UnusedDays = 0
	g.put("tools", "up", "a.txt", 100)
	g.index(base)
	w := g.start()

	rep, err := w.RunCleanup(ctx, ReasonSize)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Deleted != 0 {
		t.Fatalf("report = %+v", rep)
	}
}

func TestCleanupRule3FreesWhatTheDiskIsMissing(t *testing.T) {
	g := newRig(t)
	g.cfg.Repos[0].UnusedDays = 0
	var ids []store.ID
	for _, key := range []string{"a", "b", "c", "d"} {
		ids = append(ids, g.put("tools", "up", key+".txt", 100))
	}
	g.index(base)
	for i, id := range ids {
		g.touch(id, base.Add(time.Duration(i)*time.Minute))
	}
	// min_free is 5% of 1000, the margin another 1%: 60 bytes must be free,
	// and 10 are. Deleting the two least recently read gives back 200, which
	// is more than the 50 that were missing, so the pass stops after them.
	g.st.setUsage(store.Usage{FreeBytes: 10, TotalBytes: 1000, FreeInodes: 900, TotalInodes: 1000})
	g.st.mu.Lock()
	g.st.freeing = true
	g.st.mu.Unlock()
	w := g.start()

	rep, err := w.RunCleanup(ctx, ReasonDisk)
	if err != nil {
		t.Fatal(err)
	}
	if rep.ByRule[RuleDisk].Deleted != 1 || rep.Bytes != 100 {
		t.Fatalf("report = %+v: one object of 100 bytes covers the 50 that were missing", rep)
	}
	if g.has(ids[0]) {
		t.Error("the object read longest ago is still there")
	}
	if !g.has(ids[1]) {
		t.Error("the pass deleted more than the disk was missing")
	}
	if v := g.metric(`kissmirror_cleanup_deleted_objects_total{repo="tools",reason="disk"}`); v != "1" {
		t.Errorf("deleted objects counter = %q", v)
	}
}

func TestCleanupRule3StopsOnAStoreWhoseFiguresDoNotMove(t *testing.T) {
	g := newRig(t)
	g.cfg.Repos[0].UnusedDays = 0
	for _, key := range []string{"a", "b", "c", "d", "e"} {
		g.put("tools", "up", key+".txt", 100)
	}
	g.index(base)
	// The free space never moves, whatever is deleted. The pass must stop
	// once it has deleted what was missing instead of emptying the store.
	g.st.setUsage(store.Usage{FreeBytes: 10, TotalBytes: 1000, FreeInodes: 900, TotalInodes: 1000})
	w := g.start()

	rep, err := w.RunCleanup(ctx, ReasonDisk)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Deleted != 1 {
		t.Fatalf("report = %+v, want one object deleted and no second round", rep)
	}
}

// Rule 3 has an inode target beside the byte one: a cache of many small files
// runs out of inodes while the free space still looks healthy, and a rule that
// only freed bytes would leave that filesystem in pass-through for ever, with
// a cleanup every minute that deletes nothing.
func TestCleanupRule3FreesInodesOnAFilesystemThatHasTheBytes(t *testing.T) {
	g := newRig(t)
	g.cfg.Repos[0].UnusedDays = 0
	var ids []store.ID
	for _, key := range []string{"a", "b", "c", "d"} {
		ids = append(ids, g.put("tools", "up", key+".txt", 100))
	}
	g.index(base)
	for i, id := range ids {
		g.touch(id, base.Add(time.Duration(i)*time.Minute))
	}
	// Plenty of bytes, no inodes: 50 of the 1000 are wanted (min_free is 5 %)
	// plus a margin of 10, and 55 are free, so 5 are missing. Each object
	// deleted gives back two — its own and its sidecar's — so three objects
	// must go, and the pass must stop there.
	g.st.setUsage(store.Usage{FreeBytes: 900, TotalBytes: 1000, FreeInodes: 55, TotalInodes: 1000})
	w := g.start()

	rep, err := w.RunCleanup(ctx, ReasonDisk)
	if err != nil {
		t.Fatal(err)
	}
	if rep.ByRule[RuleDisk].Deleted != 3 {
		t.Fatalf("report = %+v: three objects give back the six inodes that cover the five missing", rep)
	}
	if rep.DiskTarget != "inodes" {
		t.Errorf("disk_target = %q, want inodes: a pass that frees no measurable space must say why it ran", rep.DiskTarget)
	}
	if !g.has(ids[3]) {
		t.Error("the pass deleted more than the inode target asked for")
	}
}

func TestCleanupMakesProgressWhenADeleteFails(t *testing.T) {
	g := newRig(t)
	stuck := g.put("tools", "up", "stuck.txt", 100)
	other := g.put("tools", "up", "other.txt", 100)
	g.index(base.Add(-100 * 24 * time.Hour))
	g.eng.refuse(stuck)
	w := g.start()

	rep, err := w.RunCleanup(ctx, ReasonNightly)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Deleted != 1 || rep.Failed != 1 {
		t.Fatalf("report = %+v: the pass walks past what it cannot delete", rep)
	}
	if g.has(other) {
		t.Error("the object that could go is still there")
	}
	if !g.has(stuck) {
		t.Error("the object that could not go was deleted after all")
	}
	if _, ok := g.row(stuck); !ok {
		t.Error("the row of an object that could not be deleted must stay for the next pass")
	}
}

// An object that cannot be deleted comes back at the head of the next page a
// rule reads, because the delete that would have removed it is the one that
// failed. It must be counted and warned about once per pass, not once per
// round, or a pass over a large store logs it every batch it frees.
func TestCleanupWarnsAboutAnUndeletableObjectOncePerPass(t *testing.T) {
	defer func(n int) { cleanupBatch = n }(cleanupBatch)
	cleanupBatch = 2

	g := newRig(t)
	stuck := g.put("tools", "up", "stuck.txt", 100)
	other := g.put("tools", "up", "other.txt", 100)
	g.index(base.Add(-100 * 24 * time.Hour))
	// The stuck one is read longest ago, so it heads every page.
	g.touch(stuck, base.Add(-100*24*time.Hour))
	g.touch(other, base.Add(-99*24*time.Hour))
	g.eng.refuse(stuck)
	w := g.start()

	rep, err := w.RunCleanup(ctx, ReasonNightly)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Deleted != 1 || rep.Failed != 1 {
		t.Fatalf("report = %+v: the object that could not go is counted once for the whole pass", rep)
	}
	if !g.has(stuck) || g.has(other) {
		t.Error("the wrong objects went")
	}
}

func TestCleanupDropsARowWhoseObjectIsGone(t *testing.T) {
	g := newRig(t)
	id := g.put("tools", "up", "ghost.txt", 100)
	g.index(base.Add(-100 * 24 * time.Hour))
	// What a purge during a rebuild leaves behind: a row with no object.
	if err := g.fs.Delete(ctx, id); err != nil {
		t.Fatal(err)
	}
	w := g.start()

	rep, err := w.RunCleanup(ctx, ReasonNightly)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Failed != 0 {
		t.Fatalf("report = %+v: a missing object is not a failure", rep)
	}
	if _, ok := g.row(id); ok {
		t.Error("the row of an object that is gone must be dropped")
	}
}

func TestCleanupWaitsForTheIndex(t *testing.T) {
	g := newRig(t)
	id := g.put("tools", "up", "a.txt", 100)
	w := g.start() // nothing has rebuilt the index: it describes nothing

	if _, err := w.RunCleanup(ctx, ReasonNightly); !errors.Is(err, ErrIndexNotReady) {
		t.Fatalf("RunCleanup = %v, want ErrIndexNotReady", err)
	}
	if !g.has(id) {
		t.Fatal("an index that knows nothing must never be read as an empty store")
	}
}

func TestCleanupRunsOnePassAtATime(t *testing.T) {
	g := newRig(t)
	g.index(base)
	w := g.start()

	// The semaphore is the guard; a caller whose context is already over
	// must not wait for it for ever.
	w.cleanupSem <- struct{}{}
	over, cancel := contextDone()
	defer cancel()
	if _, err := w.RunCleanup(over, ReasonAdmin); !errors.Is(err, context.Canceled) {
		t.Fatalf("RunCleanup = %v, want the context's error", err)
	}
	<-w.cleanupSem
}

func TestTheNightlyRunIsDueOnceADay(t *testing.T) {
	at := configClockTime(3, 0)
	day := base.Truncate(24 * time.Hour)
	beforeIt := day.Add(2 * time.Hour)
	afterIt := day.Add(4 * time.Hour)
	if due(beforeIt, day, at) {
		t.Error("nothing is due before the hour comes round")
	}
	if !due(afterIt, day, at) {
		t.Error("the run is due once the hour has passed")
	}
	if due(afterIt.Add(time.Hour), afterIt, at) {
		t.Error("the run must not happen twice in a day")
	}
	if !due(afterIt.AddDate(0, 0, 1), afterIt, at) {
		t.Error("the run is due again the next day")
	}
}

// TestCleanupSeesTheAccessesStillInTheEnginesBatch: rule 1 evicts by
// last_access, and the engine holds up to ten seconds of stamps in memory. An
// object that came back into use five seconds ago must not be deleted as
// ninety days idle and fetched again on the next request.
func TestCleanupSeesTheAccessesStillInTheEnginesBatch(t *testing.T) {
	g := newRig(t)
	id := g.put("tools", "up", "back-in-use.txt", 100)
	idle := g.put("tools", "up", "really-idle.txt", 100)
	// Both rows were last read a hundred days ago, past unused_days.
	g.index(base.AddDate(0, 0, -100))
	w := g.start()

	// One of them was served a moment ago; the stamp is still in the batch.
	g.eng.Stamps().Record(id, g.clock.Now())

	rep, err := w.RunCleanup(ctx, ReasonNightly)
	if err != nil {
		t.Fatal(err)
	}
	if g.has(idle) {
		t.Error("an object nobody has read for a hundred days survived rule 1")
	}
	if !g.has(id) {
		t.Fatalf("an object served a moment ago was deleted as unused: %+v", rep)
	}
	if row, ok := g.row(id); !ok || !row.LastAccess.Equal(g.clock.Now().Truncate(time.Second)) {
		t.Errorf("row = %+v: the pass must flush the stamps before it reads them", row)
	}
}
```

Create `internal/workers/reconcile_test.go`:

```go
package workers

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/store"
)

// stray writes a file straight into one of the store's trees, the way a
// crash or a restore leaves one behind, with the given age.
func (g *rig) stray(tree, rel, body string, age time.Duration) string {
	g.t.Helper()
	path := filepath.Join(g.dir, tree, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		g.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		g.t.Fatal(err)
	}
	when := time.Now().Add(-age)
	if err := os.Chtimes(path, when, when); err != nil {
		g.t.Fatal(err)
	}
	return path
}

func TestReconcileAddsMissingRowsAndDeletesRowsWhoseObjectIsGone(t *testing.T) {
	g := newRig(t)
	kept := g.put("tools", "up", "kept.txt", 100)
	gone := g.put("tools", "up", "gone.txt", 100)
	g.index(base)
	// An object committed while the index was not there, and a row whose
	// object a purge removed during a rebuild.
	missing := g.put("tools", "up", "missing.txt", 100)
	if err := g.fs.Delete(ctx, gone); err != nil {
		t.Fatal(err)
	}
	w := g.start()

	rep, err := w.RunReconcile(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Added != 1 || rep.Removed != 1 {
		t.Fatalf("report = %+v, want one row added and one removed", rep)
	}
	if _, ok := g.row(missing); !ok {
		t.Error("the object the index did not know is still missing from it")
	}
	if _, ok := g.row(gone); ok {
		t.Error("the row of an object that is gone is still there")
	}
	if _, ok := g.row(kept); !ok {
		t.Error("the row of a healthy object was removed")
	}
	if row, _ := g.row(missing); !row.LastAccess.Equal(base) {
		t.Errorf("last access of a row added by reconcile = %s, want now (%s)", row.LastAccess, base)
	}
	if g.eventsAbout("reconcile added 1 rows") != 1 {
		t.Errorf("one event per pass, not one per file: %+v", g.events.Recent())
	}
}

func TestReconcileRemovesOnlyOldOrphans(t *testing.T) {
	g := newRig(t)
	g.put("tools", "up", "kept.txt", 100)
	g.index(base)
	oldObject := g.stray("objects", "tools/up/old-orphan.bin", "bytes", 2*time.Hour)
	youngObject := g.stray("objects", "tools/up/young-orphan.bin", "bytes", time.Minute)
	badSidecar := g.stray("meta", "tools/up/broken.json", "{not json", 2*time.Hour)
	w := g.start()

	rep, err := w.RunReconcile(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Orphans != 2 || rep.Unreadable != 1 {
		t.Fatalf("report = %+v, want two orphans removed, one of them unreadable", rep)
	}
	for _, path := range []string{oldObject, badSidecar} {
		if _, err := os.Lstat(path); err == nil {
			t.Errorf("%s is older than the grace period and is still there", path)
		}
	}
	if _, err := os.Lstat(youngObject); err != nil {
		t.Errorf("a young orphan can be a commit in progress and must be left alone: %v", err)
	}
	if g.eventsAbout("unreadable sidecars") == 0 {
		t.Errorf("an unreadable sidecar must be announced: %+v", g.events.Recent())
	}
}

// paths returns the object and the sidecar of an id, the way the store lays
// them out.
func (g *rig) paths(id store.ID) (object, sidecar string) {
	g.t.Helper()
	return g.fs.ObjectPath(id),
		filepath.Join(g.fs.MetaRoot(), id.Repo, id.Upstream, filepath.FromSlash(id.Key)) + ".json"
}

// TestReconcileLeavesAStoreWhoseObjectsLostTheirStamp is the failure this
// pass must never have: a data directory restored by a backup tool that
// rounds modification times to the second. Every object is then present and
// undescribed. Reading that as "sidecars without objects" and "objects
// without sidecars" would delete the whole cache in one pass — the exact
// store `kissmirror index restamp` exists to repair.
func TestReconcileLeavesAStoreWhoseObjectsLostTheirStamp(t *testing.T) {
	g := newRig(t)
	id := g.put("tools", "up", "restored.tar.gz", 100)
	g.index(base)
	object, sidecar := g.paths(id)
	// What tar's default format leaves behind: the nanoseconds are gone, and
	// both files are old enough that the grace period does not protect them.
	old := time.Now().Add(-2 * time.Hour).Truncate(time.Second)
	for _, path := range []string{object, sidecar} {
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
	w := g.start()

	rep, err := w.RunReconcile(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Orphans != 0 || rep.Removed != 0 {
		t.Fatalf("report = %+v: a restamped store must lose nothing", rep)
	}
	if rep.Undescribed != 1 {
		t.Errorf("Undescribed = %d, want 1", rep.Undescribed)
	}
	for _, path := range []string{object, sidecar} {
		if _, err := os.Lstat(path); err != nil {
			t.Errorf("%s was deleted: %v", path, err)
		}
	}
	if _, ok := g.row(id); !ok {
		t.Error("the row of an object that is on disk was removed")
	}
	if n := g.eventsAbout("run kissmirror index restamp"); n != 1 {
		t.Errorf("%d events naming the repair, want exactly one per pass: %+v", n, g.events.Recent())
	}
}

// changedOrphans reports an orphan whose file has been written again since,
// which is what happens when a commit lands on that path while reconcile is
// pacing its way through the list.
type changedOrphans struct {
	store.Store
	path string
}

func (s changedOrphans) Orphans(ctx context.Context, olderThan time.Duration, fn func(store.Orphan) error) (store.Notices, error) {
	return store.Notices{}, fn(store.Orphan{Path: s.path, Reason: store.ReasonNoSidecar, ModTime: time.Unix(1, 0)})
}

func TestReconcileLeavesAnOrphanThatChangedSinceItWasReported(t *testing.T) {
	g := newRig(t)
	g.index(base)
	path := g.stray("objects", "tools/up/reborn.bin", "a live object now", 2*time.Hour)
	g.deps.Store = changedOrphans{Store: g.st, path: path}
	w := g.start()

	rep, err := w.RunReconcile(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Skipped != 1 || rep.Orphans != 0 {
		t.Fatalf("report = %+v, want the orphan left alone", rep)
	}
	if _, err := os.Lstat(path); err != nil {
		t.Errorf("the file was removed although it had changed: %v", err)
	}
}

// unreadableStore is a store whose orphan walk cannot examine everything,
// which is what a directory the process may not read looks like.
type unreadableStore struct {
	store.Store
}

func (s unreadableStore) Orphans(ctx context.Context, olderThan time.Duration, fn func(store.Orphan) error) (store.Notices, error) {
	return store.Notices{}, errors.New("store: orphans: 3 entries could not be examined")
}

func TestReconcileAnnouncesAStoreItCannotRead(t *testing.T) {
	g := newRig(t)
	g.index(base)
	g.deps.Store = unreadableStore{Store: g.st}
	w := g.start()

	rep, err := w.RunReconcile(ctx)
	if err != nil {
		t.Fatalf("a store that cannot be examined everywhere must not stop the pass: %v", err)
	}
	if rep.Errors != 1 {
		t.Fatalf("report = %+v", rep)
	}
	if g.eventsAbout("could not examine part of the store") == 0 {
		t.Errorf("the operator must hear about it: %+v", g.events.Recent())
	}
}

func TestReconcilePacesItsWalks(t *testing.T) {
	g := newRig(t)
	defer func(n int) { paceEvery = n }(paceEvery)
	paceEvery = 2
	for _, key := range []string{"a", "b", "c", "d", "e"} {
		g.put("tools", "up", key+".txt", 10)
	}
	g.index(base)
	w := g.start()

	if _, err := w.RunReconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if g.clock.pauses() == 0 {
		t.Error("a weekly walk of a large store must pause for the machine it runs on")
	}
}

func TestReconcileWaitsForTheIndex(t *testing.T) {
	g := newRig(t)
	g.put("tools", "up", "a.txt", 100)
	w := g.start()
	if _, err := w.RunReconcile(ctx); !errors.Is(err, ErrIndexNotReady) {
		t.Fatalf("RunReconcile = %v, want ErrIndexNotReady: a rebuild is what fills an empty index", err)
	}
}

func TestReconcilePagesTheIndexInsteadOfHoldingACursor(t *testing.T) {
	g := newRig(t)
	defer func(n int) { reconcileBatch = n }(reconcileBatch)
	reconcileBatch = 2
	var ids []store.ID
	for _, key := range []string{"a", "b", "c", "d", "e"} {
		ids = append(ids, g.put("tools", "up", key+".txt", 10))
	}
	g.index(base)
	for _, id := range ids[:3] {
		if err := g.fs.Delete(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	w := g.start()

	rep, err := w.RunReconcile(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Removed != 3 || rep.Scanned < 5 {
		t.Fatalf("report = %+v: every page must be visited", rep)
	}
	if g.rows() != 2 {
		t.Errorf("the index holds %d rows, want 2", g.rows())
	}
}

// failingPage is an index whose paging fails, which is how a pass breaks in
// the middle: a busy SQLite, a store half-unreadable.
type failingPage struct {
	Index
	fail atomic.Bool
}

func (f *failingPage) Page(after index.Row, limit int) ([]index.Row, error) {
	if f.fail.Load() {
		return nil, errors.New("test: the index is busy")
	}
	return f.Index.Page(after, limit)
}

// The date is recorded by the pass, not by the loop: a reconcile an operator
// asked for through the admin API is the same walk, so it defers the weekly
// one instead of leaving the store walked twice in an hour.
func TestAReconcileTriggeredByHandRecordsTheDate(t *testing.T) {
	g := newRig(t)
	g.index(base)
	w := g.start()

	if _, err := w.RunReconcile(ctx); err != nil {
		t.Fatal(err)
	}
	at, err := g.ix.ReconciledAt()
	if err != nil {
		t.Fatal(err)
	}
	if want := g.clock.Now(); !at.Equal(want) {
		t.Fatalf("ReconciledAt = %s, want %s", at, want)
	}

	// The loop now finds the week not up, however long the process has been
	// running.
	g.clock.advance(firstReconcileDelay)
	w.reconcilePass(ctx)
	if again, _ := g.ix.ReconciledAt(); !again.Equal(at) {
		t.Errorf("ReconciledAt = %s, want the pass by hand to have deferred the weekly one (%s)", again, at)
	}
}

// A pass that failed half way must not mark the week done: the store would go
// unreconciled for another seven days over one busy minute.
func TestAFailedReconcileDoesNotMarkTheWeekDone(t *testing.T) {
	g := newRig(t)
	g.put("tools", "up", "a.txt", 100)
	g.index(base)
	failing := &failingPage{Index: g.ix}
	g.deps.Index = failing
	w := g.start()

	failing.fail.Store(true)
	g.clock.advance(firstReconcileDelay)
	w.reconcilePass(ctx)
	if at, err := g.ix.ReconciledAt(); err != nil || !at.IsZero() {
		t.Fatalf("ReconciledAt = %s, %v: a pass that failed recorded nothing", at, err)
	}

	// The next tick tries again, and this one finishes.
	failing.fail.Store(false)
	w.reconcilePass(ctx)
	if at, _ := g.ix.ReconciledAt(); !at.Equal(g.clock.Now()) {
		t.Errorf("ReconciledAt = %s, want %s: the retry must record the pass", at, g.clock.Now())
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./internal/workers/`
Expected: FAIL to build with `undefined: Start`, `undefined: Deps` and others.

- [ ] **Step 3: Write the implementation**

Create `internal/workers/workers.go`:

```go
// Package workers is the housekeeping of a running instance (spec §9.2,
// §9.3, §10): the access stamps and the request counters into the index, the
// figures the dashboard reads, the disk watch, cleanup, reconcile and the
// index rebuild.
//
// Every worker is a function that runs one pass — FlushStamps, RunCleanup,
// RunReconcile and the rest — plus a ticker loop that calls it. The passes
// are what the admin API and the tests call, so that nothing has to wait for
// a schedule to see what a worker does, and so that a test never sleeps: the
// clock is injected.
//
// The store is the truth and the index is disposable, so a pass that needs
// the index to describe the whole store asks Ready first and does nothing
// while a rebuild is under way (cleanup, the store figures). Nothing a
// worker starts outlives Close.
package workers

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/metrics"
	"github.com/jonhicks/kissmirror/internal/store"
)

// The schedules of spec §10. The last three are how often a worker asks
// whether its turn has come, not how often it runs: cleanup runs nightly at
// cleanup.at, reconcile weekly, and the rebuild only when the index does not
// describe the store. They are variables so that a test can shorten them;
// nothing else writes them.
var (
	stampsEvery     = 10 * time.Second
	statsEvery      = time.Minute
	aggregatesEvery = 30 * time.Second
	diskEvery       = time.Minute
	cleanupEvery    = time.Minute
	reconcileEvery  = time.Hour
	rebuildEvery    = time.Minute
)

const (
	// reconcilePeriod is how long passes between two reconcile passes.
	reconcilePeriod = 7 * 24 * time.Hour
	// firstReconcileDelay is when the first pass runs on a data directory
	// that has never recorded one.
	firstReconcileDelay = time.Hour
	// statsRetention is how long the hourly rows are kept (spec §9.2).
	statsRetention = 90 * 24 * time.Hour
)

// Index is the index as the workers use it. It is an interface because the
// index of a running instance may be absent at start and arrive later
// (index.Late, which satisfies this), and because a test needs one call of
// it to fail.
//
// Its queries answer empty rather than failing while there is no index; the
// callers that must not act on an empty answer ask Ready first.
type Index interface {
	// Ready reports whether the index describes the whole store.
	Ready() bool
	// Fill rebuilds the index when it does not describe the store, one
	// rebuild at a time, and reports whether this call was the one that ran.
	// The guard is the index holder's, because it starts a rebuild of its
	// own before the workers exist (index.Late.Start).
	Fill(ctx context.Context) bool
	// ReconciledAt and SetReconciledAt persist the weekly reconcile's
	// schedule, so that an instance restarted every week still reconciles.
	ReconciledAt() (time.Time, error)
	SetReconciledAt(at time.Time) error

	ApplyAccess(batch []index.Access) error
	AddStats(hour int64, deltas map[string]index.Counters) error
	PruneStats(beforeHour int64) error
	Aggregates() ([]index.Aggregate, error)
	TopPackages(repo string, n int) ([]index.NameHits, error)
	HourlyStats(repo string, fromHour, toHour int64) (map[int64]index.Counters, error)
	Totals(repo string) (index.Counters, error)
	Unused(repo string, before time.Time, limit int) ([]index.Row, error)
	LRU(limit int) ([]index.Row, error)
	TotalSize() (int64, error)
	Upsert(row index.Row) error
	Delete(repo, upstream, key string) error
	Get(repo, upstream, key string) (index.Row, bool, error)
	Page(after index.Row, limit int) ([]index.Row, error)
}

// What a running instance passes, checked here so that a change to either
// side is a compile error and not a surprise in serve.
var (
	_ Index  = (*index.Late)(nil)
	_ Engine = (*cache.Engine)(nil)
)

// Engine is what the workers need of the cache engine: the batch of access
// stamps, the delete that takes the object's lock so that cleanup never
// races a commit, and the low-disk switch that only the disk watch clears.
type Engine interface {
	Stamps() *cache.Stamps
	Delete(ctx context.Context, id store.ID) error
	// DeleteRowIfGone removes the row of an object that is really gone, under
	// the same lock, and reports whether it did. Reconcile deletes rows with
	// it rather than through the index: a commit that lands between the look
	// and the delete would otherwise cost a live object its row for a week.
	DeleteRowIfGone(ctx context.Context, id store.ID) (bool, error)
	SetLowDisk(low bool)
}

// Deps are what the workers run on. Everything but Logger and Clock is
// required; Clock defaults to the system clock.
type Deps struct {
	Config   *config.Config
	Store    store.Store
	Index    Index
	Engine   Engine
	Registry *metrics.Registry
	Tallies  *metrics.Tallies
	Events   *metrics.Events
	Logger   *slog.Logger
	Clock    Clock
}

// Clock is the workers' one source of time: every schedule, every pause and
// every timestamp goes through it, so that a test drives the loops instead
// of waiting for them.
type Clock interface {
	Now() time.Time
	// NewTicker returns a ticker that fires every d until it is stopped.
	NewTicker(d time.Duration) Ticker
	// Sleep pauses for d, or until the context ends. It is what paces the
	// long walks of reconcile.
	Sleep(ctx context.Context, d time.Duration)
}

// Ticker is one running ticker: time.Ticker behind an interface.
type Ticker interface {
	C() <-chan time.Time
	Stop()
}

// SystemClock is the real time source, which Start uses when Deps names none.
type SystemClock struct{}

func (SystemClock) Now() time.Time { return time.Now() }

func (SystemClock) NewTicker(d time.Duration) Ticker { return &systemTicker{time.NewTicker(d)} }

func (SystemClock) Sleep(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
	case <-ctx.Done():
	}
}

type systemTicker struct{ t *time.Ticker }

func (s *systemTicker) C() <-chan time.Time { return s.t.C }
func (s *systemTicker) Stop()               { s.t.Stop() }

// Workers is the set of running loops. It is also the Snapshotter the
// dashboard reads.
type Workers struct {
	deps  Deps
	log   *slog.Logger
	clock Clock
	m     workerMetrics

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
	// live counts the loops that are running. Close returns with it at zero,
	// which is the promise that nothing a worker started outlives it.
	live atomic.Int64
	// firstPasses is the passes that run before their first tick and have not
	// finished. It is what "the figures are in" means, and the only way to
	// wait for a goroutine Start deliberately does not block on.
	firstPasses sync.WaitGroup

	// snap is the figures the dashboard reads, replaced whole by the
	// aggregates pass. It is never nil.
	snap atomic.Pointer[Snapshot]

	// stats holds the tallies as the last flush saw them, so that a flush
	// writes the difference and not the total.
	stats struct {
		mu   sync.Mutex
		last map[string]metrics.Counts
	}

	// cleanupSem is a mutex one can wait on with a context: cleanup runs
	// nightly, on a disk-watch trigger and on demand, and two passes at once
	// would fight over the same least recently used rows.
	cleanupSem chan struct{}

	// started is when Start ran. It is the fallback schedule of the first
	// reconcile, for a data directory that has never recorded one.
	started time.Time
	// topAt is when the aggregates pass last queried the ten most downloaded
	// packages, as Unix nanoseconds. That query is a GROUP BY over a repo's
	// whole table and the pass runs every thirty seconds; the list changes by
	// the hour, so it is refreshed every few minutes and carried over in
	// between.
	topAt atomic.Int64

	// announced is the unconfigured repos the aggregates pass has already put
	// in the event ring, so that each one is announced once and not every
	// thirty seconds for the life of the process.
	announced struct {
		mu    sync.Mutex
		repos map[string]bool
	}

	// due holds the last run of the two calendar workers. reconcile is read
	// from the index at the first look — it outlives the process — and held
	// here after that; a zero value means "not known yet".
	due struct {
		mu        sync.Mutex
		cleanup   time.Time
		reconcile time.Time
	}
}

type workerMetrics struct {
	storeBytes, storeObjects, storePackages *metrics.Gauge
	storeMax, diskFree                      *metrics.Gauge
	deletedObjects, deletedBytes            *metrics.Counter
}

// Start registers the store and housekeeping metrics and starts one loop per
// worker of spec §10. The context is the life of the workers; so is Close,
// which must run before the index and the store are closed, because the last
// flush of the stamps and the counters writes to both.
func Start(ctx context.Context, d Deps) (*Workers, error) {
	if d.Config == nil || d.Store == nil || d.Index == nil || d.Engine == nil ||
		d.Registry == nil || d.Tallies == nil || d.Events == nil {
		return nil, errors.New("workers: Config, Store, Index, Engine, Registry, Tallies and Events are required")
	}
	if d.Logger == nil {
		d.Logger = slog.New(slog.DiscardHandler)
	}
	if d.Clock == nil {
		d.Clock = SystemClock{}
	}
	w := &Workers{deps: d, log: d.Logger, clock: d.Clock, cleanupSem: make(chan struct{}, 1)}
	w.registerMetrics()
	now := w.clock.Now()
	w.snap.Store(&Snapshot{At: now})
	w.started, w.due.cleanup = now, now
	w.ctx, w.cancel = context.WithCancel(ctx)

	// The two passes that publish figures run once before their first tick:
	// until they have, /_status says nothing is in the store and the free-disk
	// gauge is zero, which is a cliff at the start of every graph and a
	// dashboard that is wrong for the first minute of every instance's life.
	// They run in their own goroutine, so Start still never blocks on a scan.
	w.every(stampsEvery, false, func(context.Context) { w.report("stamps", w.FlushStamps()) })
	w.every(statsEvery, false, func(context.Context) { w.report("stats", w.FlushStats()) })
	w.every(aggregatesEvery, true, func(ctx context.Context) { w.report("aggregates", w.RefreshAggregates(ctx)) })
	// The first look at the disk sets the gauge and the low-disk flag, and
	// nothing else: a cleanup that deleted objects a second after the port
	// bound would surprise an operator who has just started the process, and
	// the schedule is a minute away. firstLook is read and written by this
	// one goroutine.
	firstLook := true
	w.every(diskEvery, true, func(ctx context.Context) {
		if firstLook {
			firstLook = false
			_, err := w.CheckDisk(ctx)
			w.report("disk", err)
			return
		}
		w.diskPass(ctx)
	})
	w.every(cleanupEvery, false, w.cleanupPass)
	w.every(reconcileEvery, false, w.reconcilePass)
	w.every(rebuildEvery, false, func(ctx context.Context) { w.RunRebuild(ctx) })
	return w, nil
}

// every runs pass on a ticker until the context ends, and once before the
// first tick when atStart. It is the only place a worker gets a goroutine, so
// that Close can wait for all of them. The ticker is created before the
// goroutine: a test that drives the clock can fire it as soon as Start
// returns.
func (w *Workers) every(d time.Duration, atStart bool, pass func(ctx context.Context)) {
	t := w.clock.NewTicker(d)
	w.wg.Add(1)
	w.live.Add(1)
	if atStart {
		w.firstPasses.Add(1)
	}
	go func() {
		defer w.wg.Done()
		defer w.live.Add(-1)
		defer t.Stop()
		if atStart {
			if w.ctx.Err() == nil {
				pass(w.ctx)
			}
			w.firstPasses.Done()
		}
		for {
			select {
			case <-w.ctx.Done():
				return
			case <-t.C():
				pass(w.ctx)
			}
		}
	}()
}

// report logs what a pass could not do. A worker never stops because one
// pass failed: the next tick tries again.
//
// "There is no index yet" is logged at debug: it is already an error line and
// an event of its own where it happened, the flush that met it kept what it
// could not write, and a warning every ten seconds until the index opens
// would bury everything else.
func (w *Workers) report(worker string, err error) {
	if err == nil || w.ctx.Err() != nil {
		return
	}
	if errors.Is(err, index.ErrNoIndex) {
		w.log.Debug("a housekeeping pass waited for the index", "worker", worker, "err", err)
		return
	}
	w.log.Warn("a housekeeping pass failed", "worker", worker, "err", err)
}

// Close stops every loop, waits for them, and flushes the access stamps and
// the request counters one last time (spec §9.2). The two flushes happen
// after the loops have stopped, so that nothing is counted twice.
func (w *Workers) Close() error {
	w.cancel()
	w.wg.Wait()
	return errors.Join(w.FlushStamps(), w.FlushStats())
}

// registerMetrics registers the store and housekeeping families of spec
// §11.4. Every configured repo has its series from the start, so that a
// dashboard draws a line before the first pass; the figures stay at zero
// while the index is rebuilding, and are never zeroed afterwards.
func (w *Workers) registerMetrics() {
	r := w.deps.Registry
	w.m = workerMetrics{
		storeBytes:    r.Gauge("kissmirror_store_bytes", "Bytes held in the store, by repo.", "repo"),
		storeObjects:  r.Gauge("kissmirror_store_objects", "Objects held in the store, by repo.", "repo"),
		storePackages: r.Gauge("kissmirror_store_packages", "Distinct package names held, by repo.", "repo"),
		storeMax:      r.Gauge("kissmirror_store_max_bytes", "The configured size limit of the store; zero when there is none."),
		diskFree:      r.Gauge("kissmirror_disk_free_bytes", "Free bytes on the filesystem that holds the data directory."),
		deletedObjects: r.Counter("kissmirror_cleanup_deleted_objects_total",
			"Objects deleted by cleanup, by the rule that deleted them.", "repo", "reason"),
		deletedBytes: r.Counter("kissmirror_cleanup_deleted_bytes_total",
			"Bytes deleted by cleanup, by the rule that deleted them.", "repo", "reason"),
	}
	for _, repo := range w.deps.Config.Repos {
		w.m.storeBytes.Set(0, repo.Name)
		w.m.storeObjects.Set(0, repo.Name)
		w.m.storePackages.Set(0, repo.Name)
	}
	w.m.storeMax.Set(float64(w.deps.Config.Cleanup.MaxSize))
}

// event adds one line to the ring the dashboard shows.
func (w *Workers) event(level, format string, args ...any) {
	w.deps.Events.Add(metrics.Event{Level: level, Message: fmt.Sprintf(format, args...)})
}

// diskPass is the disk watch of spec §10: it looks, and runs cleanup when
// the store is over its limit or the disk is low. The cleanup runs in this
// loop's own goroutine, so that Close waits for it like everything else.
func (w *Workers) diskPass(ctx context.Context) {
	d, err := w.CheckDisk(ctx)
	if err != nil {
		w.report("disk", err)
		return
	}
	if d.CleanupReason == "" {
		return
	}
	if _, err := w.RunCleanup(ctx, d.CleanupReason); err != nil && !errors.Is(err, ErrIndexNotReady) {
		w.report("cleanup", err)
	}
}

// cleanupPass runs the nightly cleanup of spec §10 and the pruning of the
// hourly statistics that goes with it. An index that is still rebuilding does
// not lose the night: the run is not marked done, so the next tick tries
// again until the index describes the store.
func (w *Workers) cleanupPass(ctx context.Context) {
	now := w.clock.Now()
	w.due.mu.Lock()
	last := w.due.cleanup
	w.due.mu.Unlock()
	if !due(now, last, w.deps.Config.Cleanup.At) {
		return
	}
	_, err := w.RunCleanup(ctx, ReasonNightly)
	if errors.Is(err, ErrIndexNotReady) || ctx.Err() != nil {
		return
	}
	w.report("cleanup", err)
	w.due.mu.Lock()
	w.due.cleanup = now
	w.due.mu.Unlock()
	w.report("stats", w.PruneStats())
}

// due reports whether the daily time at has come round since last. It
// compares against the most recent occurrence rather than counting hours, so
// that a clock that jumps — a suspended machine, a change of summer time —
// still runs the job once a day and not twice.
func due(now, last time.Time, at config.ClockTime) bool {
	occurrence := time.Date(now.Year(), now.Month(), now.Day(), at.Hour, at.Minute, 0, 0, now.Location())
	if occurrence.After(now) {
		occurrence = occurrence.AddDate(0, 0, -1)
	}
	return last.Before(occurrence)
}

// reconcilePass runs the weekly reconcile of spec §9.3.
//
// The schedule is the index's, not the process's: an instance restarted every
// week for updates would otherwise never reach the seventh day. A data
// directory that has never recorded a pass — a new one, or one whose index
// was replaced — gets its first an hour after this start, late enough that it
// does not compete with the rebuild.
func (w *Workers) reconcilePass(ctx context.Context) {
	now := w.clock.Now()
	last, known := w.lastReconcile()
	switch {
	case known && now.Sub(last) < reconcilePeriod:
		return
	case !known && now.Sub(w.started) < firstReconcileDelay:
		return
	}
	_, err := w.RunReconcile(ctx)
	if errors.Is(err, ErrIndexNotReady) || ctx.Err() != nil {
		return
	}
	// Only a pass that finished marks the week done, and RunReconcile is what
	// records it. A pass that failed half way — a store that went unreadable,
	// a SQLite hiccup — is retried at the next tick instead of leaving the
	// store unreconciled for another seven days.
	w.report("reconcile", err)
}

// lastReconcile is when a reconcile pass last finished on this data
// directory, and whether that is known at all. The index is asked once; after
// that this process's own answer is the newer one.
func (w *Workers) lastReconcile() (time.Time, bool) {
	w.due.mu.Lock()
	defer w.due.mu.Unlock()
	if !w.due.reconcile.IsZero() {
		return w.due.reconcile, true
	}
	at, err := w.deps.Index.ReconciledAt()
	if err != nil {
		w.report("reconcile", err)
		return time.Time{}, false
	}
	if at.IsZero() {
		return time.Time{}, false
	}
	w.due.reconcile = at
	return at, true
}
```

Create `internal/workers/stamps.go`:

```go
package workers

import "fmt"

// FlushStamps writes the access stamps the engine batched in memory into the
// index, in one transaction (spec §9.2). The loop runs it every ten seconds,
// and Close once more.
//
// A batch whose write failed is put back into the engine's batch rather than
// dropped: last_access and hits are what cleanup evicts by, and a cache that
// forgets them throws away what is in daily use. Putting them back there
// rather than keeping them here also bounds the memory — the batch holds one
// entry per object, however many flushes failed in a row — and the next
// flush writes the stamps of both rounds, which is exactly right, because
// ApplyAccess adds hits and keeps the later access time.
func (w *Workers) FlushStamps() error {
	stamps := w.deps.Engine.Stamps()
	batch := stamps.Drain()
	if len(batch) == 0 {
		return nil
	}
	if err := w.deps.Index.ApplyAccess(batch); err != nil {
		stamps.Restore(batch)
		return fmt.Errorf("workers: access stamps: %w", err)
	}
	return nil
}
```

Create `internal/workers/stats.go`:

```go
package workers

import (
	"fmt"

	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/metrics"
)

// FlushStats adds what each repo counted since the last flush to the row of
// the hour it is flushed in, and to the all-time row (spec §9.2). The loop
// runs it every minute, and Close once more.
//
// The tallies are the one set of counters behind the metrics endpoint, the
// hourly rows and the dashboard, and they only grow; what is stored here is
// the difference between two snapshots. A flush that failed does not move
// the mark, so the next one writes the whole period and nothing is lost.
//
// A period that straddles an hour boundary is counted in the hour of the
// flush. With a flush every minute that misplaces at most a minute of
// traffic, and the alternative — asking each counter when it moved — costs a
// timestamp on the path of every request.
func (w *Workers) FlushStats() error {
	hour := index.HourOf(w.clock.Now())
	current := w.deps.Tallies.Snapshot()

	w.stats.mu.Lock()
	defer w.stats.mu.Unlock()
	deltas := make(map[string]index.Counters, len(current))
	for repo, counts := range current {
		d := index.Counters(counts)
		d.Sub(index.Counters(w.stats.last[repo]))
		if !d.IsZero() {
			deltas[repo] = d
		}
	}
	if len(deltas) == 0 {
		return nil
	}
	if err := w.deps.Index.AddStats(hour, deltas); err != nil {
		return fmt.Errorf("workers: statistics: %w", err)
	}
	w.stats.last = current
	return nil
}

// PruneStats deletes the hourly rows older than ninety days (spec §9.2); the
// all-time rows stay. The nightly cleanup run calls it, because it is the
// one worker that already runs once a day.
func (w *Workers) PruneStats() error {
	before := index.HourOf(w.clock.Now().Add(-statsRetention))
	if err := w.deps.Index.PruneStats(before); err != nil {
		return fmt.Errorf("workers: prune statistics: %w", err)
	}
	return nil
}

// The two count types are the same fields in the same order, which is what
// the conversions above rely on.
var _ = index.Counters(metrics.Counts{})
```

Create `internal/workers/aggregates.go`:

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
	// Bytes is every repo together.
	Bytes int64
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
	// Top is the ten most downloaded packages (spec §11.3).
	Top []index.NameHits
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

	prev := w.snap.Load()
	refreshTop := now.Sub(time.Unix(0, w.topAt.Load())) >= topPeriod
	topFailed := false
	for _, name := range order {
		f := RepoFigures{Repo: name, Configured: w.deps.Config.Repo(name) != nil}
		was := FiguresOf(prev, name)
		switch a, ok := figures[name]; {
		case ok:
			f.Bytes, f.Objects, f.Packages = a.Bytes, a.Objects, a.Packages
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
			f.Bytes, f.Objects, f.Packages = was.Bytes, was.Objects, was.Packages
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
		case ready:
			f.Top = was.Top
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

Create `internal/workers/diskwatch.go`:

```go
package workers

import (
	"context"
	"fmt"

	"github.com/jonhicks/kissmirror/internal/store"
)

// Disk is what one look at the filesystem saw.
type Disk struct {
	Usage store.Usage
	// Low says that free bytes or free inodes are under min_free. It is what
	// the engine's low-disk pass-through follows (spec §10).
	Low bool
	// Over says that the store holds more than max_size.
	Over bool
	// CleanupReason is why cleanup must run now, or "" when it need not.
	CleanupReason string
}

// CheckDisk compares the filesystem and the store against the limits of spec
// §10, sets or clears the engine's low-disk flag, and says whether cleanup
// must run. It runs every minute.
//
// Inodes count as much as bytes: a cache of many small files runs out of
// them while the free space still looks healthy, and a commit then fails
// with ENOSPC on a filesystem that is not full. min_free can be a size
// rather than a percentage, which says nothing about inodes, so the inode
// threshold is the same fraction of the inode table that min_free asks of
// the bytes. A filesystem with no fixed inode count reports zero for both
// and is judged on bytes alone.
//
// The flag is set as soon as either figure is under the threshold and
// cleared only once both are a whole percent of the filesystem above it. The
// engine itself sets the flag on ENOSPC and never clears it; without that
// margin a disk sitting exactly on the threshold would raise two events per
// minute for ever.
func (w *Workers) CheckDisk(ctx context.Context) (Disk, error) {
	usage, err := w.deps.Store.DiskUsage(ctx)
	if err != nil {
		return Disk{}, fmt.Errorf("workers: disk watch: %w", err)
	}
	d := Disk{Usage: usage}
	w.m.diskFree.Set(float64(usage.FreeBytes))

	needBytes := w.freeBytesWanted(usage)
	marginBytes := usage.TotalBytes / 100
	lowBytes := usage.FreeBytes < needBytes
	clearBytes := usage.FreeBytes >= needBytes+marginBytes

	lowInodes, clearInodes := false, true
	if usage.TotalInodes > 0 && usage.TotalBytes > 0 {
		needInodes := scale(needBytes, usage.TotalBytes, usage.TotalInodes)
		marginInodes := usage.TotalInodes / 100
		lowInodes = usage.FreeInodes < needInodes
		clearInodes = usage.FreeInodes >= needInodes+marginInodes
	}

	d.Low = lowBytes || lowInodes
	switch {
	case d.Low:
		w.deps.Engine.SetLowDisk(true)
	case clearBytes && clearInodes:
		w.deps.Engine.SetLowDisk(false)
	}

	// The store figures come from the index, so a rebuild that is still
	// running hides rule 2 for a while. That is the same wait cleanup makes,
	// and the disk half of the check works meanwhile.
	max := int64(w.deps.Config.Cleanup.MaxSize)
	if max > 0 && w.deps.Index.Ready() {
		total, err := w.deps.Index.TotalSize()
		if err != nil {
			return d, fmt.Errorf("workers: disk watch: %w", err)
		}
		d.Over = total > max
	}
	switch {
	case d.Over:
		d.CleanupReason = ReasonSize
	case d.Low:
		d.CleanupReason = ReasonDisk
	}
	return d, nil
}

// freeBytesWanted is min_free of the filesystem the store lives on.
func (w *Workers) freeBytesWanted(usage store.Usage) uint64 {
	return w.deps.Config.Cleanup.MinFree.Threshold(usage.TotalBytes)
}

// scale returns part/whole of total, in float64 so that a filesystem of many
// terabytes does not overflow the multiplication.
func scale(part, whole, total uint64) uint64 {
	if whole == 0 {
		return 0
	}
	return uint64(float64(part) / float64(whole) * float64(total))
}
```

Create `internal/workers/cleanup.go`:

```go
package workers

import (
	"context"
	"errors"
	"fmt"

	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/store"
)

// Why a cleanup pass ran. It is what the report and the log say; the metric
// labels carry the rule that deleted an object, not this.
const (
	ReasonNightly = "nightly"
	ReasonSize    = "size"
	ReasonDisk    = "disk"
	ReasonAdmin   = "admin"
)

// The three rules of spec §10, as `reason` of
// kissmirror_cleanup_deleted_objects_total and _bytes_total.
const (
	RuleUnused = "unused"
	RuleSize   = "size"
	RuleDisk   = "disk"
)

// cleanupBatch is how many rows a pass reads from the index at a time. The
// rows are read outside any cursor, because deleting under one keeps every
// write in the WAL until the cursor closes.
var cleanupBatch = 500

// ErrIndexNotReady says that the index does not describe the whole store
// yet, so a pass that evicts by what the index knows would delete the wrong
// objects — or, worse, find the store empty. The nightly loop waits and
// tries again; the admin API turns it into a 503.
var ErrIndexNotReady = errors.New("workers: the index does not describe the store yet")

// Report is what one cleanup pass did. The admin API marshals it as it
// stands, so the tags are part of that API's contract and are snake_case like
// everything else it answers.
type Report struct {
	// Reason is why the pass ran: nightly, size, disk or admin.
	Reason string `json:"reason"`
	// Deleted and Bytes are the totals; ByRule breaks them down by the rule
	// of spec §10 that deleted the object.
	Deleted int                   `json:"deleted"`
	Bytes   int64                 `json:"bytes"`
	ByRule  map[string]RuleReport `json:"by_rule,omitempty"`
	// Failed counts the objects that could not be deleted. The pass goes on
	// without them and the next one tries again.
	Failed int `json:"failed"`
	// DiskTarget says which shortage rule 3 was working against: "bytes",
	// "inodes" or "bytes and inodes". It is empty when rule 3 had nothing to
	// do. An inode-starved filesystem frees no measurable space, so a report
	// that said only "0 bytes" would read as a pass that did nothing.
	DiskTarget string `json:"disk_target,omitempty"`
}

// RuleReport is what one rule of spec §10 deleted.
type RuleReport struct {
	Deleted int   `json:"deleted"`
	Bytes   int64 `json:"bytes"`
}

// pass is what one cleanup pass carries through its three rules: the report,
// and the objects whose delete failed. A failed row comes back at the head of
// the next page the rule reads — the delete that would have removed it is the
// delete that failed — so without this set a rule warns about it again every
// round, and a round that could delete nothing else would not end.
type pass struct {
	rep    Report
	failed map[string]bool
}

func (r *Report) add(rule string, deleted int, bytes int64) {
	if deleted == 0 {
		return
	}
	r.Deleted += deleted
	r.Bytes += bytes
	if r.ByRule == nil {
		r.ByRule = map[string]RuleReport{}
	}
	c := r.ByRule[rule]
	c.Deleted += deleted
	c.Bytes += bytes
	r.ByRule[rule] = c
}

// RunCleanup applies the three rules of spec §10, in order: what has gone
// unused for too long, then the least recently used while the store is over
// max_size, then the least recently used while the disk is under min_free.
// It is what the nightly loop, the disk watch and `admin cleanup` all call.
//
// One pass at a time: two would read the same least recently used rows and
// race each other's deletes. Deleting goes through the engine, which takes
// the object's lock, so a delete never races a commit, and which removes the
// index row with the object — that is also how a row whose object is already
// gone leaves the index.
func (w *Workers) RunCleanup(ctx context.Context, reason string) (Report, error) {
	select {
	case w.cleanupSem <- struct{}{}:
		defer func() { <-w.cleanupSem }()
	case <-ctx.Done():
		return Report{Reason: reason}, ctx.Err()
	}
	if !w.deps.Index.Ready() {
		return Report{Reason: reason}, ErrIndexNotReady
	}
	// Rule 1 evicts by last_access, and up to ten seconds of stamps sit in
	// the engine's batch: without this an object served five seconds ago can
	// look ninety days idle and be deleted at the moment it came back into
	// use. One transaction, and a failure only means the pass runs on the
	// figures it already had.
	w.report("stamps", w.FlushStamps())
	p := &pass{rep: Report{Reason: reason}, failed: map[string]bool{}}
	for _, rule := range []func(context.Context, *pass) error{
		w.cleanUnused, w.cleanOverSize, w.cleanLowDisk,
	} {
		if err := rule(ctx, p); err != nil {
			return p.rep, err
		}
	}
	if p.rep.Deleted > 0 {
		w.log.Info("cleanup deleted objects", "reason", reason,
			"objects", p.rep.Deleted, "bytes", p.rep.Bytes, "failed", p.rep.Failed,
			"disk_target", p.rep.DiskTarget)
		w.event("info", "cleanup (%s) deleted %d objects, %d bytes", reason, p.rep.Deleted, p.rep.Bytes)
	}
	return p.rep, nil
}

// cleanUnused is rule 1: for every repo whose unused_days is not zero,
// delete the objects nobody has read since. The value is already resolved
// per repo (its own, else cleanup.unused_days); zero keeps for ever.
func (w *Workers) cleanUnused(ctx context.Context, p *pass) error {
	for _, repo := range w.deps.Config.Repos {
		if repo.UnusedDays <= 0 {
			continue
		}
		before := w.clock.Now().AddDate(0, 0, -repo.UnusedDays)
		for {
			rows, err := w.deps.Index.Unused(repo.Name, before, cleanupBatch)
			if err != nil {
				return fmt.Errorf("workers: cleanup: %w", err)
			}
			if len(rows) == 0 {
				break
			}
			deleted, bytes := 0, int64(0)
			for _, row := range rows {
				if err := ctx.Err(); err != nil {
					p.rep.add(RuleUnused, deleted, bytes)
					return err
				}
				if n, ok := w.delete(ctx, RuleUnused, row, p); ok {
					deleted, bytes = deleted+1, bytes+n
				}
			}
			p.rep.add(RuleUnused, deleted, bytes)
			// Nothing could go: the same page would come back for ever.
			if deleted == 0 || len(rows) < cleanupBatch {
				break
			}
		}
	}
	return nil
}

// cleanOverSize is rule 2: while the store is above max_size, delete the
// least recently used objects until it is at ninety per cent of it. The
// margin is what keeps the pass from running again on the next byte
// committed.
func (w *Workers) cleanOverSize(ctx context.Context, p *pass) error {
	max := int64(w.deps.Config.Cleanup.MaxSize)
	if max <= 0 {
		return nil
	}
	total, err := w.deps.Index.TotalSize()
	if err != nil {
		return fmt.Errorf("workers: cleanup: %w", err)
	}
	target := max / 10 * 9
	for total > target {
		rows, err := w.deps.Index.LRU(cleanupBatch)
		if err != nil {
			return fmt.Errorf("workers: cleanup: %w", err)
		}
		if len(rows) == 0 {
			return nil
		}
		deleted, bytes := 0, int64(0)
		for _, row := range rows {
			if total-bytes <= target {
				break
			}
			if err := ctx.Err(); err != nil {
				p.rep.add(RuleSize, deleted, bytes)
				return err
			}
			if n, ok := w.delete(ctx, RuleSize, row, p); ok {
				deleted, bytes = deleted+1, bytes+n
			}
		}
		p.rep.add(RuleSize, deleted, bytes)
		if deleted == 0 {
			return nil
		}
		total -= bytes
	}
	return nil
}

// cleanLowDisk is rule 3: while the filesystem is under min_free, delete the
// least recently used objects until it is back above min_free plus one per
// cent of the filesystem — the same margin the disk watch clears its flag
// on, so that one pass ends the low-disk state instead of leaving it on the
// edge.
//
// Inodes are a target of their own, beside the bytes, because the disk watch
// raises the flag on either (spec §10, CheckDisk): a cache of many small
// files runs out of inodes while the free space still looks healthy, and a
// rule that only ever freed bytes would leave such a filesystem latched into
// pass-through with a cleanup every minute that frees nothing. Every object
// deleted gives back two inodes, its own and its sidecar's. The pass stops
// when both targets are met — whichever is reached last.
//
// The filesystem is asked again after every batch, because it is the truth
// and because something else may be filling or freeing it at the same time.
// A store whose figures do not move with the deletions — another node's
// share of a network filesystem, a test double — stops the loop as soon as
// it has deleted what was missing, rather than emptying itself: the progress
// compared against the targets is what this pass deleted, not what the
// filesystem now reports.
func (w *Workers) cleanLowDisk(ctx context.Context, p *pass) error {
	// Two inodes per object: the object and its sidecar.
	const inodesPerObject = 2
	for {
		usage, err := w.deps.Store.DiskUsage(ctx)
		if err != nil {
			return fmt.Errorf("workers: cleanup: %w", err)
		}
		missingBytes := missing(usage.FreeBytes, w.freeBytesWanted(usage)+usage.TotalBytes/100)
		missingInodes := int64(0)
		if usage.TotalInodes > 0 && usage.TotalBytes > 0 {
			// The same fraction of the inode table that min_free asks of the
			// bytes, and the same one per cent margin: what CheckDisk judges on.
			wanted := scale(w.freeBytesWanted(usage), usage.TotalBytes, usage.TotalInodes)
			missingInodes = missing(usage.FreeInodes, wanted+usage.TotalInodes/100)
		}
		p.rep.noteDiskTarget(missingBytes, missingInodes)
		if missingBytes == 0 && missingInodes == 0 {
			return nil
		}
		rows, err := w.deps.Index.LRU(cleanupBatch)
		if err != nil {
			return fmt.Errorf("workers: cleanup: %w", err)
		}
		if len(rows) == 0 {
			return nil
		}
		deleted, bytes := 0, int64(0)
		enough := func() bool {
			return bytes >= missingBytes && int64(deleted)*inodesPerObject >= missingInodes
		}
		for _, row := range rows {
			if enough() {
				break
			}
			if err := ctx.Err(); err != nil {
				p.rep.add(RuleDisk, deleted, bytes)
				return err
			}
			if n, ok := w.delete(ctx, RuleDisk, row, p); ok {
				deleted, bytes = deleted+1, bytes+n
			}
		}
		p.rep.add(RuleDisk, deleted, bytes)
		if deleted == 0 || enough() {
			return nil
		}
	}
}

// missing is how far free is under want, and zero when it is not.
func missing(free, want uint64) int64 {
	if free >= want {
		return 0
	}
	return int64(want - free)
}

// noteDiskTarget records which of rule 3's two shortages a round found, so
// that a report of a pass that freed no measurable space still says what it
// was doing.
func (r *Report) noteDiskTarget(missingBytes, missingInodes int64) {
	switch {
	case missingBytes > 0 && missingInodes > 0:
		r.DiskTarget = "bytes and inodes"
	case missingBytes > 0:
		r.DiskTarget = "bytes"
	case missingInodes > 0:
		r.DiskTarget = "inodes"
	}
}

// delete removes one object and its row through the engine, and counts it.
// A delete that fails is counted, warned about once and skipped: a pass must
// make progress even when one object cannot go — a directory that vanished, a
// permission — and the row stays for the next pass to try again.
//
// Once per pass, not once per round: the row comes back at the head of the
// next page the rule reads, because the delete that would have removed it is
// the delete that failed. A pass over a large store with one undeletable
// object would otherwise warn about it every five hundred rows it frees, and
// a round of nothing but failures would never end its rule.
//
// The bytes counted are the row's, not the file's. A row whose object is
// already gone therefore counts bytes that were freed earlier; asking the
// store first would cost a stat and a sidecar read per deleted object to
// make a housekeeping counter a little more exact.
func (w *Workers) delete(ctx context.Context, rule string, row index.Row, p *pass) (int64, bool) {
	id := store.ID{Repo: row.Repo, Upstream: row.Upstream, Key: row.Key}
	if p.failed[id.String()] {
		return 0, false
	}
	if err := w.deps.Engine.Delete(ctx, id); err != nil {
		p.rep.Failed++
		p.failed[id.String()] = true
		w.log.Warn("cleanup could not delete an object", "id", id.String(), "err", err)
		return 0, false
	}
	w.m.deletedObjects.Inc(row.Repo, rule)
	if row.Size > 0 {
		w.m.deletedBytes.Add(uint64(row.Size), row.Repo, rule)
	}
	return row.Size, true
}
```

Create `internal/workers/reconcile.go`:

```go
package workers

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/store"
)

// The pacing of the walks (spec §9.3). Reconcile runs once a week on a
// machine that is serving: it must cost nothing anybody notices, so it
// pauses for a moment every hundred entries. Both are variables so that a
// test can make a pass finish at once.
var (
	pacePause = time.Millisecond
	paceEvery = 100
	// reconcileBatch is the page of index rows read at a time. Pages, not a
	// cursor: Each holds a read transaction open for its whole life, and the
	// deletes made under one would sit in the WAL until it closed.
	reconcileBatch = 500
)

// ReconcileReport is what one reconcile pass did.
type ReconcileReport struct {
	// Walked is the sidecars read, Added the rows written for objects the
	// index did not know.
	Walked, Added int
	// Scanned is the index rows examined, Removed the ones whose object is
	// gone.
	Scanned, Removed int
	// Orphans is the files removed, Skipped the ones left alone because they
	// had changed since they were reported, Unreadable the sidecars that
	// could not be parsed and were removed with the rest.
	Orphans, Skipped, Unreadable int
	// Undescribed is the pairs whose object is on disk but does not carry the
	// sidecar's stamp. Nothing is done about them here — `index restamp` is
	// what repairs them — but the operator hears about them once per pass.
	Undescribed int
	// Errors counts the failures the pass walked past.
	Errors int
}

// RunReconcile walks the store and the index against each other (spec §9.3):
// it adds a row for every complete object the index does not know, deletes
// every row whose object is gone, and removes the orphan files older than
// store.OrphanGrace. Younger orphans are left alone — they can be a commit
// in progress, here or, on a shared store, on another node.
//
// It runs weekly and paces itself, so it is not a rebuild: a rebuild is what
// fills an index that describes nothing, and this pass refuses to run before
// one has finished, because every row it would then find missing is a row
// the rebuild is about to write.
//
// A pass that finishes records the date, here rather than in the loop, so
// that a pass an operator triggered also defers the weekly one: the schedule
// belongs to the data directory, and the work is the same work. A pass that
// failed records nothing — the next tick tries again.
func (w *Workers) RunReconcile(ctx context.Context) (ReconcileReport, error) {
	var rep ReconcileReport
	if !w.deps.Index.Ready() {
		return rep, ErrIndexNotReady
	}
	if err := w.reconcileStore(ctx, &rep); err != nil {
		return rep, err
	}
	if err := w.reconcileIndex(ctx, &rep); err != nil {
		return rep, err
	}
	if err := w.removeOrphans(ctx, &rep); err != nil {
		return rep, err
	}
	w.reportReconcile(rep)
	w.markReconciled(w.clock.Now())
	return rep, nil
}

// markReconciled records when a pass finished, in this process and in the
// index, which is what carries the schedule across restarts.
func (w *Workers) markReconciled(at time.Time) {
	w.due.mu.Lock()
	w.due.reconcile = at
	w.due.mu.Unlock()
	w.report("reconcile", w.deps.Index.SetReconciledAt(at))
}

// reconcileStore walks meta/ and adds a row for every object the index does
// not hold. The access time of a new row is now, like a rebuild's, so that
// an object the index had forgotten is not evicted the same night.
//
// The upsert runs outside the object's key lock, so a cleanup or a purge that
// deletes the object between the sidecar read and the write leaves a row for
// an object that is gone. It lives for one pass: phase 2 of this same pass
// looks the object up again under the lock and removes the row.
func (w *Workers) reconcileStore(ctx context.Context, rep *ReconcileReport) error {
	now := w.clock.Now()
	err := w.deps.Store.Walk(ctx, func(m *store.Meta) error {
		rep.Walked++
		w.pace(ctx, rep.Walked)
		if _, ok, err := w.deps.Index.Get(m.Repo, m.Upstream, m.Key); err != nil {
			return err
		} else if ok {
			return nil
		}
		if err := w.deps.Index.Upsert(index.RowFromMeta(m, now)); err != nil {
			return err
		}
		rep.Added++
		return nil
	})
	if err != nil && ctx.Err() == nil {
		return fmt.Errorf("workers: reconcile: %w", err)
	}
	return ctx.Err()
}

// reconcileIndex pages through the rows and deletes the ones whose object is
// no longer in the store. It deletes through the engine, which looks again
// under the object's lock: a replace in progress can commit between a look
// here and a delete here, and the row of a live object would be lost until
// next week.
//
// An object that is there but does not carry its sidecar's stamp keeps its
// row: the engine answers "not gone" for it, so a whole store restored by a
// backup tool that rounds timestamps keeps its index while `index restamp`
// is run.
func (w *Workers) reconcileIndex(ctx context.Context, rep *ReconcileReport) error {
	var after index.Row
	for {
		rows, err := w.deps.Index.Page(after, reconcileBatch)
		if err != nil {
			return fmt.Errorf("workers: reconcile: %w", err)
		}
		if len(rows) == 0 {
			return nil
		}
		for _, row := range rows {
			if err := ctx.Err(); err != nil {
				return err
			}
			rep.Scanned++
			w.pace(ctx, rep.Scanned)
			id := store.ID{Repo: row.Repo, Upstream: row.Upstream, Key: row.Key}
			switch removed, err := w.deps.Engine.DeleteRowIfGone(ctx, id); {
			case err != nil:
				rep.Errors++
				w.log.Warn("reconcile could not remove the row of a missing object", "id", id.String(), "err", err)
			case removed:
				rep.Removed++
			}
		}
		after = rows[len(rows)-1]
	}
}

// removeOrphans removes the files that belong to no complete, described
// object and are older than the grace period. A file that was written again
// since it was reported is left alone: between the report and here a commit
// can have put a live object at that path.
func (w *Workers) removeOrphans(ctx context.Context, rep *ReconcileReport) error {
	notices, err := w.deps.Store.Orphans(ctx, store.OrphanGrace, func(o store.Orphan) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		rep.Scanned++
		w.pace(ctx, rep.Scanned)
		switch err := w.deps.Store.RemoveOrphan(ctx, o); {
		case errors.Is(err, store.ErrOrphanChanged):
			rep.Skipped++
			return nil
		case err != nil:
			rep.Errors++
			w.log.Warn("reconcile could not remove an orphan", "reason", o.Reason, "err", err)
			return nil
		}
		rep.Orphans++
		if o.Reason == store.ReasonUnreadable {
			rep.Unreadable++
		}
		return nil
	})
	rep.Undescribed = notices.Undescribed
	if err == nil || ctx.Err() != nil {
		return ctx.Err()
	}
	// Orphans returns this after the walk, counting the entries it could not
	// examine: they were left alone, which is the safe half of the failure,
	// but an operator must hear about a store it cannot read.
	rep.Errors++
	w.log.Warn("reconcile could not examine part of the store", "err", err)
	w.event("warn", "reconcile could not examine part of the store")
	return nil
}

// pace pauses for a moment every paceEvery entries, so that a weekly walk of
// a store with millions of files does not compete with what the machine is
// really for.
func (w *Workers) pace(ctx context.Context, n int) {
	if n%paceEvery == 0 {
		w.clock.Sleep(ctx, pacePause)
	}
}

// reportReconcile logs and announces what the pass changed. It is one event
// per pass, not one per file: the ring holds fifty, and a store that comes
// back from a bad backup would otherwise push everything else out of it.
func (w *Workers) reportReconcile(rep ReconcileReport) {
	// One line and one event, whatever the pass found: a store whose stamps
	// are all wrong is the case an operator must not miss, and it changes
	// nothing, so it would otherwise be silent.
	if rep.Undescribed > 0 {
		w.log.Warn("objects do not carry their sidecar's stamp and are neither served nor removed",
			"objects", rep.Undescribed)
		w.event("warn", "%d objects do not carry their sidecar's stamp: run kissmirror index restamp", rep.Undescribed)
	}
	if rep.Added+rep.Removed+rep.Orphans+rep.Errors == 0 {
		return
	}
	w.log.Info("reconcile finished", "walked", rep.Walked, "added", rep.Added, "scanned", rep.Scanned,
		"removed", rep.Removed, "orphans", rep.Orphans, "skipped", rep.Skipped,
		"unreadable", rep.Unreadable, "undescribed", rep.Undescribed, "errors", rep.Errors)
	level := "info"
	if rep.Unreadable > 0 || rep.Errors > 0 {
		level = "warn"
	}
	w.event(level, "reconcile added %d rows, removed %d rows and %d orphan files (%d unreadable sidecars)",
		rep.Added, rep.Removed, rep.Orphans, rep.Unreadable)
}
```

Create `internal/workers/rebuild.go`:

```go
package workers

import "context"

// RunRebuild fills the index from the store when it does not describe it
// (spec §9.3), one rebuild at a time. It reports whether this call was the
// one that ran; a call made while a rebuild is under way returns false at
// once rather than queueing a second walk of the store.
//
// The guard is the index holder's and not this worker's, which is the whole
// point: `serve` starts without the index when it cannot be opened, retries
// and fills it as soon as it opens (spec §11.1), all before the first tick
// here. A guard that only knew about this worker's own re-entry would let
// that background fill and this pass walk meta/ at the same time — on exactly
// the stores whose rebuild takes longer than a minute.
//
// A rebuild that failed leaves the index not ready and raises its own event
// there; nothing more is said here, because the loop calls again a minute
// later and an event a minute would empty the ring of everything else.
func (w *Workers) RunRebuild(ctx context.Context) bool {
	return w.deps.Index.Fill(ctx)
}
```

- [ ] **Step 4: Run the tests**

Run: `gofmt -l . ; go vet ./... && CGO_ENABLED=1 go test -race -count=5 ./internal/workers/`
Expected: `gofmt` prints nothing, `vet` is silent, PASS. The package takes about 20 s per run: it drives a real store, index and engine in a temp directory with a fake clock.

- [ ] **Step 5: Commit**

```bash
git add internal/workers
git commit -m "feat(workers): stamps, stats, aggregates, disk watch, cleanup, reconcile and rebuild"
```

---

### Task 3: Offline commands: index verify and restamp

`kissmirror index verify --data <dir>` walks `meta/` itself (through the store's root accessors, because `Walk` and `Orphans` hide exactly the fault it looks for) and reports every object whose modification time does not match its sidecar's `fetched_at` — the stamp check of §4.5 — and every sidecar without an object; it exits 1 when anything is left. `kissmirror index restamp --data <dir>` sets the modification time from the sidecar for every mismatch and never touches a size mismatch (only a fresh download repairs that). Both refuse to run while a `serve` holds the data directory's lock. The usage text names the backup tools that keep nanosecond times (`tar --format=posix`, `rsync -a`, `cp -a`). `index rebuild` stays as it was.

**Files:**
- Replace: `cmd/kissmirror/index_cmd.go`
- Test: `cmd/kissmirror/index_cmd_test.go` (replace)

**Interfaces:**
- Consumes: Task 1 (`MetaRoot`, `ObjectRoot`, `ObjectPath`, `ErrLocked`); `register`.
- Produces: the `index` command with `rebuild`, `verify` and `restamp` sub-commands.

- [ ] **Step 1: Write the failing tests**

Replace `cmd/kissmirror/index_cmd_test.go`:

```go
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/store"
)

func seedDataDir(t *testing.T, keys ...string) string {
	t.Helper()
	dir := t.TempDir()
	st, err := store.OpenFS(dir, store.FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for _, key := range keys {
		tmp, _ := st.TempFile()
		tmp.WriteString("abc")
		sum := sha256.Sum256([]byte("abc"))
		m := &store.Meta{
			Kind: store.KindRaw, URL: "https://up.example/" + key, Size: 3, SHA256: hex.EncodeToString(sum[:]),
			ContentType: "text/plain", FetchedAt: time.Now(), CheckedAt: time.Now(),
		}
		if err := st.Commit(context.Background(), store.ID{Repo: "tools", Upstream: "up", Key: key}, tmp, m); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// objectPath is where seedDataDir's objects live.
func objectPath(dir, key string) string {
	return filepath.Join(dir, "objects", "tools", "up", filepath.FromSlash(key))
}

func metaPath(dir, key string) string {
	return filepath.Join(dir, "meta", "tools", "up", filepath.FromSlash(key)) + ".json"
}

func TestIndexRebuild(t *testing.T) {
	dir := seedDataDir(t, "a", "b/c")
	// History must survive an offline rebuild.
	ix, err := index.Open(filepath.Join(dir, index.FileName))
	if err != nil {
		t.Fatal(err)
	}
	ix.AddStats(500, map[string]index.Counters{"tools": {Hits: 9}})
	ix.Close()

	code, out, errs := runCLI("index", "rebuild", "--data", dir, "--allow-case-insensitive-fs")
	if code != 0 || out != "indexed 2 objects\n" {
		t.Fatalf("code %d, out %q, stderr %q", code, out, errs)
	}
	ix, err = index.Open(filepath.Join(dir, index.FileName))
	if err != nil {
		t.Fatal(err)
	}
	defer ix.Close()
	if !ix.Ready() {
		t.Error("the rebuilt index must be ready when it is opened again")
	}
	if _, ok, _ := ix.Get("tools", "up", "b/c"); !ok {
		t.Error("b/c is not indexed")
	}
	if total, _ := ix.Totals("tools"); total.Hits != 9 {
		t.Errorf("the statistics were lost: %+v", total)
	}
}

func TestIndexRebuildReportsAReplacedIndex(t *testing.T) {
	dir := seedDataDir(t, "a")
	garbage := []byte("this is not a database, it is a sentence that is long enough to look like one")
	if err := os.WriteFile(filepath.Join(dir, index.FileName), garbage, 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, errs := runCLI("index", "rebuild", "--data", dir, "--allow-case-insensitive-fs")
	if code != 0 || out != "indexed 1 objects\n" || !strings.Contains(errs, "was replaced") {
		t.Fatalf("code %d, out %q, stderr %q", code, out, errs)
	}
}

func TestIndexRefusesARunningStore(t *testing.T) {
	dir := seedDataDir(t, "a")
	st, err := store.OpenFS(dir, store.FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	// All three commands touch what a running instance owns.
	for _, sub := range []string{"rebuild", "verify", "restamp"} {
		code, _, errs := runCLI("index", sub, "--data", dir, "--allow-case-insensitive-fs")
		if code != 1 || !strings.Contains(errs, "in use") {
			t.Errorf("index %s: code %d, stderr %q", sub, code, errs)
		}
	}
}

func TestIndexRefusesAnotherDirectory(t *testing.T) {
	for _, sub := range []string{"rebuild", "verify", "restamp"} {
		code, _, errs := runCLI("index", sub, "--data", t.TempDir())
		if code != 1 || !strings.Contains(errs, "not a KissMirror data directory") {
			t.Errorf("index %s: code %d, stderr %q", sub, code, errs)
		}
	}
}

func TestIndexUsage(t *testing.T) {
	for _, args := range [][]string{
		{"index"}, {"index", "frob"},
		{"index", "rebuild"}, {"index", "rebuild", "--data", "x", "extra"},
		{"index", "verify"}, {"index", "restamp"},
	} {
		if code, _, _ := runCLI(args...); code != 2 {
			t.Errorf("%v: code %d, want 2", args, code)
		}
	}
}

// breakStamp is what a restore by a backup tool that rounds timestamps does
// to every object it copies: the bytes are right, the modification time is
// not, and the store then serves nothing.
func breakStamp(t *testing.T, dir, key string) {
	t.Helper()
	rounded := time.Now().Add(-time.Hour).Truncate(time.Second)
	if err := os.Chtimes(objectPath(dir, key), rounded, rounded); err != nil {
		t.Fatal(err)
	}
}

func TestIndexVerifyFindsABrokenStamp(t *testing.T) {
	dir := seedDataDir(t, "a", "b/c")
	breakStamp(t, dir, "a")

	code, out, errs := runCLI("index", "verify", "--data", dir, "--allow-case-insensitive-fs")
	if code != 1 {
		t.Fatalf("code %d, want 1 when something is wrong; out %q, stderr %q", code, out, errs)
	}
	if !strings.Contains(out, "tools/up/a: the object does not carry its sidecar's modification time") {
		t.Errorf("out = %q", out)
	}
	if strings.Contains(out, "tools/up/b/c") {
		t.Errorf("the healthy object must not be reported: %q", out)
	}
	if !strings.Contains(out, "checked 2 sidecars: 1 with a wrong modification time") {
		t.Errorf("summary missing from %q", out)
	}
	for _, tool := range []string{"tar --format=posix", "rsync -a", "cp -a", "index restamp"} {
		if !strings.Contains(out, tool) {
			t.Errorf("the advice must name %s: %q", tool, out)
		}
	}
}

func TestIndexVerifyIsSilentOnAHealthyStore(t *testing.T) {
	dir := seedDataDir(t, "a", "b/c")
	code, out, errs := runCLI("index", "verify", "--data", dir, "--allow-case-insensitive-fs")
	if code != 0 {
		t.Fatalf("code %d, out %q, stderr %q", code, out, errs)
	}
	if out != "checked 2 sidecars: 0 with a wrong modification time, 0 of another size, 0 without an object\n" {
		t.Errorf("out = %q", out)
	}
}

func TestIndexVerifyReportsASidecarWithoutAnObject(t *testing.T) {
	dir := seedDataDir(t, "a")
	if err := os.Remove(objectPath(dir, "a")); err != nil {
		t.Fatal(err)
	}
	code, out, _ := runCLI("index", "verify", "--data", dir, "--allow-case-insensitive-fs")
	if code != 1 || !strings.Contains(out, "tools/up/a: the sidecar has no object") {
		t.Fatalf("code %d, out %q", code, out)
	}
}

func TestIndexVerifyReportsAnObjectOfAnotherSize(t *testing.T) {
	dir := seedDataDir(t, "a")
	if err := os.WriteFile(objectPath(dir, "a"), []byte("longer than three"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, _ := runCLI("index", "verify", "--data", dir, "--allow-case-insensitive-fs")
	if code != 1 || !strings.Contains(out, "another size") {
		t.Fatalf("code %d, out %q", code, out)
	}
	// A restamp must not paper over it: only a fresh download can.
	code, out, _ = runCLI("index", "restamp", "--data", dir, "--allow-case-insensitive-fs")
	if code != 1 || !strings.Contains(out, "repaired 0") {
		t.Fatalf("code %d, out %q", code, out)
	}
}

func TestIndexRestampRepairsTheStamps(t *testing.T) {
	dir := seedDataDir(t, "a", "b/c")
	breakStamp(t, dir, "a")
	breakStamp(t, dir, "b/c")

	code, out, errs := runCLI("index", "restamp", "--data", dir, "--allow-case-insensitive-fs")
	if code != 0 {
		t.Fatalf("code %d, out %q, stderr %q", code, out, errs)
	}
	if !strings.Contains(out, "repaired 2") {
		t.Errorf("out = %q", out)
	}
	// The store serves them again: Stat is the check the read path makes.
	st, err := store.OpenFS(dir, store.FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"a", "b/c"} {
		if _, err := st.Stat(context.Background(), store.ID{Repo: "tools", Upstream: "up", Key: key}); err != nil {
			t.Errorf("%s is still not served: %v", key, err)
		}
	}
	// The lock goes before the next command asks for it.
	st.Close()
	if code, _, _ := runCLI("index", "verify", "--data", dir, "--allow-case-insensitive-fs"); code != 0 {
		t.Errorf("verify after restamp: code %d, want 0", code)
	}
}

func TestIndexVerifyIgnoresASidecarItCannotRead(t *testing.T) {
	dir := seedDataDir(t, "a")
	if err := os.WriteFile(metaPath(dir, "junk"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	// An unreadable sidecar, or one from a later version, is reconcile's
	// business, not this command's: it says nothing about a stamp.
	code, out, _ := runCLI("index", "verify", "--data", dir, "--allow-case-insensitive-fs")
	if code != 0 || !strings.Contains(out, "checked 1 sidecars") {
		t.Fatalf("code %d, out %q", code, out)
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./cmd/kissmirror/`
Expected: FAIL: `TestIndexVerify…`/`TestIndexRestamp…` fail because the sub-commands do not exist (`unknown sub-command`).

- [ ] **Step 3: Write the implementation**

Replace `cmd/kissmirror/index_cmd.go`:

```go
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/store"
)

func init() {
	register("index", "rebuild, verify or restamp the index and the store offline", runIndex)
}

const indexUsage = `Usage: kissmirror index rebuild  --data dir [--allow-case-insensitive-fs]
       kissmirror index verify   --data dir [--allow-case-insensitive-fs]
       kissmirror index restamp  --data dir [--allow-case-insensitive-fs]

rebuild  empties the index and fills it again from the store.
verify   reports the objects whose modification time is not the one their
         sidecar records, and the sidecars whose object is missing.
restamp  sets the modification time of those objects from their sidecar.

An object is only served while it carries its sidecar's fetched_at as its
modification time (the stamp of spec §4.5), which is what makes a half-copied
file impossible to serve. A backup tool that rounds timestamps breaks that
stamp on every file it restores, and the whole cache then looks absent: every
object is fetched again. Nothing deletes it — a running instance counts such
pairs and says so — but until restamp runs, the copies take room and serve
nobody. Copy a data directory with a tool that keeps nanoseconds:
tar --format=posix, rsync -a, cp -a. When one did not, restamp repairs it.

All three take the data directory's lock, so none of them runs while a
kissmirror serve holds it.`

func runIndex(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, indexUsage)
		return 2
	}
	var run func(*store.FS, io.Writer, io.Writer) (int, error)
	switch args[0] {
	case "rebuild":
		run = rebuildIndex
	case "verify":
		run = func(st *store.FS, stdout, stderr io.Writer) (int, error) { return stampCheck(st, false, stdout) }
	case "restamp":
		run = func(st *store.FS, stdout, stderr io.Writer) (int, error) { return stampCheck(st, true, stdout) }
	default:
		fmt.Fprintln(stderr, indexUsage)
		return 2
	}
	fs := flag.NewFlagSet("index "+args[0], flag.ContinueOnError)
	fs.SetOutput(stderr)
	data := fs.String("data", "", "data directory")
	allow := fs.Bool("allow-case-insensitive-fs", false, "accept a case-insensitive filesystem (development only)")
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	if *data == "" || fs.NArg() != 0 {
		fmt.Fprintln(stderr, indexUsage)
		return 2
	}
	code, err := withStore(*data, *allow, stdout, stderr, run)
	if err != nil {
		fmt.Fprintln(stderr, "kissmirror:", err)
		return 1
	}
	return code
}

// withStore opens the data directory, which takes its lock: a serve that
// holds it makes every one of these commands refuse, because all three read
// or write files the running instance owns.
func withStore(dir string, allowCaseInsensitive bool, stdout, stderr io.Writer,
	run func(*store.FS, io.Writer, io.Writer) (int, error)) (int, error) {
	if _, err := os.Stat(filepath.Join(dir, "kissmirror.json")); err != nil {
		return 1, fmt.Errorf("%s is not a KissMirror data directory (no kissmirror.json)", dir)
	}
	st, err := store.OpenFS(dir, store.FSOptions{AllowCaseInsensitive: allowCaseInsensitive})
	if err != nil {
		return 1, err
	}
	defer st.Close()
	return run(st, stdout, stderr)
}

// rebuildIndex empties the objects table and fills it again from the store.
// The statistics are kept.
func rebuildIndex(st *store.FS, stdout, stderr io.Writer) (int, error) {
	ix, err := index.Open(filepath.Join(st.Root(), index.FileName))
	if err != nil {
		return 1, err
	}
	defer ix.Close()
	if err := ix.Replaced(); err != nil {
		fmt.Fprintf(stderr, "kissmirror: the index file could not be read and was replaced; its statistics are lost: %v\n", err)
	}
	if err := ix.Reset(); err != nil {
		return 1, err
	}
	n, err := ix.Rebuild(context.Background(), st, time.Now())
	if err != nil {
		return 1, err
	}
	fmt.Fprintf(stdout, "indexed %d objects\n", n)
	return 0, nil
}

// fault is one thing wrong with a pair of files.
type fault struct {
	id    store.ID
	kind  string // "stamp", "size" or "missing"
	fixed bool
	err   error
}

// stampCheck walks meta/ and compares every sidecar with its object. It does
// not go through store.Walk or store.Orphans: Walk skips a pair whose object
// does not carry the stamp, and Orphans leaves such a pair alone and only
// counts it. The whole point here is to name each such object, tell it apart
// from one that is really gone, and repair it.
//
// With repair set it also sets the modification times. It returns the exit
// code: 1 when anything is still wrong at the end.
func stampCheck(st *store.FS, repair bool, stdout io.Writer) (int, error) {
	root := st.MetaRoot()
	var faults []fault
	checked := 0
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".json") {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		m, err := store.DecodeMeta(b)
		if err != nil {
			// An unreadable sidecar, or one from a later version: neither is
			// a stamp fault, and neither is this command's business.
			return nil
		}
		checked++
		if f, ok := checkStamp(st, m, repair); ok {
			faults = append(faults, f)
		}
		return nil
	})
	if err != nil {
		return 1, fmt.Errorf("%s: %w", root, err)
	}
	return reportFaults(stdout, faults, checked, repair), nil
}

// checkStamp compares one object with its sidecar, and repairs the stamp
// when it is asked to. A size that does not match is never repaired: the
// bytes are not the ones the sidecar describes, and only a fresh download
// can fix that.
func checkStamp(st *store.FS, m *store.Meta, repair bool) (fault, bool) {
	path := st.ObjectPath(m.ID())
	fi, err := os.Lstat(path)
	switch {
	case err != nil && os.IsNotExist(err):
		return fault{id: m.ID(), kind: "missing"}, true
	case err != nil:
		return fault{id: m.ID(), kind: "missing", err: err}, true
	case !fi.Mode().IsRegular():
		return fault{id: m.ID(), kind: "missing"}, true
	case fi.Size() != m.Size:
		return fault{id: m.ID(), kind: "size"}, true
	case fi.ModTime().Equal(m.FetchedAt):
		return fault{}, false
	}
	f := fault{id: m.ID(), kind: "stamp"}
	if repair {
		if err := os.Chtimes(path, m.FetchedAt, m.FetchedAt); err != nil {
			f.err = err
		} else {
			f.fixed = true
		}
	}
	return f, true
}

// reportFaults prints one line per fault, then a summary, and returns the
// exit code. The lines are sorted, so that two runs over the same directory
// can be compared.
func reportFaults(stdout io.Writer, faults []fault, checked int, repair bool) int {
	sort.Slice(faults, func(i, j int) bool { return faults[i].id.String() < faults[j].id.String() })
	stamps, sizes, missing, fixed, failed := 0, 0, 0, 0, 0
	for _, f := range faults {
		switch {
		case f.err != nil:
			failed++
			fmt.Fprintf(stdout, "%s: %s: %v\n", f.id, f.kind, f.err)
		case f.kind == "stamp" && f.fixed:
			stamps, fixed = stamps+1, fixed+1
			fmt.Fprintf(stdout, "%s: modification time set from the sidecar\n", f.id)
		case f.kind == "stamp":
			stamps++
			fmt.Fprintf(stdout, "%s: the object does not carry its sidecar's modification time\n", f.id)
		case f.kind == "size":
			sizes++
			fmt.Fprintf(stdout, "%s: the object has another size than its sidecar says\n", f.id)
		default:
			missing++
			fmt.Fprintf(stdout, "%s: the sidecar has no object\n", f.id)
		}
	}
	fmt.Fprintf(stdout, "checked %d sidecars: %d with a wrong modification time, %d of another size, %d without an object\n",
		checked, stamps, sizes, missing)
	if repair {
		fmt.Fprintf(stdout, "repaired %d\n", fixed)
	}
	// Nothing is left to do only when every fault was a stamp and every
	// stamp was repaired.
	if failed > 0 || sizes > 0 || missing > 0 || stamps > fixed {
		if stamps > fixed && !repair {
			fmt.Fprintln(stdout, "run `kissmirror index restamp --data <dir>` to set the modification times from the sidecars")
			fmt.Fprintln(stdout, "and copy a data directory with tar --format=posix, rsync -a or cp -a, which keep them")
		}
		return 1
	}
	return 0
}
```

- [ ] **Step 4: Run the tests**

Run: `gofmt -l . ; go vet ./... && CGO_ENABLED=1 go test -race -count=1 ./cmd/kissmirror/`
Expected: `gofmt` prints nothing, `vet` is silent, PASS.

- [ ] **Step 5: Commit**

```bash
git add cmd/kissmirror/index_cmd.go cmd/kissmirror/index_cmd_test.go
git commit -m "feat(cmd): index verify and index restamp"
```

---

### Task 4: trusted_proxies in the configuration and the guides

`X-Forwarded-For`, `X-Forwarded-Host` and `X-Forwarded-Proto` are honoured only when the connection's remote address is in `trusted_proxies` (a list of CIDRs or bare addresses; empty by default, so nothing forwarded is trusted). The configuration parses and validates the list once (`Config.TrustsProxy(remote) bool`, IPv6 zones stripped); the guides take the predicate as a parameter (`HostFrom(r, trusted)`, `DataFor(r, repo, trusted)`), so an anonymous client cannot make a guide tell users to point pip at a host of its choosing.

**Files:**
- Replace: `internal/config/config.go`
- Replace: `internal/config/raw.go`
- Replace: `internal/config/resolve.go`
- Replace: `internal/config/show.go`
- Replace: `internal/config/defaults.yaml`
- Replace: `internal/guides/guides.go`
- Replace: `internal/guides/http.go`
- Test: `internal/config/trusted_test.go`
- Test: `internal/guides/http_test.go`
- Test: `internal/guides/text_test.go`

**Interfaces:**
- Consumes: Plan A's `config`, Plan C's `guides`.
- Produces: `config.Config.TrustedProxies []string`, `(*Config).TrustsProxy(remote string) bool`, `trusted_proxies: []` in `defaults.yaml` and `Show`; `guides.Trusted func(remote string) bool`, `HostFrom(r, trusted Trusted) string`, `DataFor(r, repo, trusted) Data` (`DataForHost` unchanged); `guides.Handler` takes the predicate through its `cfg`.

- [ ] **Step 1: Write the failing tests**

Create `internal/config/trusted_test.go`:

```go
package config

import (
	"strings"
	"testing"
)

// The default is to trust nobody: the public listener is anonymous, so a
// forwarding header from an untrusted peer decides nothing (spec §11.5).
func TestTrustedProxiesDefaultToNobody(t *testing.T) {
	cfg, err := Load(Options{Data: "/d"})
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.TrustedProxies) != 0 {
		t.Fatalf("trusted_proxies: %v", cfg.TrustedProxies)
	}
	for _, remote := range []string{"127.0.0.1", "10.0.0.1:5000", "::1"} {
		if cfg.TrustsProxy(remote) {
			t.Errorf("%q is trusted by default", remote)
		}
	}
}

func TestTrustsProxy(t *testing.T) {
	cfg, err := loadString(t, "data: /d\ntrusted_proxies: [10.0.0.0/8, \"192.168.1.7\", \"2001:db8::/32\", \"::1\"]\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		remote string
		want   bool
	}{
		{"10.1.2.3", true},
		{"10.1.2.3:4567", true},   // the port is not part of the address
		{"::ffff:10.1.2.3", true}, // a v4 address on a dual-stack listener
		{"11.0.0.1", false},
		{"192.168.1.7", true}, // a bare address is that host alone
		{"192.168.1.8", false},
		{"2001:db8::1", true},
		{"[2001:db8::1]:443", true},
		{"2001:db9::1", false},
		{"::1", true},
		{"a-unix-socket", false}, // not an address: trusted by nothing
		{"", false},
	} {
		if got := cfg.TrustsProxy(tc.remote); got != tc.want {
			t.Errorf("TrustsProxy(%q) = %v, want %v", tc.remote, got, tc.want)
		}
	}
}

// A link-local peer carries the interface it is on — "fe80::1%eth0" — and
// netip.Prefix.Contains is false for any address with a zone. The zone says
// which interface, not which address, so it goes before the match; without
// that a link-local proxy could never be trusted, however it was written.
func TestTrustsProxyIgnoresTheIPv6Zone(t *testing.T) {
	cfg, err := loadString(t, "data: /d\ntrusted_proxies: [\"fe80::/10\", \"fe80::1\"]\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, remote := range []string{"fe80::1%eth0", "[fe80::1%eth0]:8080", "fe80::2%en0", "fe80::1"} {
		if !cfg.TrustsProxy(remote) {
			t.Errorf("TrustsProxy(%q) = false", remote)
		}
	}
	if cfg.TrustsProxy("2001:db8::1%eth0") {
		t.Error("an address outside the prefix is trusted because of its zone")
	}
}

// A network written with host bits set means the network, not nothing.
func TestTrustedProxyPrefixIsMasked(t *testing.T) {
	cfg := &Config{}
	if err := cfg.SetTrustedProxies([]string{"10.0.0.7/8"}); err != nil {
		t.Fatal(err)
	}
	if !cfg.TrustsProxy("10.9.9.9") {
		t.Error("10.0.0.7/8 does not cover 10.9.9.9")
	}
}

// A malformed entry stops the process at load: it would otherwise silently
// change who is believed.
func TestTrustedProxiesAreValidated(t *testing.T) {
	_, err := loadString(t, "data: /d\ntrusted_proxies: [\"not an address\"]\n", nil)
	if err == nil || !strings.Contains(err.Error(), "trusted_proxies") {
		t.Fatalf("err %v", err)
	}
}

// Show writes the list, so that a reload of its output trusts the same
// networks.
func TestShowKeepsTrustedProxies(t *testing.T) {
	cfg, err := loadString(t, "data: /d\ntrusted_proxies: [10.0.0.0/8]\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	out := show(t, cfg)
	if !strings.Contains(out, "trusted_proxies:") || !strings.Contains(out, "10.0.0.0/8") {
		t.Fatalf("Show dropped trusted_proxies:\n%s", out)
	}
	again, err := loadString(t, out, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !again.TrustsProxy("10.1.1.1") {
		t.Error("the reloaded configuration trusts nobody")
	}
}
```

Replace `internal/guides/http_test.go`:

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
	// httptest.NewRequest connects from 192.0.2.1, so the rig trusts it: the
	// forwarding tests below are about a proxy the operator named.
	if err := cfg.SetTrustedProxies([]string{"192.0.2.1"}); err != nil {
		t.Fatal(err)
	}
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

// A trusted proxy can still pass a client's header on, so a value that is not
// a host[:port] is ignored and the guide keeps rendering the request's own
// Host. A junk header must never end up in a `trusted-host` line or in a
// command a user copies.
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

// Without trusted_proxies nobody is a proxy: an anonymous client cannot make
// an instance print somebody else's URLs in the snippets a whole organisation
// copies (spec §11.5, recorded for Plan D by Plan C).
func TestGuideIgnoresAForwardedHostFromAnUntrustedPeer(t *testing.T) {
	cfg := &config.Config{Repos: []*config.Repo{{Name: "pkgs", Format: config.FormatRaw}}}
	reg := New()
	reg.Add(config.FormatRaw, fakeTemplate{env: "curl", title: "curl", body: "# curl"})
	h := Handler(reg, cfg)
	w := get(t, h, Path+"pkgs/curl", "X-Forwarded-Host", "evil.example", "X-Forwarded-Proto", "https")
	if body := w.Body.String(); !strings.Contains(body, "index = http://example.com/pkgs") {
		t.Errorf("an untrusted peer's forwarding headers were believed:\n%s", body)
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

Replace `internal/guides/text_test.go`:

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

// HostFrom is what the guides put in every snippet, so a trusted reverse
// proxy in front of the instance must be able to change it — the scheme on
// its own as well as the host, which is the common TLS-terminating setup —
// and nobody else may.
func TestHostFrom(t *testing.T) {
	// Every case below connects from httptest's 192.0.2.1, which this
	// predicate is the operator naming as the proxy in front.
	trusted := Trusted(func(remote string) bool { return strings.HasPrefix(remote, "192.0.2.1:") })
	for _, tc := range []struct {
		name      string
		tls       bool
		host      string
		hdr       map[string]string
		untrusted bool
		want      string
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
		{
			name: "an untrusted peer decides nothing", host: "mirror.corp:8080",
			hdr:       map[string]string{"X-Forwarded-Proto": "https", "X-Forwarded-Host": "evil.example"},
			untrusted: true,
			want:      "http://mirror.corp:8080",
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
			who := trusted
			if tc.untrusted {
				who = nil // no trusted_proxies at all: the default
			}
			if got := HostFrom(r, who); got != tc.want {
				t.Errorf("HostFrom = %q, want %q", got, tc.want)
			}
		})
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./internal/config/ ./internal/guides/`
Expected: FAIL to build with `cfg.TrustsProxy undefined` and `too many arguments in call to HostFrom`.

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
}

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
	UnusedDays int         `yaml:"unused_days"`
	Deny       []string    `yaml:"deny,omitempty"`
	Upstreams  []*Upstream `yaml:"upstreams"`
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
}

type rawEgress struct {
	Proxy     string   `yaml:"proxy"`
	ProxyAuth *rawAuth `yaml:"proxy_auth"`
	NoProxy   []string `yaml:"no_proxy"`
	CAFile    string   `yaml:"ca_file"`
}

type rawPreset struct {
	Format       string    `yaml:"format"`
	URL          string    `yaml:"url"`
	FileHosts    []string  `yaml:"file_hosts"`
	TTL          *TTL      `yaml:"ttl"`
	NotFoundTTL  *Duration `yaml:"not_found_ttl"`
	MaxDownloads *int      `yaml:"max_downloads"`
}

type rawRepo struct {
	Format     string        `yaml:"format"`
	Enabled    *bool         `yaml:"enabled"`
	UnusedDays *int          `yaml:"unused_days"`
	Deny       []string      `yaml:"deny"`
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

// defaultTTL is the freshness of pages (pypi) or files (raw) when neither
// the upstream entry nor its preset sets one (spec §5.3).
var defaultTTL = map[string]TTL{
	FormatPyPI: {D: 30 * time.Second},
	FormatRaw:  {D: 24 * time.Hour},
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
	if rr.Format != FormatPyPI && rr.Format != FormatRaw {
		return nil, fmt.Errorf("%s: format must be %q or %q, not %q", where, FormatPyPI, FormatRaw, rr.Format)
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
	repo := &Repo{Name: name, Format: rr.Format, UnusedDays: unusedDays, Deny: rr.Deny}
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
	u := &Upstream{Preset: ru.Preset, Name: ru.Name, URL: ru.URL, Names: ru.Names, FileHosts: ru.FileHosts}
	ttl, notFound, maxDownloads := ru.TTL, ru.NotFoundTTL, ru.MaxDownloads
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
	if len(u.FileHosts) > 0 && format != FormatPyPI {
		return nil, fmt.Errorf("%s: file_hosts only applies to pypi repos", where)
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
	TrustedProxies []string   `yaml:"trusted_proxies"`
	Log            Log        `yaml:"log"`
	Egress         Egress     `yaml:"egress"`
	Cleanup        Cleanup    `yaml:"cleanup"`
	Repos          *yaml.Node `yaml:"repos"`
}

// Show writes the effective configuration as YAML. The output is a valid
// configuration file that stands on its own: every enabled repo is listed
// in full and builtin_repos is false, so loading it gives this same
// configuration whatever the built-in defaults of a later version. Secrets
// are never written: Auth keeps them in unexported fields, and the proxy URL
// cannot hold credentials.
func (c *Config) Show(w io.Writer) error {
	repos := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	for _, r := range c.Repos {
		var value yaml.Node
		if err := value.Encode(r); err != nil {
			return err
		}
		key := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: r.Name}
		repos.Content = append(repos.Content, key, &value)
	}
	doc := showDoc{
		Listen: c.Listen, AdminListen: c.AdminListen, Data: c.Data, TLS: c.TLS,
		Dashboard: c.Dashboard, ShutdownDrain: c.ShutdownDrain, BuiltinRepos: false,
		TrustedProxies: c.TrustedProxies,
		Log:            c.Log, Egress: c.Egress, Cleanup: c.Cleanup, Repos: repos,
	}
	enc := yaml.NewEncoder(w)
	enc.SetIndent(2)
	if err := enc.Encode(doc); err != nil {
		return err
	}
	return enc.Close()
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
builtin_repos: true
# Networks whose X-Forwarded-For and X-Forwarded-Host are believed. Empty
# trusts nobody: the listener is anonymous, so a header from an untrusted
# peer must never decide what the log or a guide says.
trusted_proxies: []
log: { level: info, format: json }
cleanup: { max_size: 0, unused_days: 90, min_free: 5%, at: "03:00" }

# Upstream presets: what the project tests against. A preset carries the URL
# and everything learned in testing. Names are frozen once released.
presets:
  pypi.org:
    format: pypi
    url: https://pypi.org/simple/
    file_hosts: [files.pythonhosted.org]
    ttl: 10m

# Built-in repos, enabled by default. Names are frozen once released, because
# they appear in client URLs.
repos:
  pypi:
    format: pypi
    upstreams:
      - preset: pypi.org
```

Replace `internal/guides/guides.go`:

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

// Trusted reports whether the connection's own address — the request's
// RemoteAddr, with or without its port — is a reverse proxy whose
// X-Forwarded-* headers may be believed. config.Config.TrustsProxy is the
// implementation the server and this package pass around; a nil Trusted
// trusts nobody, which is the default of spec §11.5.
type Trusted func(remote string) bool

// HostFrom is the instance as the client sees it: the request's Host, or
// what a reverse proxy in front says (X-Forwarded-Host, X-Forwarded-Proto).
//
// The headers decide only when the connection came from a trusted proxy
// (`trusted_proxies`). The listener is anonymous, so from anyone else they
// are a stranger's opinion about what URLs this instance should tell users
// to configure — a copy-and-paste redirection of a whole organisation's
// installers. What a trusted proxy sends is still checked against what the
// headers are allowed to hold, because a proxy can pass a client's header on.
func HostFrom(r *http.Request, trusted Trusted) string {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	host := r.Host
	if trusted != nil && trusted(r.RemoteAddr) {
		if p := strings.ToLower(strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Proto"), ",")[0])); p == "http" || p == "https" {
			scheme = p
		}
		if h := strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Host"), ",")[0]); forwardedHostRE.MatchString(h) {
			host = h
		}
	}
	return scheme + "://" + host
}

// DataFor is the Data of a repo for a request.
func DataFor(r *http.Request, repo *config.Repo, trusted Trusted) Data {
	return DataForHost(HostFrom(r, trusted), repo)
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

Replace `internal/guides/http.go`:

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
// (one guide), rendered for the host the client used. The configuration is
// also where the trusted proxies come from, so that a forwarded host reaches
// a guide only from a peer the operator named.
func Handler(reg *Registry, cfg *config.Config) http.Handler {
	trusted := Trusted(cfg.TrustsProxy)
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
			g, err := reg.Render(repo.Format, env, DataFor(r, repo, trusted))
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

- [ ] **Step 4: Run the tests**

Run: `gofmt -l . ; go vet ./... && CGO_ENABLED=1 go test -race -count=1 ./internal/config/ ./internal/guides/`
Expected: `gofmt` prints nothing, `vet` is silent, PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/config internal/config/config.go internal/config/defaults.yaml internal/config/raw.go internal/config/resolve.go internal/config/show.go internal/guides/guides.go internal/guides/http.go internal/guides/http_test.go internal/guides/text_test.go
git commit -m "feat(config,guides): trusted_proxies"
```

---

### Task 5: The admin API and its client

Spec §11.2 on the loopback listener: `GET /status` (the `/_status` document), `GET /objects?repo=&upstream=&glob=&limit=`, `GET /search?q=&limit=`, `POST /purge` (`{repo, glob|all, upstream}` — through the engine for a configured repo, straight through the store and the index for one that is no longer configured), `POST /invalidate` (`{repo, glob}`), `POST /cleanup` (a pass now; its report). JSON in and out; unknown fields refused; 503 with one text while the index is not ready unless `?walk=1` walks the store; every request carrying an `Origin`, a cross-site `Sec-Fetch-Site` or a `Host` that is not the listener's own (loopback, `localhost` or the configured `admin_listen`) is refused with 403, and every `POST` requires `Content-Type: application/json`, because loopback is a credential against the network, not against the operator's browser — neither a cross-site page nor a DNS-rebinding page that is same-origin to it. `/search?walk=1` filters inside the walk and stops at `limit`; a purge stops when the request's context is cancelled and reports what it deleted. `admin.Deps` names what the handler needs as small interfaces and closures (the dashboard's status handler, the cleanup pass), so the package depends on neither the workers nor the dashboard. The `Client` is what the CLI uses: one method per call, `Error.NotReady()` for the 503.

**Files:**
- Create: `internal/admin/api.go`
- Create: `internal/admin/client.go`
- Test: `internal/admin/harness_test.go`
- Test: `internal/admin/api_test.go`
- Test: `internal/admin/client_test.go`

**Interfaces:**
- Consumes: Task 1 (`Late.List/Search`, `DeleteRowIfGone`), `cache.Engine.Delete/Invalidate`, `store.Store.Walk`.
- Produces: `admin.Deps{Config, Store, Index, Engine, Status http.Handler, Cleanup CleanupFunc, Logger}`, `Handler(d Deps) http.Handler`, `ErrIndexNotReady`, `Object`, `ObjectsResult`, `PurgeRequest`, `PurgeResult`, `InvalidateRequest`, `InvalidateResult`, `CleanupResult`; `New(base string) *Client`, `URLFor(base) string`, `DefaultTimeout`, `(*Client).Status(ctx) (json.RawMessage, error)`, `Objects(ctx, ObjectsQuery)`, `Search(ctx, text, limit, walk)`, `Purge(ctx, PurgeRequest, walk)`, `Invalidate(ctx, InvalidateRequest, walk)`, `Cleanup(ctx)`, `*Error{Status, Message, Deleted, Bytes}` with `NotReady()` (a purge that failed part-way reports what it deleted).

- [ ] **Step 1: Write the failing tests**

Create `internal/admin/harness_test.go`:

```go
package admin

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/metrics"
	"github.com/jonhicks/kissmirror/internal/store"
)

var ctx = context.Background()

// rig is a whole instance's administrative half: a real store on a temporary
// directory, a real index over it, and the real engine — so that a purge
// here takes the same locks and writes the same rows as one in production.
type rig struct {
	t   *testing.T
	st  *store.FS
	ix  *index.Index
	eng *cache.Engine
	h   http.Handler
	dep Deps
}

func newRig(t *testing.T, build ...func(*Deps)) *rig {
	t.Helper()
	dir := t.TempDir()
	st, err := store.OpenFS(dir, store.FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })

	ix, err := index.Open(filepath.Join(dir, index.FileName))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ix.Close() })
	// A fresh index does not describe the store until it has been filled
	// once; over an empty store that is what marks it ready, and it is what a
	// running instance has done long before an operator reaches the API.
	if _, err := ix.Rebuild(ctx, st, time.Now()); err != nil {
		t.Fatal(err)
	}

	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "upstream")
	}))
	t.Cleanup(up.Close)

	cfg := &config.Config{Repos: []*config.Repo{{
		Name: "tools", Format: config.FormatRaw, Upstreams: []*config.Upstream{{
			Name: "up", URL: up.URL + "/", TTL: config.TTL{D: time.Hour},
			NotFoundTTL: config.Duration(time.Minute), MaxDownloads: 4,
		}},
	}}}
	eng, err := cache.New(cache.Options{
		Config: cfg, Store: st, Index: ix, Registry: metrics.NewRegistry(),
		Tallies: metrics.NewTallies(), Events: metrics.NewEvents(),
		Logger: slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(eng.Close)

	g := &rig{t: t, st: st, ix: ix, eng: eng}
	g.dep = Deps{Config: cfg, Store: st, Index: ix, Engine: eng}
	for _, fn := range build {
		fn(&g.dep)
	}
	g.h = Handler(g.dep)
	return g
}

// put commits an object and indexes it, the way a fill does.
func (g *rig) put(id store.ID, kind store.Kind, name, body string) {
	g.t.Helper()
	tmp, err := g.st.TempFile()
	if err != nil {
		g.t.Fatal(err)
	}
	tmp.WriteString(body)
	sum := sha256.Sum256([]byte(body))
	m := &store.Meta{
		Kind: kind, Name: name, URL: "https://up.example/" + id.Key, Size: int64(len(body)),
		SHA256: hex.EncodeToString(sum[:]), ContentType: "application/octet-stream",
		FetchedAt: time.Now(), CheckedAt: time.Now(),
	}
	if err := g.st.Commit(ctx, id, tmp, m); err != nil {
		g.t.Fatal(err)
	}
	if err := g.ix.Upsert(index.RowFromMeta(m, time.Now())); err != nil {
		g.t.Fatal(err)
	}
}

// exists reports whether the object is still in the store.
func (g *rig) exists(id store.ID) bool {
	_, err := g.st.Stat(ctx, id)
	return err == nil
}

// indexed reports whether the index still has the row.
func (g *rig) indexed(id store.ID) bool {
	_, ok, err := g.ix.Get(id.Repo, id.Upstream, id.Key)
	if err != nil {
		g.t.Fatal(err)
	}
	return ok
}

// adminHost is the Host `curl` and admin.Client send: the listener's own
// loopback address. httptest.NewRequest says "example.com", which the API
// refuses — a page whose name was re-resolved to 127.0.0.1 would otherwise
// pass every other check.
const adminHost = "127.0.0.1:8081"

// request builds a request the way a program makes one.
func request(method, path string, body io.Reader) *http.Request {
	r := httptest.NewRequest(method, path, body)
	r.Host = adminHost
	return r
}

// call performs one request against the API and returns the recorder.
func (g *rig) call(method, path string, body any) *httptest.ResponseRecorder {
	g.t.Helper()
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			g.t.Fatal(err)
		}
		reader = bytes.NewReader(b)
	}
	r := request(method, path, reader)
	if method == http.MethodPost {
		// What the client sends on every POST, body or no body: the API
		// refuses anything else, because a type a browser may send without a
		// preflight is a type a page in the operator's tab could have sent.
		r.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	g.h.ServeHTTP(w, r)
	return w
}

// decode reads a successful answer, failing the test on any other status.
func (g *rig) decode(w *httptest.ResponseRecorder, out any) {
	g.t.Helper()
	if w.Code != http.StatusOK {
		g.t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	if err := json.Unmarshal(w.Body.Bytes(), out); err != nil {
		g.t.Fatalf("the answer is not JSON: %v\n%s", err, w.Body.String())
	}
}

// errorOf reads the message of a failed answer, failing the test when the
// status is not the expected one.
func (g *rig) errorOf(w *httptest.ResponseRecorder, want int) string {
	g.t.Helper()
	if w.Code != want {
		g.t.Fatalf("status %d, want %d: %s", w.Code, want, w.Body.String())
	}
	var doc errorDoc
	if err := json.Unmarshal(w.Body.Bytes(), &doc); err != nil {
		g.t.Fatalf("the failure is not JSON: %v\n%s", err, w.Body.String())
	}
	return doc.Error
}

// notReadyIndex is an index that is open but does not describe the store: a
// rebuild in progress (spec §11.1).
type notReadyIndex struct{ Index }

func (notReadyIndex) Ready() bool { return false }
```

Create `internal/admin/api_test.go`:

```go
package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/store"
)

// seed fills the rig with two repos: one configured, one that was removed
// from the configuration and whose objects are still on disk.
func seed(g *rig) {
	g.put(store.ID{Repo: "tools", Upstream: "up", Key: "dist/a-1.0.tgz"}, store.KindRaw, "", "aaaa")
	g.put(store.ID{Repo: "tools", Upstream: "up", Key: "dist/a-2.0.tgz"}, store.KindRaw, "", "bbbbb")
	g.put(store.ID{Repo: "tools", Upstream: "up", Key: "notes/readme.txt"}, store.KindRaw, "", "c")
	g.put(store.ID{Repo: "tools", Upstream: "other", Key: "dist/a-1.0.tgz"}, store.KindRaw, "", "dd")
	g.put(store.ID{Repo: "gone", Upstream: "old", Key: "files/pkg/pkg-1.0.whl"}, store.KindFile, "pkg", "eeeeee")
}

func TestObjects(t *testing.T) {
	g := newRig(t)
	seed(g)

	var res ObjectsResult
	g.decode(g.call(http.MethodGet, PathObjects+"?repo=tools", nil), &res)
	if res.Source != "index" || res.Count != 4 {
		t.Fatalf("%+v", res)
	}
	// A glob narrows by key, an upstream by upstream.
	g.decode(g.call(http.MethodGet, PathObjects+"?repo=tools&glob=dist/*", nil), &res)
	if res.Count != 3 {
		t.Errorf("glob: %d objects", res.Count)
	}
	g.decode(g.call(http.MethodGet, PathObjects+"?repo=tools&glob=dist/*&upstream=up", nil), &res)
	if res.Count != 2 {
		t.Errorf("glob and upstream: %d objects", res.Count)
	}
	g.decode(g.call(http.MethodGet, PathObjects+"?repo=tools&limit=1", nil), &res)
	if res.Count != 1 {
		t.Errorf("limit: %d objects", res.Count)
	}
	// The rows carry what `admin ls` prints.
	g.decode(g.call(http.MethodGet, PathObjects+"?repo=gone", nil), &res)
	o := res.Objects[0]
	if o.Key != "files/pkg/pkg-1.0.whl" || o.Name != "pkg" || o.Size != 6 || len(o.SHA256) != 64 || o.LastAccess == nil {
		t.Errorf("%+v", o)
	}
}

func TestObjectsWantsARepo(t *testing.T) {
	g := newRig(t)
	if msg := g.errorOf(g.call(http.MethodGet, PathObjects, nil), http.StatusBadRequest); !strings.Contains(msg, "repo") {
		t.Fatalf("%q", msg)
	}
	if msg := g.errorOf(g.call(http.MethodGet, PathObjects+"?repo=tools&limit=-2", nil), http.StatusBadRequest); !strings.Contains(msg, "limit") {
		t.Fatalf("%q", msg)
	}
}

func TestSearch(t *testing.T) {
	g := newRig(t)
	seed(g)
	var res ObjectsResult
	g.decode(g.call(http.MethodGet, PathSearch+"?q=readme", nil), &res)
	if res.Count != 1 || res.Objects[0].Key != "notes/readme.txt" {
		t.Fatalf("%+v", res)
	}
	// A package name is searched as well as a key.
	g.decode(g.call(http.MethodGet, PathSearch+"?q=PKG", nil), &res)
	if res.Count != 1 || res.Objects[0].Repo != "gone" {
		t.Fatalf("%+v", res)
	}
	if msg := g.errorOf(g.call(http.MethodGet, PathSearch, nil), http.StatusBadRequest); !strings.Contains(msg, "q") {
		t.Fatalf("%q", msg)
	}
}

// Purge deletes the object, its sidecar and its row (spec §11.2).
func TestPurgeGlob(t *testing.T) {
	g := newRig(t)
	seed(g)
	kept := store.ID{Repo: "tools", Upstream: "up", Key: "notes/readme.txt"}
	gone := store.ID{Repo: "tools", Upstream: "up", Key: "dist/a-1.0.tgz"}

	var res PurgeResult
	g.decode(g.call(http.MethodPost, PathPurge, PurgeRequest{Repo: "tools", Glob: "dist/*", Upstream: "up"}), &res)
	if res.Deleted != 2 || res.Bytes != 9 || !res.Configured || res.Source != "index" {
		t.Fatalf("%+v", res)
	}
	if g.exists(gone) || g.indexed(gone) {
		t.Error("the object or its row survived the purge")
	}
	if !g.exists(kept) || !g.indexed(kept) {
		t.Error("the purge took an object the glob did not name")
	}
	// The other upstream's copy of the same key is untouched.
	if !g.exists(store.ID{Repo: "tools", Upstream: "other", Key: "dist/a-1.0.tgz"}) {
		t.Error("the purge crossed upstreams")
	}
}

func TestPurgeAll(t *testing.T) {
	g := newRig(t)
	seed(g)
	var res PurgeResult
	g.decode(g.call(http.MethodPost, PathPurge, PurgeRequest{Repo: "tools", All: true}), &res)
	if res.Deleted != 4 {
		t.Fatalf("%+v", res)
	}
	var left ObjectsResult
	g.decode(g.call(http.MethodGet, PathObjects+"?repo=tools", nil), &left)
	if left.Count != 0 {
		t.Errorf("%d objects left", left.Count)
	}
}

// "Everything" is spelled out: a purge with neither a glob nor `all` must
// fail rather than empty a repo.
func TestPurgeRefusesAnAmbiguousRequest(t *testing.T) {
	g := newRig(t)
	seed(g)
	for _, tc := range []struct {
		req  PurgeRequest
		want string
	}{
		{PurgeRequest{}, "repo"},
		{PurgeRequest{Repo: "tools"}, "glob"},
		{PurgeRequest{Repo: "tools", All: true, Glob: "x"}, "not both"},
	} {
		if msg := g.errorOf(g.call(http.MethodPost, PathPurge, tc.req), http.StatusBadRequest); !strings.Contains(msg, tc.want) {
			t.Errorf("%+v: %q", tc.req, msg)
		}
	}
	// A body whose field was misspelled must fail, not purge the whole repo.
	w := g.call(http.MethodPost, PathPurge, map[string]any{"repo": "tools", "pattern": "dist/*"})
	if msg := g.errorOf(w, http.StatusBadRequest); !strings.Contains(msg, "pattern") {
		t.Errorf("%q", msg)
	}
}

// A repo that is no longer configured has no engine: its objects go through
// the store and the index directly (spec §11.2).
func TestPurgeOfARepoThatIsNoLongerConfigured(t *testing.T) {
	g := newRig(t)
	seed(g)
	id := store.ID{Repo: "gone", Upstream: "old", Key: "files/pkg/pkg-1.0.whl"}

	var res PurgeResult
	g.decode(g.call(http.MethodPost, PathPurge, PurgeRequest{Repo: "gone", All: true}), &res)
	if res.Deleted != 1 || res.Configured {
		t.Fatalf("%+v", res)
	}
	if g.exists(id) || g.indexed(id) {
		t.Error("the object of an unconfigured repo survived")
	}
}

// Invalidate keeps the bytes and zeroes checked_at, so that the next request
// revalidates and an outage still serves the stale copy (spec §11.2).
func TestInvalidate(t *testing.T) {
	g := newRig(t)
	seed(g)
	id := store.ID{Repo: "tools", Upstream: "up", Key: "dist/a-1.0.tgz"}

	var res InvalidateResult
	g.decode(g.call(http.MethodPost, PathInvalidate, InvalidateRequest{Repo: "tools", Glob: "dist/*"}), &res)
	if res.Invalidated != 3 {
		t.Fatalf("%+v", res)
	}
	m, err := g.st.Stat(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if !m.CheckedAt.IsZero() {
		t.Errorf("checked_at is %v, want the zero time", m.CheckedAt)
	}
	if m.Size != 4 || !g.exists(id) {
		t.Error("invalidate lost the bytes")
	}
}

// Only the engine can invalidate, and it knows configured repos alone.
func TestInvalidateRefusesAnUnconfiguredRepo(t *testing.T) {
	g := newRig(t)
	seed(g)
	msg := g.errorOf(g.call(http.MethodPost, PathInvalidate, InvalidateRequest{Repo: "gone"}), http.StatusBadRequest)
	if !strings.Contains(msg, "not configured") || !strings.Contains(msg, "purge") {
		t.Fatalf("%q", msg)
	}
}

// While the index is being rebuilt it does not describe the store: a purge
// run against it would delete a fraction of what was asked for and report
// success (ruling 2).
func TestPurgeRefusesWhileTheIndexIsRebuilding(t *testing.T) {
	g := newRig(t, func(d *Deps) { d.Index = notReadyIndex{d.Index} })
	seed(g)
	for _, path := range []string{PathObjects + "?repo=tools", PathSearch + "?q=a"} {
		msg := g.errorOf(g.call(http.MethodGet, path, nil), http.StatusServiceUnavailable)
		if !strings.Contains(msg, "walk=1") {
			t.Errorf("%s: %q", path, msg)
		}
	}
	msg := g.errorOf(g.call(http.MethodPost, PathPurge, PurgeRequest{Repo: "tools", All: true}), http.StatusServiceUnavailable)
	if !strings.Contains(msg, "rebuilt") {
		t.Errorf("%q", msg)
	}
	if !g.exists(store.ID{Repo: "tools", Upstream: "up", Key: "dist/a-1.0.tgz"}) {
		t.Error("a refused purge deleted something")
	}
}

// ?walk=1 is the honest, slow answer for an operator who cannot wait: the
// store itself, which is the truth the index is a cache of.
func TestWalkFallback(t *testing.T) {
	g := newRig(t, func(d *Deps) { d.Index = notReadyIndex{d.Index} })
	seed(g)

	var res ObjectsResult
	g.decode(g.call(http.MethodGet, PathObjects+"?repo=tools&walk=1", nil), &res)
	if res.Source != "store" || res.Count != 4 {
		t.Fatalf("%+v", res)
	}
	// A walk knows nothing about accesses: the field is absent rather than
	// wrong.
	if res.Objects[0].LastAccess != nil {
		t.Errorf("a walk reported a last access: %+v", res.Objects[0])
	}
	g.decode(g.call(http.MethodGet, PathSearch+"?q=readme&walk=1", nil), &res)
	if res.Source != "store" || res.Count != 1 {
		t.Errorf("search: %+v", res)
	}
	var purge PurgeResult
	g.decode(g.call(http.MethodPost, PathPurge+"?walk=1", PurgeRequest{Repo: "tools", Glob: "dist/*"}), &purge)
	if purge.Source != "store" || purge.Deleted != 3 {
		t.Fatalf("%+v", purge)
	}
	if g.exists(store.ID{Repo: "tools", Upstream: "up", Key: "dist/a-1.0.tgz"}) {
		t.Error("the walked purge deleted nothing")
	}
}

func TestCleanup(t *testing.T) {
	type report struct {
		Objects int    `json:"objects"`
		Reason  string `json:"reason"`
	}
	var asked string
	g := newRig(t, func(d *Deps) {
		d.Cleanup = func(_ context.Context, reason string) (any, error) {
			asked = reason
			return report{Objects: 3, Reason: reason}, nil
		}
	})
	var res CleanupResult
	g.decode(g.call(http.MethodPost, PathCleanup, nil), &res)
	var got report
	if err := json.Unmarshal(res.Cleanup, &got); err != nil {
		t.Fatal(err)
	}
	if got.Objects != 3 || asked != "admin" {
		t.Fatalf("report %+v, reason %q", got, asked)
	}
}

func TestCleanupFailure(t *testing.T) {
	g := newRig(t, func(d *Deps) {
		d.Cleanup = func(context.Context, string) (any, error) { return nil, errors.New("the store is read-only") }
	})
	if msg := g.errorOf(g.call(http.MethodPost, PathCleanup, nil), http.StatusInternalServerError); !strings.Contains(msg, "read-only") {
		t.Fatalf("%q", msg)
	}
}

// An instance that runs no cleanup — a test rig, a half-started process —
// says so rather than pretending it ran one.
func TestCleanupWithoutAWorker(t *testing.T) {
	g := newRig(t)
	if msg := g.errorOf(g.call(http.MethodPost, PathCleanup, nil), http.StatusServiceUnavailable); !strings.Contains(msg, "cleanup") {
		t.Fatalf("%q", msg)
	}
}

// /status is the dashboard's own handler, so that the two documents can never
// drift apart.
func TestStatusIsTheDashboardsDocument(t *testing.T) {
	g := newRig(t, func(d *Deps) {
		d.Status = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"v":1,"version":"test"}`))
		})
	})
	w := g.call(http.MethodGet, PathStatus, nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"v":1`) {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
}

func TestStatusWithoutADashboard(t *testing.T) {
	g := newRig(t)
	if msg := g.errorOf(g.call(http.MethodGet, PathStatus, nil), http.StatusServiceUnavailable); msg == "" {
		t.Fatal("no message")
	}
}

// Every answer is JSON, an unknown path and a wrong method included: the
// client parses whatever comes back.
func TestEveryFailureIsJSON(t *testing.T) {
	g := newRig(t)
	for _, tc := range []struct {
		method, path string
		want         int
	}{
		{http.MethodGet, "/nope", http.StatusNotFound},
		{http.MethodPost, PathObjects, http.StatusMethodNotAllowed},
		{http.MethodGet, PathPurge, http.StatusMethodNotAllowed},
	} {
		w := g.call(tc.method, tc.path, nil)
		if msg := g.errorOf(w, tc.want); msg == "" {
			t.Errorf("%s %s: no message", tc.method, tc.path)
		}
		if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
			t.Errorf("%s %s: content type %q", tc.method, tc.path, ct)
		}
	}
}

// A cleanup pass run against an index that does not describe the store would
// evict by whatever it happens to hold. The operator must see the 503 that
// says "retry", and the same sentence as every other endpoint, not a 500.
func TestCleanupRefusesWhileTheIndexIsRebuilding(t *testing.T) {
	ran := false
	g := newRig(t, func(d *Deps) {
		d.Index = notReadyIndex{d.Index}
		d.Cleanup = func(context.Context, string) (any, error) {
			ran = true
			return nil, nil
		}
	})
	msg := g.errorOf(g.call(http.MethodPost, PathCleanup, nil), http.StatusServiceUnavailable)
	if !strings.Contains(msg, "rebuilt") {
		t.Errorf("%q", msg)
	}
	if ran {
		t.Error("the pass ran against an index that does not describe the store")
	}
}

// TestAPostFromAPageIsRefused: loopback is the credential against the
// network, not against a page the operator has open. A cross-origin fetch to
// 127.0.0.1 with a simple content type is sent without a preflight and would
// otherwise be executed.
func TestAPostFromAPageIsRefused(t *testing.T) {
	for _, path := range []string{PathPurge, PathInvalidate, PathCleanup} {
		g := newRig(t, func(d *Deps) {
			d.Cleanup = func(context.Context, string) (any, error) { return struct{}{}, nil }
		})
		seed(g)
		body := bytes.NewReader([]byte(`{"repo":"tools","all":true}`))

		// text/plain is what a fetch() with no headers sends.
		r := request(http.MethodPost, path, body)
		r.Header.Set("Content-Type", "text/plain;charset=UTF-8")
		w := httptest.NewRecorder()
		g.h.ServeHTTP(w, r)
		if w.Code != http.StatusUnsupportedMediaType {
			t.Errorf("%s with text/plain: status %d, want 415: %s", path, w.Code, w.Body.String())
		}

		// A browser also says where the page came from.
		r = request(http.MethodPost, path, body)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Sec-Fetch-Site", "cross-site")
		w = httptest.NewRecorder()
		g.h.ServeHTTP(w, r)
		if w.Code != http.StatusForbidden {
			t.Errorf("%s from a cross-site page: status %d, want 403: %s", path, w.Code, w.Body.String())
		}

		r = request(http.MethodPost, path, body)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", "https://example.invalid")
		w = httptest.NewRecorder()
		g.h.ServeHTTP(w, r)
		if w.Code != http.StatusForbidden {
			t.Errorf("%s with an Origin: status %d, want 403: %s", path, w.Code, w.Body.String())
		}

		if !g.exists(store.ID{Repo: "tools", Upstream: "up", Key: "dist/a-1.0.tgz"}) {
			t.Fatalf("%s: a refused request deleted something", path)
		}
	}
}

// A charset on the content type is still JSON: the client sends the bare
// type, but a script in front of it may not.
func TestAPostWithACharsetIsAccepted(t *testing.T) {
	g := newRig(t, func(d *Deps) {
		d.Cleanup = func(context.Context, string) (any, error) { return struct{}{}, nil }
	})
	r := request(http.MethodPost, PathCleanup, nil)
	r.Header.Set("Content-Type", "application/json; charset=utf-8")
	w := httptest.NewRecorder()
	g.h.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
}

// TestAGetFromAPageIsRefused: /objects?walk=1 and /search?walk=1 change
// nothing and read every sidecar in the store, so the guard covers the GETs
// too. A page cannot read the answer; it does not have to in order to cost
// the instance the walk.
func TestAGetFromAPageIsRefused(t *testing.T) {
	g := newRig(t)
	seed(g)
	for _, path := range []string{PathObjects + "?repo=tools&walk=1", PathSearch + "?q=a&walk=1", PathStatus} {
		r := request(http.MethodGet, path, nil)
		r.Header.Set("Sec-Fetch-Site", "cross-site")
		w := httptest.NewRecorder()
		g.h.ServeHTTP(w, r)
		if w.Code != http.StatusForbidden {
			t.Errorf("%s from a cross-site page: status %d, want 403: %s", path, w.Code, w.Body.String())
		}

		r = request(http.MethodGet, path, nil)
		r.Header.Set("Origin", "https://example.invalid")
		w = httptest.NewRecorder()
		g.h.ServeHTTP(w, r)
		if w.Code != http.StatusForbidden {
			t.Errorf("%s with an Origin: status %d, want 403: %s", path, w.Code, w.Body.String())
		}
	}
}

// TestARebindingHostIsRefused: a page at http://evil.example:8081/ whose name
// has been re-resolved to 127.0.0.1 is same-origin to the browser — it sends
// "same-origin", no Origin, and application/json needs no preflight there. Its
// Host header is the one thing that still names the attacker.
func TestARebindingHostIsRefused(t *testing.T) {
	g := newRig(t, func(d *Deps) {
		d.Cleanup = func(context.Context, string) (any, error) { return struct{}{}, nil }
	})
	seed(g)

	refused := func(host string) {
		t.Helper()
		r := request(http.MethodGet, PathObjects+"?repo=tools&walk=1", nil)
		r.Host = host
		r.Header.Set("Sec-Fetch-Site", "same-origin")
		w := httptest.NewRecorder()
		g.h.ServeHTTP(w, r)
		if w.Code != http.StatusForbidden {
			t.Errorf("GET with Host %q: status %d, want 403: %s", host, w.Code, w.Body.String())
		}
		r = request(http.MethodPost, PathInvalidate, bytes.NewReader([]byte(`{"repo":"tools"}`)))
		r.Host = host
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Sec-Fetch-Site", "same-origin")
		w = httptest.NewRecorder()
		g.h.ServeHTTP(w, r)
		if w.Code != http.StatusForbidden {
			t.Errorf("POST with Host %q: status %d, want 403: %s", host, w.Code, w.Body.String())
		}
	}
	refused("evil.example:8081")
	refused("evil.example")
	refused("")

	// What the client and curl send, and the name the listener was configured
	// with, all pass.
	g.dep.Config.AdminListen = "admin.internal:8081"
	g.h = Handler(g.dep)
	for _, host := range []string{"127.0.0.1:8081", "localhost:8081", "[::1]:8081", "127.0.0.1", "admin.internal:8081"} {
		r := request(http.MethodGet, PathObjects+"?repo=tools", nil)
		r.Host = host
		w := httptest.NewRecorder()
		g.h.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Errorf("Host %q: status %d, want 200: %s", host, w.Code, w.Body.String())
		}
	}
}

// countingWalk counts the objects a walk looked at, which is what "the limit
// bounds the walk" means: a filter applied after the walk would still read
// every sidecar in the store.
type countingWalk struct {
	store.Store
	seen int
}

func (c *countingWalk) Walk(ctx context.Context, fn func(*store.Meta) error) error {
	return c.Store.Walk(ctx, func(m *store.Meta) error {
		c.seen++
		return fn(m)
	})
}

// A search walk stops at the limit, as /objects already did: without it
// `limit` bounded the answer and nothing else, and every ?walk=1 search read
// the whole store.
func TestASearchWalkStopsAtTheLimit(t *testing.T) {
	var counting *countingWalk
	g := newRig(t, func(d *Deps) {
		counting = &countingWalk{Store: d.Store}
		d.Store = counting
	})
	for _, key := range []string{"a-1", "a-2", "a-3", "a-4", "a-5", "a-6"} {
		g.put(store.ID{Repo: "tools", Upstream: "up", Key: "dist/" + key + ".tgz"}, store.KindRaw, "", key)
	}

	var res ObjectsResult
	g.decode(g.call(http.MethodGet, PathSearch+"?q=a-&limit=2&walk=1", nil), &res)
	if res.Source != "store" || res.Count != 2 {
		t.Fatalf("%+v: the limit must be the number of rows", res)
	}
	if counting.seen != 2 {
		t.Errorf("the walk looked at %d objects of 6: the limit must stop the walk, not filter its answer", counting.seen)
	}
}

// A purge that stops half way says how much is already gone: the operator is
// told an object could not be deleted, and purging is idempotent, so what
// they need next is the count.
func TestAPurgeThatFailsReportsWhatItAlreadyDeleted(t *testing.T) {
	g := newRig(t)
	seed(g)
	// The second object of the repo cannot be deleted.
	stuck := store.ID{Repo: "tools", Upstream: "up", Key: "dist/a-2.0.tgz"}
	g.dep.Engine = &refusingEngine{Engine: g.dep.Engine, stuck: stuck.String()}
	g.h = Handler(g.dep)

	w := g.call(http.MethodPost, PathPurge, PurgeRequest{Repo: "tools", All: true})
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	var doc errorDoc
	if err := json.Unmarshal(w.Body.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	// Two of the repo's four objects come before the stuck one: 4 and 2 bytes.
	if doc.Error == "" || doc.Deleted != 2 || doc.Bytes != 6 {
		t.Fatalf("%+v: the failure must carry what was already deleted", doc)
	}
	if g.exists(store.ID{Repo: "tools", Upstream: "up", Key: "dist/a-1.0.tgz"}) {
		t.Error("the objects the purge did delete are still there")
	}
}

// refusingEngine is the real engine with one object that cannot be deleted.
type refusingEngine struct {
	Engine
	stuck string
}

func (e *refusingEngine) Delete(ctx context.Context, id store.ID) error {
	if id.String() == e.stuck {
		return errors.New("test: this object cannot be deleted")
	}
	return e.Engine.Delete(ctx, id)
}

// cancellingEngine cancels the request after its first delete: what SIGTERM
// does to a purge in flight, since the admin socket closes first.
type cancellingEngine struct {
	Engine
	cancel context.CancelFunc
}

func (e *cancellingEngine) Delete(ctx context.Context, id store.ID) error {
	err := e.Engine.Delete(ctx, id)
	e.cancel()
	return err
}

// A purge whose request is gone must stop deleting: the index and the store
// close behind the admin socket at a shutdown, and every further delete would
// remove a file after the data directory's lock was released.
func TestAPurgeStopsWhenTheRequestIsCancelled(t *testing.T) {
	g := newRig(t)
	seed(g)
	stop, cancel := context.WithCancel(context.Background())
	defer cancel()
	g.dep.Engine = &cancellingEngine{Engine: g.dep.Engine, cancel: cancel}
	g.h = Handler(g.dep)

	body, err := json.Marshal(PurgeRequest{Repo: "tools", All: true})
	if err != nil {
		t.Fatal(err)
	}
	r := request(http.MethodPost, PathPurge, bytes.NewReader(body)).WithContext(stop)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	g.h.ServeHTTP(w, r)

	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	var doc errorDoc
	if err := json.Unmarshal(w.Body.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Deleted != 1 {
		t.Errorf("%+v: the purge went on after the request was cancelled", doc)
	}
}
```

Create `internal/admin/client_test.go`:

```go
package admin

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/store"
)

// serve puts the rig's handler behind a real listener, so that the client is
// exercised over HTTP the way `kissmirror admin` uses it.
func (g *rig) serve() *Client {
	g.t.Helper()
	srv := httptest.NewServer(g.h)
	g.t.Cleanup(srv.Close)
	return New(srv.URL)
}

func TestClientRoundTrip(t *testing.T) {
	g := newRig(t, func(d *Deps) {
		d.Status = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Write([]byte(`{"v":1,"version":"test"}`))
		})
		d.Cleanup = func(context.Context, string) (any, error) { return nil, nil }
	})
	seed(g)
	c := g.serve()

	raw, err := c.Status(ctx)
	if err != nil || !strings.Contains(string(raw), `"v":1`) {
		t.Fatalf("status %s, %v", raw, err)
	}

	res, err := c.Objects(ctx, ObjectsQuery{Repo: "tools", Glob: "dist/*"})
	if err != nil || res.Count != 3 {
		t.Fatalf("objects %+v, %v", res, err)
	}
	res, err = c.Search(ctx, "readme", 0, false)
	if err != nil || res.Count != 1 {
		t.Fatalf("search %+v, %v", res, err)
	}
	inv, err := c.Invalidate(ctx, InvalidateRequest{Repo: "tools", Glob: "dist/*"}, false)
	if err != nil || inv.Invalidated != 3 {
		t.Fatalf("invalidate %+v, %v", inv, err)
	}
	purge, err := c.Purge(ctx, PurgeRequest{Repo: "tools", All: true}, false)
	if err != nil || purge.Deleted != 4 {
		t.Fatalf("purge %+v, %v", purge, err)
	}
	if g.exists(store.ID{Repo: "tools", Upstream: "up", Key: "dist/a-1.0.tgz"}) {
		t.Error("the purge deleted nothing")
	}
}

func TestClientCleanup(t *testing.T) {
	g := newRig(t, func(d *Deps) {
		d.Cleanup = func(_ context.Context, reason string) (any, error) {
			return map[string]any{"objects": 2, "reason": reason}, nil
		}
	})
	raw, err := g.serve().Cleanup(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got["reason"] != "admin" {
		t.Fatalf("%v", got)
	}
}

// A failure carries the instance's own message and its status: the command
// tells an operator to retry a 503, and to fix a 400.
func TestClientReportsTheInstancesMessage(t *testing.T) {
	g := newRig(t, func(d *Deps) { d.Index = notReadyIndex{d.Index} })
	c := g.serve()

	_, err := c.Objects(ctx, ObjectsQuery{Repo: "tools"})
	var e *Error
	if !errors.As(err, &e) {
		t.Fatalf("err %v", err)
	}
	if !e.NotReady() || !strings.Contains(e.Message, "walk=1") {
		t.Fatalf("%+v", e)
	}
	// And the walk goes through.
	res, err := c.Objects(ctx, ObjectsQuery{Repo: "tools", Walk: true})
	if err != nil || res.Source != "store" {
		t.Fatalf("%+v, %v", res, err)
	}
}

func TestClientWithoutABase(t *testing.T) {
	c := &Client{}
	if _, err := c.Status(ctx); err == nil || !strings.Contains(err.Error(), "--admin") {
		t.Fatalf("err %v", err)
	}
}

// `admin_listen` is a listen address, not a URL, and --admin is usually
// pasted as one: both reach the same instance.
func TestURLFor(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"127.0.0.1:8081", "http://127.0.0.1:8081"},
		{":8081", "http://127.0.0.1:8081"},
		{"0.0.0.0:8081", "http://127.0.0.1:8081"},
		{"[::]:8081", "http://127.0.0.1:8081"},
		{"[::1]:8081", "http://[::1]:8081"},
		{"http://mirror.corp:8081", "http://mirror.corp:8081"},
		{"https://mirror.corp/", "https://mirror.corp"},
		{"mirror.corp:8081", "http://mirror.corp:8081"},
		{"", ""},
	} {
		if got := URLFor(tc.in); got != tc.want {
			t.Errorf("URLFor(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./internal/admin/`
Expected: FAIL to build with `undefined: Handler`, `undefined: New` and others.

- [ ] **Step 3: Write the implementation**

Create `internal/admin/api.go`:

```go
// Package admin is the administrative surface of spec §11.2: the JSON API on
// the loopback listener, and the client `kissmirror admin` speaks to it with.
//
// # Why there is no authentication
//
// There is none in step 1, which is exactly why the listener binds to
// loopback (spec §11.1): reaching it is the credential. Binding it elsewhere
// is warned about at start, by whoever starts the listener — this package
// answers whoever reaches it.
//
// # Why the index may refuse
//
// Purging and invalidating enumerate objects, and the index is the only cheap
// enumeration. While it is being rebuilt it does not describe the store, so a
// purge run against it would quietly delete a fraction of what was asked for
// and report success. Such a request is refused with 503 instead; ?walk=1
// asks for the honest, slow answer — a walk of the store itself — for an
// operator who cannot wait (ruling 2).
package admin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/glob"
	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/store"
)

// Index is the index as this package reads and writes it. index.Late
// satisfies it, and answers empty rather than failing while no index is open,
// which is why Ready is part of the interface: an empty answer and an answer
// about an empty store must not look the same.
type Index interface {
	Ready() bool
	List(repo, upstream, pattern string, limit int) ([]index.Row, error)
	Search(text string, limit int) ([]index.Row, error)
	Delete(repo, upstream, key string) error
}

// Engine is the cache engine as this package uses it: deletions and
// invalidations go through it, under the object's lock, so that they never
// race a commit (spec §11.2).
type Engine interface {
	Repo(name string) *config.Repo
	Delete(ctx context.Context, id store.ID) error
	Invalidate(ctx context.Context, id store.ID) error
}

// CleanupFunc runs one cleanup pass now and returns what it deleted. The
// report is whatever the workers' RunCleanup returns: this package only
// marshals it, so that the admin API does not have to be changed every time
// a figure is added to it.
type CleanupFunc func(ctx context.Context, reason string) (any, error)

// Deps are what the handler is built from. Everything may be nil: the
// endpoints that need a missing piece answer 503, which is what an operator
// reaching an instance that is still starting should see.
type Deps struct {
	Config *config.Config
	Store  store.Store
	Index  Index
	Engine Engine
	// Status is the dashboard's /_status handler, mounted at /status so that
	// the two documents can never drift apart (spec §11.2).
	Status  http.Handler
	Cleanup CleanupFunc
	Logger  *slog.Logger
}

// Object is one cached object as the API reports it. LastAccess and Hits are
// absent when the answer came from a walk of the store: the sidecars do not
// carry them, the index does.
type Object struct {
	Repo       string     `json:"repo"`
	Upstream   string     `json:"upstream"`
	Key        string     `json:"key"`
	Kind       string     `json:"kind"`
	Name       string     `json:"name,omitempty"`
	Size       int64      `json:"size"`
	SHA256     string     `json:"sha256"`
	FetchedAt  time.Time  `json:"fetched_at"`
	LastAccess *time.Time `json:"last_access,omitempty"`
	Hits       int64      `json:"hits"`
}

// ObjectsResult is the answer of /objects and /search. Source is "index" or
// "store": a walk knows nothing about accesses, and a script must be able to
// tell the two apart without guessing.
type ObjectsResult struct {
	Source  string   `json:"source"`
	Count   int      `json:"count"`
	Objects []Object `json:"objects"`
}

// PurgeRequest is the body of POST /purge. Exactly one of Glob and All says
// what to delete: "everything" is spelled out, so that a missing pattern
// cannot empty a repo by accident.
type PurgeRequest struct {
	Repo     string `json:"repo"`
	Glob     string `json:"glob,omitempty"`
	All      bool   `json:"all,omitempty"`
	Upstream string `json:"upstream,omitempty"`
}

// PurgeResult is what a purge deleted.
type PurgeResult struct {
	Source  string `json:"source"`
	Deleted int    `json:"deleted"`
	Bytes   int64  `json:"bytes"`
	// Configured is false for a repo that is no longer in the configuration:
	// it was deleted through the store and the index directly, because there
	// is no engine for it (spec §11.2).
	Configured bool `json:"configured"`
}

// InvalidateRequest is the body of POST /invalidate. An empty glob is every
// object of the repo: invalidating keeps the bytes, so there is nothing to
// lose by asking for too much.
type InvalidateRequest struct {
	Repo     string `json:"repo"`
	Glob     string `json:"glob,omitempty"`
	Upstream string `json:"upstream,omitempty"`
}

// InvalidateResult is what a revalidation pass touched.
type InvalidateResult struct {
	Source      string `json:"source"`
	Invalidated int    `json:"invalidated"`
}

// CleanupResult wraps the workers' own report, so that the envelope of the
// answer stays this package's and the report stays theirs.
type CleanupResult struct {
	Cleanup json.RawMessage `json:"cleanup"`
}

// errorDoc is every failure of this API. The message is for a person reading
// `kissmirror admin`, so it says what to do next, and it never carries a
// secret or an upstream query string (spec §11.5).
//
// Deleted and Bytes are what a purge had already removed when it stopped.
// Purging is idempotent — the store forgives a delete of what is not there —
// so the operator can simply run it again; they still have to be told how
// much is already gone rather than only that one object could not go.
type errorDoc struct {
	Error   string `json:"error"`
	Deleted int    `json:"deleted,omitempty"`
	Bytes   int64  `json:"bytes,omitempty"`
}

// Paths of the six endpoints (spec §11.2). They are constants because the
// client and the tests name them too.
const (
	PathStatus     = "/status"
	PathObjects    = "/objects"
	PathSearch     = "/search"
	PathPurge      = "/purge"
	PathInvalidate = "/invalidate"
	PathCleanup    = "/cleanup"
)

// Handler is the whole admin API. Every answer is JSON, an unknown path and a
// wrong method included: `kissmirror admin` parses whatever comes back, and a
// plain-text 405 from the multiplexer would read as a broken connection.
//
// The methods are checked here rather than through the multiplexer's own
// method patterns for the same reason.
func Handler(d Deps) http.Handler {
	if d.Logger == nil {
		d.Logger = slog.New(slog.DiscardHandler)
	}
	mux := http.NewServeMux()
	route := func(path, method string, h func(http.ResponseWriter, *http.Request)) {
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			if r.Method != method && !(method == http.MethodGet && r.Method == http.MethodHead) {
				w.Header().Set("Allow", method)
				fail(w, http.StatusMethodNotAllowed, fmt.Sprintf("%s takes %s", path, method))
				return
			}
			if !d.fromATool(w, r) {
				return
			}
			if method == http.MethodPost && !jsonBody(w, r) {
				return
			}
			h(w, r)
		})
	}
	route(PathStatus, http.MethodGet, func(w http.ResponseWriter, r *http.Request) {
		if d.Status == nil {
			fail(w, http.StatusServiceUnavailable, "this instance has no status document")
			return
		}
		d.Status.ServeHTTP(w, r)
	})
	route(PathObjects, http.MethodGet, d.objects)
	route(PathSearch, http.MethodGet, d.search)
	route(PathPurge, http.MethodPost, d.purge)
	route(PathInvalidate, http.MethodPost, d.invalidate)
	route(PathCleanup, http.MethodPost, d.cleanup)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		fail(w, http.StatusNotFound, fmt.Sprintf("no admin endpoint %s %s", r.Method, r.URL.Path))
	})
	return mux
}

// fromATool reports whether a request came from a program rather than from a
// page in the operator's browser, and answers the caller itself when it did
// not.
//
// Loopback is the credential against the network (spec §11.1); it is no
// credential at all against a web page the operator has open, which can send
// a request to 127.0.0.1 without ever reading the answer. It guards every
// request, the GETs included: /objects?walk=1 and /search?walk=1 change
// nothing, but they read every sidecar in the store, and a page that cannot
// read the answer does not have to in order to cost an instance that. Two
// cheap checks close the door:
//
//   - Origin and Sec-Fetch-Site say a page sent it. `curl` and the admin
//     client send neither; a browser sends both, and "same-origin"/"none" is
//     this listener itself, not somebody else's tab.
//   - Host must name this listener. A page at http://evil.example:8081/ whose
//     name has been re-resolved to 127.0.0.1 (DNS rebinding) is same-origin to
//     the browser: it sends "same-origin", no Origin, and application/json
//     needs no preflight there — so the two checks above all pass. Its Host
//     header still says evil.example, and `curl` and the client send
//     127.0.0.1 or localhost.
//
// The body's content type is checked separately, for POSTs only (jsonBody).
func (d Deps) fromATool(w http.ResponseWriter, r *http.Request) bool {
	switch site := r.Header.Get("Sec-Fetch-Site"); site {
	case "", "none", "same-origin":
	default:
		fail(w, http.StatusForbidden, fmt.Sprintf("a %s request may not use the admin API", site))
		return false
	}
	if origin := r.Header.Get("Origin"); origin != "" {
		fail(w, http.StatusForbidden, "a request that carries an Origin may not use the admin API")
		return false
	}
	if !d.thisListener(r.Host) {
		fail(w, http.StatusForbidden,
			fmt.Sprintf("the admin API answers on loopback; %q is not one of its names", r.Host))
		return false
	}
	return true
}

// thisListener reports whether a Host header names this listener: a loopback
// address, "localhost", or the host `admin_listen` was configured with — an
// operator who binds the listener to a name reaches it by that name.
func (d Deps) thisListener(host string) bool {
	name := hostOf(host)
	if name == "" {
		return false
	}
	if strings.EqualFold(name, "localhost") {
		return true
	}
	if ip := net.ParseIP(name); ip != nil {
		return ip.IsLoopback()
	}
	if d.Config == nil {
		return false
	}
	configured := hostOf(d.Config.AdminListen)
	return configured != "" && strings.EqualFold(name, configured)
}

// hostOf is the host part of an authority, without its port and without the
// brackets of an IPv6 literal.
func hostOf(authority string) string {
	if h, _, err := net.SplitHostPort(authority); err == nil {
		authority = h
	}
	return strings.Trim(authority, "[]")
}

// jsonBody reports whether a POST carries the one content type this API
// accepts. A form, a plain text body and a multipart body are the three types
// a page can send without a preflight; anything else forces an OPTIONS this
// multiplexer never answers with the headers a browser needs, so the POST is
// never sent at all.
func jsonBody(w http.ResponseWriter, r *http.Request) bool {
	ct := r.Header.Get("Content-Type")
	if mediaType, _, err := mime.ParseMediaType(ct); err != nil || mediaType != "application/json" {
		fail(w, http.StatusUnsupportedMediaType,
			fmt.Sprintf("this endpoint takes application/json, not %q", ct))
		return false
	}
	return true
}

// objects is GET /objects: the index's List, or a walk of the store.
func (d Deps) objects(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	repo := q.Get("repo")
	if repo == "" {
		fail(w, http.StatusBadRequest, "repo is required")
		return
	}
	limit, err := limitOf(q.Get("limit"))
	if err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	rows, source, err := d.rows(r.Context(), walkAsked(r), repo, q.Get("upstream"), q.Get("glob"), limit)
	if err != nil {
		failErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, objectsResult(source, rows))
}

// search is GET /search: a substring of a key or a package name.
func (d Deps) search(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	text := q.Get("q")
	if text == "" {
		fail(w, http.StatusBadRequest, "q is required")
		return
	}
	limit, err := limitOf(q.Get("limit"))
	if err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	if walkAsked(r) || !d.indexReady() {
		if !walkAsked(r) {
			failErr(w, ErrIndexNotReady)
			return
		}
		// The substring test runs inside the walk, so that limit stops it: a
		// filter applied afterwards would read the whole store however few
		// rows the caller asked for.
		needle := strings.ToLower(text)
		rows, err := d.walk(r.Context(), func(m *store.Meta) bool { return matches(m, needle) }, limit)
		if err != nil {
			failErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, objectsResult("store", rows))
		return
	}
	rows, err := d.Index.Search(text, limit)
	if err != nil {
		failErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, objectsResult("index", rows))
}

// purge deletes objects, their sidecars and their rows. A repo that is no
// longer configured has no engine — nothing serves it — so its objects are
// deleted through the store and the index directly (spec §11.2).
func (d Deps) purge(w http.ResponseWriter, r *http.Request) {
	var req PurgeRequest
	if !decode(w, r, &req) {
		return
	}
	switch {
	case req.Repo == "":
		fail(w, http.StatusBadRequest, "repo is required")
		return
	case req.All && req.Glob != "":
		fail(w, http.StatusBadRequest, "give a glob or all, not both")
		return
	case !req.All && req.Glob == "":
		fail(w, http.StatusBadRequest, "give a glob, or all to purge the whole repo")
		return
	}
	pattern := req.Glob
	if req.All {
		pattern = ""
	}
	rows, source, err := d.rows(r.Context(), walkAsked(r), req.Repo, req.Upstream, pattern, 0)
	if err != nil {
		failErr(w, err)
		return
	}

	configured := d.Engine != nil && d.Engine.Repo(req.Repo) != nil
	result := PurgeResult{Source: source, Configured: configured}
	for _, row := range rows {
		// The admin listener closes first at a shutdown, and the store and the
		// index close behind it: a purge that kept deleting would remove files
		// after the data directory's lock was released and fail every row
		// delete. What is already gone is reported with the error.
		if err := r.Context().Err(); err != nil {
			failPurge(w, result, fmt.Errorf("admin: purge: %w", err))
			return
		}
		id := store.ID{Repo: row.Repo, Upstream: row.Upstream, Key: row.Key}
		if err := d.delete(r.Context(), id, configured); err != nil {
			d.Logger.Error("a purge could not delete an object", "object", id.String(), "err", err)
			failPurge(w, result, fmt.Errorf("admin: purge %s: %w", id, err))
			return
		}
		result.Deleted++
		result.Bytes += row.Size
	}
	d.Logger.Info("purge", "repo", req.Repo, "glob", pattern, "all", req.All,
		"upstream", req.Upstream, "deleted", result.Deleted, "bytes", result.Bytes, "source", source)
	writeJSON(w, http.StatusOK, result)
}

// delete removes one object. Through the engine when the repo is configured,
// so that the deletion takes the object's lock and never races a commit; and
// through the store and the index for a repo nothing serves any more, where
// there is no lock to take because there is no traffic.
func (d Deps) delete(ctx context.Context, id store.ID, configured bool) error {
	if configured {
		return d.Engine.Delete(ctx, id)
	}
	if d.Store == nil {
		return errors.New("admin: this instance has no store")
	}
	if err := d.Store.Delete(ctx, id); err != nil {
		return err
	}
	if d.Index != nil {
		// A row that outlives its object is what reconcile removes anyway;
		// failing the purge over it would leave the operator unsure whether
		// the bytes went.
		if err := d.Index.Delete(id.Repo, id.Upstream, id.Key); err != nil {
			d.Logger.Warn("the object was deleted but its index row was not", "object", id.String(), "err", err)
		}
	}
	return nil
}

// invalidate zeroes checked_at in the matching sidecars, so that the next
// request revalidates; the copy is kept for outages (spec §11.2).
func (d Deps) invalidate(w http.ResponseWriter, r *http.Request) {
	var req InvalidateRequest
	if !decode(w, r, &req) {
		return
	}
	if req.Repo == "" {
		fail(w, http.StatusBadRequest, "repo is required")
		return
	}
	if d.Engine == nil || d.Engine.Repo(req.Repo) == nil {
		// Only the engine can invalidate, and it only knows configured repos.
		// A repo nobody serves has nothing to revalidate against: purge it.
		fail(w, http.StatusBadRequest, fmt.Sprintf("repo %q is not configured; there is nothing to revalidate against (purge it instead)", req.Repo))
		return
	}
	rows, source, err := d.rows(r.Context(), walkAsked(r), req.Repo, req.Upstream, req.Glob, 0)
	if err != nil {
		failErr(w, err)
		return
	}
	result := InvalidateResult{Source: source}
	for _, row := range rows {
		// As in purge: the socket closes before the index and the store do.
		// Nothing is lost by stopping — an object that was not invalidated is
		// simply not revalidated yet — so there is no partial count to send.
		if err := r.Context().Err(); err != nil {
			failErr(w, fmt.Errorf("admin: invalidate: %w", err))
			return
		}
		id := store.ID{Repo: row.Repo, Upstream: row.Upstream, Key: row.Key}
		if err := d.Engine.Invalidate(r.Context(), id); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				// The object went between the listing and the rewrite: the
				// next request fetches it, which is what was asked for.
				continue
			}
			failErr(w, fmt.Errorf("admin: invalidate %s: %w", id, err))
			return
		}
		result.Invalidated++
	}
	d.Logger.Info("invalidate", "repo", req.Repo, "glob", req.Glob, "upstream", req.Upstream,
		"invalidated", result.Invalidated, "source", source)
	writeJSON(w, http.StatusOK, result)
}

// cleanup runs one pass now and reports what it deleted.
//
// The index is asked first, and with the same sentence as everywhere else: a
// pass run against an index that does not describe the store would evict by
// what it happens to hold, and the operator must see the 503 that says "retry"
// rather than a 500 that says nothing. The wiring maps the workers' own
// sentinel onto ErrIndexNotReady too, for the pass that becomes unready
// between this check and the call.
func (d Deps) cleanup(w http.ResponseWriter, r *http.Request) {
	if d.Cleanup == nil {
		fail(w, http.StatusServiceUnavailable, "this instance runs no cleanup")
		return
	}
	if !d.indexReady() {
		failErr(w, ErrIndexNotReady)
		return
	}
	report, err := d.Cleanup(r.Context(), "admin")
	if err != nil {
		failErr(w, err)
		return
	}
	b, err := json.Marshal(report)
	if err != nil {
		failErr(w, fmt.Errorf("admin: the cleanup report could not be rendered: %w", err))
		return
	}
	writeJSON(w, http.StatusOK, CleanupResult{Cleanup: b})
}

// ErrIndexNotReady is the 503 of ruling 2. It is exported because the pieces
// this package calls out to have their own "not ready" error — the workers'
// cleanup does — and the wiring maps theirs onto this one, so that every
// endpoint answers the same status and the same sentence.
//
// Its text carries no "admin: " prefix, alone among this package's errors, on
// purpose: it is not a message about a failure inside this package but the
// body an operator reads out of `kissmirror admin`, and the client prefixes
// it once when it turns the answer back into an error.
var ErrIndexNotReady = errors.New("the index is being rebuilt, so it does not describe the store yet; retry, or pass walk=1 to walk the store instead")

func (d Deps) indexReady() bool { return d.Index != nil && d.Index.Ready() }

// rows enumerates the objects a request is about, from the index or — when
// the index cannot be believed and the caller accepted the cost — from a walk
// of the store.
func (d Deps) rows(ctx context.Context, walk bool, repo, upstream, pattern string, limit int) ([]index.Row, string, error) {
	if walk {
		rows, err := d.walk(ctx, fields(repo, upstream, pattern), limit)
		return rows, "store", err
	}
	if !d.indexReady() {
		return nil, "", ErrIndexNotReady
	}
	rows, err := d.Index.List(repo, upstream, pattern, limit)
	return rows, "index", err
}

// walk enumerates the store itself: every complete, described object that
// keep accepts, which is the truth the index is a cache of (spec §2). The
// test is applied inside the callback and the walk stops at limit, so that a
// caller's limit bounds the work and the memory and not only the answer.
func (d Deps) walk(ctx context.Context, keep func(*store.Meta) bool, limit int) ([]index.Row, error) {
	if d.Store == nil {
		return nil, errors.New("admin: this instance has no store")
	}
	var out []index.Row
	err := d.Store.Walk(ctx, func(m *store.Meta) error {
		if !keep(m) {
			return nil
		}
		out = append(out, index.RowFromMeta(m, time.Time{}))
		if limit > 0 && len(out) >= limit {
			return errEnough
		}
		return nil
	})
	if err != nil && !errors.Is(err, errEnough) {
		return nil, err
	}
	return out, nil
}

// errEnough stops a walk that has found what it was asked for.
var errEnough = errors.New("admin: enough")

// fields is the walk's form of what Index.List selects in SQL: a repo, an
// upstream and a glob, any of which may be empty for "every one".
func fields(repo, upstream, pattern string) func(*store.Meta) bool {
	return func(m *store.Meta) bool {
		switch {
		case repo != "" && m.Repo != repo,
			upstream != "" && m.Upstream != upstream,
			pattern != "" && !glob.Match(pattern, m.Key):
			return false
		}
		return true
	}
}

// matches is the walk's substring search: what Index.Search does in SQL. The
// needle is already lower case.
func matches(m *store.Meta, needle string) bool {
	return strings.Contains(strings.ToLower(m.Key), needle) ||
		strings.Contains(strings.ToLower(m.Name), needle)
}

func objectsResult(source string, rows []index.Row) ObjectsResult {
	res := ObjectsResult{Source: source, Count: len(rows), Objects: make([]Object, 0, len(rows))}
	for _, r := range rows {
		o := Object{
			Repo: r.Repo, Upstream: r.Upstream, Key: r.Key, Kind: r.Kind, Name: r.Name,
			Size: r.Size, SHA256: r.SHA256, FetchedAt: r.FetchedAt.UTC(), Hits: r.Hits,
		}
		if !r.LastAccess.IsZero() {
			at := r.LastAccess.UTC()
			o.LastAccess = &at
		}
		res.Objects = append(res.Objects, o)
	}
	return res
}

// walkAsked reports whether the caller accepted a walk of the store in place
// of the index.
func walkAsked(r *http.Request) bool {
	switch r.URL.Query().Get("walk") {
	case "1", "true", "yes":
		return true
	}
	return false
}

func limitOf(s string) (int, error) {
	if s == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("limit %q is not a number of rows (0 means no limit)", s)
	}
	return n, nil
}

// decode reads a JSON body. A body that is not JSON is the caller's mistake,
// and unknown fields are refused: a purge whose "glob" was spelled "pattern"
// must fail, not delete a whole repo.
func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		fail(w, http.StatusBadRequest, "the request body is not the expected JSON: "+err.Error())
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		// Nothing honest is left to send; the client sees a 500 with a body
		// it can still parse.
		b, status = []byte(`{"error":"the answer could not be rendered"}`), http.StatusInternalServerError
	}
	b = append(b, '\n')
	h := w.Header()
	h.Set("Content-Type", "application/json; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	w.Write(b)
}

func fail(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, errorDoc{Error: msg})
}

// failErr maps an error onto a status: "the index is not ready" is the one
// condition a caller can do something about, so it keeps its own code.
func failErr(w http.ResponseWriter, err error) {
	writeJSON(w, statusOf(err), errorDoc{Error: err.Error()})
}

// failPurge is failErr with what the purge had already deleted, so that an
// operator whose purge stopped half way knows how much is gone.
func failPurge(w http.ResponseWriter, res PurgeResult, err error) {
	writeJSON(w, statusOf(err), errorDoc{Error: err.Error(), Deleted: res.Deleted, Bytes: res.Bytes})
}

func statusOf(err error) int {
	if errors.Is(err, ErrIndexNotReady) {
		return http.StatusServiceUnavailable
	}
	return http.StatusInternalServerError
}
```

Create `internal/admin/client.go`:

```go
package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// DefaultTimeout bounds one admin call. A purge of a large repo is the long
// one; it is still bounded, because `kissmirror admin` is a command a person
// is waiting on, and a hung call with no timeout looks like a hung instance.
const DefaultTimeout = 5 * time.Minute

// Client calls the admin API. Base is the instance's admin URL; a zero HTTP
// takes a client with DefaultTimeout.
type Client struct {
	Base string
	HTTP *http.Client
}

// New returns a client for a base URL or a listen address: `admin_listen` is
// written as "127.0.0.1:8081", which is not a URL, and --admin is usually
// pasted as one. Both are accepted, so that neither the operator nor the
// command has to convert.
func New(base string) *Client { return &Client{Base: URLFor(base)} }

// URLFor turns a listen address into the URL that reaches it. A wildcard host
// ("", "0.0.0.0", "::") becomes loopback: that is where the caller is, and it
// is the only address the admin listener is meant to be reached on (§11.1).
func URLFor(base string) string {
	base = strings.TrimSuffix(strings.TrimSpace(base), "/")
	if base == "" {
		return ""
	}
	if strings.HasPrefix(base, "http://") || strings.HasPrefix(base, "https://") {
		return base
	}
	host, port, err := net.SplitHostPort(base)
	if err != nil {
		return "http://" + base
	}
	if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port)
}

func (c *Client) client() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: DefaultTimeout}
}

// Status returns the /_status document as it was sent, so that `admin status`
// prints exactly what the instance said and a field added in a later version
// reaches the operator without a change here.
func (c *Client) Status(ctx context.Context) (json.RawMessage, error) {
	var raw json.RawMessage
	if err := c.do(ctx, http.MethodGet, PathStatus, nil, nil, &raw); err != nil {
		return nil, err
	}
	return raw, nil
}

// ObjectsQuery is what `admin ls` asks for.
type ObjectsQuery struct {
	Repo     string
	Upstream string
	Glob     string
	Limit    int
	// Walk asks for a walk of the store in place of the index, which is the
	// only answer available while the index is being rebuilt (ruling 2).
	Walk bool
}

// Objects lists the cached objects of one repo.
func (c *Client) Objects(ctx context.Context, q ObjectsQuery) (ObjectsResult, error) {
	values := url.Values{}
	values.Set("repo", q.Repo)
	if q.Upstream != "" {
		values.Set("upstream", q.Upstream)
	}
	if q.Glob != "" {
		values.Set("glob", q.Glob)
	}
	if q.Limit > 0 {
		values.Set("limit", strconv.Itoa(q.Limit))
	}
	if q.Walk {
		values.Set("walk", "1")
	}
	var res ObjectsResult
	err := c.do(ctx, http.MethodGet, PathObjects, values, nil, &res)
	return res, err
}

// Search finds objects whose key or package name contains text.
func (c *Client) Search(ctx context.Context, text string, limit int, walk bool) (ObjectsResult, error) {
	values := url.Values{}
	values.Set("q", text)
	if limit > 0 {
		values.Set("limit", strconv.Itoa(limit))
	}
	if walk {
		values.Set("walk", "1")
	}
	var res ObjectsResult
	err := c.do(ctx, http.MethodGet, PathSearch, values, nil, &res)
	return res, err
}

// Purge deletes objects, sidecars and rows.
func (c *Client) Purge(ctx context.Context, req PurgeRequest, walk bool) (PurgeResult, error) {
	var res PurgeResult
	err := c.do(ctx, http.MethodPost, PathPurge, walkValues(walk), req, &res)
	return res, err
}

// Invalidate makes the next request for each matching object revalidate.
func (c *Client) Invalidate(ctx context.Context, req InvalidateRequest, walk bool) (InvalidateResult, error) {
	var res InvalidateResult
	err := c.do(ctx, http.MethodPost, PathInvalidate, walkValues(walk), req, &res)
	return res, err
}

// Cleanup runs one cleanup pass now and returns the report as it was sent.
func (c *Client) Cleanup(ctx context.Context) (json.RawMessage, error) {
	var res CleanupResult
	if err := c.do(ctx, http.MethodPost, PathCleanup, nil, nil, &res); err != nil {
		return nil, err
	}
	return res.Cleanup, nil
}

func walkValues(walk bool) url.Values {
	if !walk {
		return nil
	}
	return url.Values{"walk": []string{"1"}}
}

// Error is a failure the instance reported, with the status it answered. A
// caller can tell a 503 — the index is rebuilding — from a mistake in the
// request.
type Error struct {
	Status  int
	Message string
	// Deleted and Bytes are what a purge had already removed when it stopped;
	// they are zero for every other call. Purging is idempotent, so the
	// operator can run it again — but they are told what is already gone.
	Deleted int
	Bytes   int64
}

func (e *Error) Error() string { return e.Message }

// NotReady reports whether the instance is not ready to answer: its index
// does not describe the store yet, or the piece the endpoint needs is not
// there (no cleanup worker, no status document). It is the one class of
// failure a retry — and, for the index, walk=1 — can do something about.
func (e *Error) NotReady() bool { return e.Status == http.StatusServiceUnavailable }

// do performs one call and decodes the answer.
func (c *Client) do(ctx context.Context, method, path string, values url.Values, body, out any) error {
	if c.Base == "" {
		return errors.New("admin: no admin URL (pass --admin, or set admin_listen in the configuration)")
	}
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("admin: %w", err)
		}
		reader = bytes.NewReader(b)
	}
	u := URLFor(c.Base) + path
	if len(values) > 0 {
		u += "?" + values.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, u, reader)
	if err != nil {
		return fmt.Errorf("admin: %w", err)
	}
	// On every POST, not only on the ones that carry a body: the API refuses
	// a POST without it, because a type a browser can send without a
	// preflight is a type a page in the operator's tab could have sent.
	if body != nil || method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.client().Do(req)
	if err != nil {
		return fmt.Errorf("admin: %s: %w", u, err)
	}
	defer resp.Body.Close()
	// Bounded: the answer is a listing of a repo, which is large, but it is
	// still an answer a command prints.
	b, err := io.ReadAll(io.LimitReader(resp.Body, 256<<20))
	if err != nil {
		return fmt.Errorf("admin: %s: %w", u, err)
	}
	if resp.StatusCode != http.StatusOK {
		msg := strings.TrimSpace(string(b))
		var doc errorDoc
		if json.Unmarshal(b, &doc) == nil && doc.Error != "" {
			msg = doc.Error
		}
		if msg == "" {
			msg = resp.Status
		}
		return &Error{Status: resp.StatusCode, Message: "admin: " + msg,
			Deleted: doc.Deleted, Bytes: doc.Bytes}
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(b, out); err != nil {
		return fmt.Errorf("admin: %s answered something that is not the expected JSON: %w", u, err)
	}
	return nil
}
```

- [ ] **Step 4: Run the tests**

Run: `gofmt -l . ; go vet ./... && CGO_ENABLED=1 go test -race -count=1 ./internal/admin/`
Expected: `gofmt` prints nothing, `vet` is silent, PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/admin
git commit -m "feat(admin): the loopback admin API and its client"
```

---

### Task 6: The dashboard and /_status

Spec §11.3. `Build(deps) StatusDoc` is the one document (`v: 1`): version, uptime, store size against `max_size`, free disk, downloads in flight, `index_ready`, per repo the format, state, each upstream's state, the store figures, the 24-hour and all-time counters, hit ratio and bytes saved, 24 hourly points, the ten most downloaded packages, the guides' links; recent events. Everything comes from the workers' snapshot, the engine's status, the events ring and the tallies — never from the index per request — and the in-memory delta since the last statistics flush is added to the flushed figures, so `/_status`, `/_metrics` and the stats table agree at every instant. The page is `html/template` with embedded CSS, inline SVG sparklines drawn on the server, `<meta http-equiv="refresh" content="30">`, `prefers-color-scheme`, no script, no external resource, a CSP of `default-src 'none'` with `frame-ancestors 'none'`; on a phone the tables scroll inside their boxes.

**Files:**
- Create: `internal/dashboard/status.go`
- Create: `internal/dashboard/page.go`
- Create: `internal/dashboard/page.tmpl`
- Test: `internal/dashboard/harness_test.go`
- Test: `internal/dashboard/status_test.go`
- Test: `internal/dashboard/page_test.go`

**Interfaces:**
- Consumes: Task 2 (`workers.Snapshotter`, `Snapshot.Flushed`, `FiguresOf`), `cache.Engine.Status`, `metrics.Events.Recent`, `metrics.Tallies.Snapshot`, `guides.Registry.List`, `buildinfo.Version`.
- Produces: `dashboard.Deps{Config, Source (workers.Snapshotter), Engine Statuser, Events, Tallies, Guides, …}` (read the struct for the two remaining fields), `Build(d Deps) StatusDoc`, `StatusHandler(d Deps) http.Handler` (`/_status`), `Handler(d Deps) http.Handler` (the page), `StatusVersion = 1`, `HourlyWindow = 24`, the document types `StatusDoc`, `StoreDoc`, `RepoDoc`, `UpstreamDoc`, `CountersDoc`, `PackageDoc`, `HourDoc`, `EventDoc`.

- [ ] **Step 1: Write the failing tests**

Create `internal/dashboard/harness_test.go`:

```go
package dashboard

import (
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/guides"
	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/metrics"
	"github.com/jonhicks/kissmirror/internal/store"
)

// fakeSource is the aggregates worker: it publishes one snapshot and counts
// how often the dashboard reads it, which is how the tests prove that a
// request costs one read and no query.
type fakeSource struct {
	snap  *Snapshot
	reads int
}

func (f *fakeSource) Snapshot() *Snapshot {
	f.reads++
	return f.snap
}

// fakeEngine is cache.Engine.Status.
type fakeEngine struct{ st cache.Status }

func (f fakeEngine) Status() cache.Status { return f.st }

// fakeTemplate is a guide written by hand: this package cannot import a
// format (a format imports guides, which imports nothing of this).
type fakeTemplate struct{ env, title string }

func (f fakeTemplate) Env() string   { return f.env }
func (f fakeTemplate) Title() string { return f.title }

func (f fakeTemplate) Render(d guides.Data) (guides.Guide, error) {
	return guides.Guide{
		Purpose:  "Point " + f.env + " at this instance.",
		Snippets: []guides.Snippet{{ID: f.env + ".conf", Title: "Configuration", Lang: "ini", Body: "index-url = " + d.Host + "/" + d.Repo.Name + "/simple/"}},
	}, nil
}

// testTime is a fixed clock: the page prints times, and a test that asserts
// on them must not race the wall clock.
var testTime = time.Date(2026, 9, 23, 12, 0, 0, 0, time.UTC)

// testDeps is a whole instance's worth of dashboard input: two repos, one
// with a day of history, an upstream whose breaker is open, a few events.
func testDeps(t *testing.T) (Deps, *fakeSource) {
	t.Helper()
	cfg := &config.Config{
		Cleanup: config.Cleanup{MaxSize: config.Size(100 << 30)},
		Repos: []*config.Repo{
			{Name: "pypi", Format: config.FormatPyPI, Upstreams: []*config.Upstream{{Name: "pypi.org", URL: "https://pypi.org/simple/"}}},
			{Name: "tools", Format: config.FormatRaw, Upstreams: []*config.Upstream{{Name: "up", URL: "https://up.example/"}}},
		},
	}
	hour := index.HourOf(testTime)
	var hourly []HourPoint
	for i := HourlyWindow - 1; i >= 0; i-- {
		c := index.Counters{}
		if i%2 == 0 { // every other hour is quiet, so a gap is exercised
			c = index.Counters{ClientRequests: int64(10 + i), Hits: int64(6 + i/2), Misses: 4}
		}
		hourly = append(hourly, HourPoint{Hour: hour - int64(i), Counters: c})
	}
	src := &fakeSource{snap: &Snapshot{
		At:         testTime.Add(-20 * time.Second),
		IndexReady: true,
		Bytes:      3 << 30,
		MaxBytes:   100 << 30,
		Disk:       store.Usage{FreeBytes: 40 << 30, TotalBytes: 200 << 30, FreeInodes: 1000, TotalInodes: 5000},
		Repos: []RepoFigures{{
			Repo: "pypi", Configured: true, Bytes: 3 << 30, Objects: 4211, Packages: 317,
			Window: index.Counters{ClientRequests: 400, Hits: 300, Misses: 80, Stale: 20, BytesFromCache: 1 << 30, BytesFetched: 1 << 28},
			Totals: index.Counters{ClientRequests: 9000, Hits: 8000, Misses: 900, Stale: 100, BytesFromCache: 9 << 30, BytesFetched: 2 << 30},
			Hourly: hourly,
			Top:    []index.NameHits{{Name: "numpy", Hits: 812}, {Name: "requests", Hits: 401}},
		}},
	}}

	events := metrics.NewEvents()
	// In the order they happened: Recent returns the newest first, so the
	// breaker is what the page shows at the top.
	events.Add(metrics.Event{Time: testTime.Add(-2 * time.Minute), Level: "info", Message: "the index was rebuilt from the store"})
	events.Add(metrics.Event{Time: testTime.Add(-time.Minute), Level: "warn", Repo: "pypi", Upstream: "pypi.org", Message: "the breaker opened"})

	reg := guides.New()
	reg.Add(config.FormatPyPI, fakeTemplate{env: "pip", title: "pip"})
	reg.Add(config.FormatPyPI, fakeTemplate{env: "uv", title: "uv"})
	reg.Add(config.FormatRaw, fakeTemplate{env: "curl", title: "curl"})

	deps := Deps{
		Config: cfg, Source: src, Events: events, Guides: reg,
		Engine: fakeEngine{st: cache.Status{
			Repos: []cache.RepoStatus{
				{Name: "pypi", Format: config.FormatPyPI, DownloadsInFlight: 2, Upstreams: []cache.UpstreamStatus{
					{Name: "pypi.org", BreakerOpen: true, LastError: "dial tcp: connection refused", LastErrorAt: testTime.Add(-90 * time.Second)},
				}},
				{Name: "tools", Format: config.FormatRaw, DownloadsInFlight: 0, Upstreams: []cache.UpstreamStatus{{Name: "up"}}},
			},
		}},
		IndexReady: func() bool { return true },
		Started:    testTime.Add(-90 * time.Minute),
		Now:        func() time.Time { return testTime },
	}
	return deps, src
}
```

Create `internal/dashboard/status_test.go`:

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
```

Create `internal/dashboard/page_test.go`:

```go
package dashboard

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/cache"
)

func render(t *testing.T, d Deps, header ...string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	for i := 0; i+1 < len(header); i += 2 {
		r.Header.Set(header[i], header[i+1])
	}
	w := httptest.NewRecorder()
	Handler(d).ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	return w
}

func TestPageShowsWhatTheSpecAsksFor(t *testing.T) {
	deps, _ := testDeps(t)
	body := render(t, deps).Body.String()
	for _, want := range []string{
		"KissMirror",              // header: the version follows
		"1h 30m",                  // uptime
		"3.0 GiB",                 // store size
		"100 GiB",                 // max_size
		"40.0 GiB",                // free disk
		"downloads in flight",     //
		"pypi",                    // per repo: name
		"tools",                   // a repo with nothing cached is still listed
		"4 211",                   // files
		"317",                     // packages
		"breaker open",            // the upstream's state
		"numpy",                   // the ten most downloaded packages
		"<svg class=\"spark\"",    // the sparklines, drawn here
		"index-url = http://",     // the default guide's snippet
		`href="/_guides/pypi/uv"`, // a link to every guide
		"the breaker opened",      // the event ring
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the page does not contain %q", want)
		}
	}
}

// It must work in an air gap: no script at all, and nothing fetched from
// anywhere (spec §11.3).
func TestPageLoadsNothingExternalAndRunsNoScript(t *testing.T) {
	deps, _ := testDeps(t)
	w := render(t, deps)
	body := w.Body.String()
	for _, bad := range []string{"<script", "javascript:", "@import", "url(", "<img", "<iframe", "<link"} {
		if strings.Contains(strings.ToLower(body), bad) {
			t.Errorf("the page contains %q", bad)
		}
	}
	// An absolute URL that is not the instance's own is an external resource.
	for _, m := range regexp.MustCompile(`(?:src|href)="([^"]*)"`).FindAllStringSubmatch(body, -1) {
		if strings.HasPrefix(m[1], "http://") || strings.HasPrefix(m[1], "https://") {
			t.Errorf("the page links to %q", m[1])
		}
	}
	csp := w.Header().Get("Content-Security-Policy")
	for _, want := range []string{"default-src 'none'", "frame-ancestors 'none'"} {
		if !strings.Contains(csp, want) {
			t.Errorf("content security policy %q: want %q", csp, want)
		}
	}
	if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Errorf("content type %q", ct)
	}
}

// The refresh is a meta tag, because there is no script to do it (§11.3).
func TestPageRefreshesWithoutScript(t *testing.T) {
	deps, _ := testDeps(t)
	body := render(t, deps).Body.String()
	if !strings.Contains(body, `<meta http-equiv="refresh" content="30">`) {
		t.Error("the page has no 30-second meta refresh")
	}
	if !strings.Contains(body, "prefers-color-scheme: dark") {
		t.Error("the page does not follow the system theme")
	}
}

func TestPageSaysTheIndexIsRebuilding(t *testing.T) {
	deps, _ := testDeps(t)
	deps.IndexReady = func() bool { return false }
	if !strings.Contains(render(t, deps).Body.String(), "index rebuilding") {
		t.Fatal("the page does not say that the index is rebuilding")
	}
}

// Low disk changes what the cache does — what is not held is proxied — so it
// is on the page, and only when it applies (spec §10).
func TestPageSaysWhenTheDiskIsFull(t *testing.T) {
	deps, _ := testDeps(t)
	if strings.Contains(render(t, deps).Body.String(), "low disk") {
		t.Fatal("the page warns about the disk while the engine is caching")
	}
	deps.Engine = fakeEngine{st: cache.Status{LowDisk: true}}
	if !strings.Contains(render(t, deps).Body.String(), "low disk") {
		t.Fatal("the page does not say that the disk is full")
	}
}

// A guide is rendered for the host the client used, exactly as /_guides/
// renders it — through the same trusted-proxy rule.
func TestPageRendersTheGuideForTheForwardedHost(t *testing.T) {
	deps, _ := testDeps(t)
	deps.Trusted = func(remote string) bool { return strings.HasPrefix(remote, "192.0.2.1:") }
	body := render(t, deps, "X-Forwarded-Host", "mirror.corp", "X-Forwarded-Proto", "https").Body.String()
	if !strings.Contains(body, "index-url = https://mirror.corp/pypi/simple/") {
		t.Errorf("the snippet was not rendered for the forwarded host:\n%s", body)
	}
	// And not at all from an untrusted peer.
	deps.Trusted = nil
	body = render(t, deps, "X-Forwarded-Host", "evil.example").Body.String()
	if strings.Contains(body, "evil.example") {
		t.Error("an untrusted peer's forwarded host reached the page")
	}
}

// An instance that has just started renders: this is exactly when an operator
// looks at the page.
func TestPageWithoutASnapshot(t *testing.T) {
	deps, _ := testDeps(t)
	deps.Source = nil
	body := render(t, deps).Body.String()
	if !strings.Contains(body, "not collected yet") {
		t.Error("the page does not say that the figures are not in yet")
	}
	if !strings.Contains(body, "pypi") {
		t.Error("the repos are missing")
	}
}

func TestPageOfAnEmptyInstance(t *testing.T) {
	body := render(t, Deps{Now: func() time.Time { return testTime }}).Body.String()
	if !strings.Contains(body, "No repository is enabled.") {
		t.Errorf("an instance with no repo renders:\n%s", body)
	}
	if !strings.Contains(body, "Nothing notable has happened.") {
		t.Error("the empty event ring is not explained")
	}
}

func TestPageMethods(t *testing.T) {
	deps, _ := testDeps(t)
	h := Handler(deps)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodHead, "/", nil))
	if w.Code != http.StatusOK || w.Body.Len() != 0 {
		t.Errorf("HEAD: status %d, %d bytes", w.Code, w.Body.Len())
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodDelete, "/", nil))
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("DELETE: status %d", w.Code)
	}
}

// A package name is shown, as §11.3 allows, but it is data from an upstream:
// it must be escaped like anything else.
func TestPageEscapesWhatItShows(t *testing.T) {
	deps, src := testDeps(t)
	src.snap.Repos[0].Top[0].Name = `<script>alert(1)</script>`
	body := render(t, deps).Body.String()
	if strings.Contains(body, "<script>") {
		t.Fatalf("a package name was not escaped:\n%s", body)
	}
	if !strings.Contains(body, "&lt;script&gt;") {
		t.Error("the escaped name is missing")
	}
}

func TestSparkline(t *testing.T) {
	// A gap (a negative value) breaks the line instead of dropping it to the
	// floor, which would read as an outage that did not happen.
	svg := string(sparkline([]float64{1, -1, 1, 1}, 1, false))
	if n := strings.Count(svg, "<polyline"); n != 1 {
		t.Errorf("%d polylines, want 1 (the run of two points):\n%s", n, svg)
	}
	if !strings.Contains(svg, "<circle") {
		t.Errorf("a lonely point is not drawn:\n%s", svg)
	}
	if empty := string(sparkline(nil, 0, false)); !strings.Contains(empty, "no history") {
		t.Errorf("an empty series: %s", empty)
	}
	// A flat zero series still draws a line, at the bottom.
	if flat := string(sparkline([]float64{0, 0, 0}, 0, false)); !strings.Contains(flat, "<polyline") {
		t.Errorf("a flat series: %s", flat)
	}
}

func TestHumanBytes(t *testing.T) {
	for _, tc := range []struct {
		n    int64
		want string
	}{
		{0, "0 B"}, {1023, "1023 B"}, {1024, "1.0 KiB"}, {1536, "1.5 KiB"},
		{100 << 20, "100 MiB"}, {3 << 30, "3.0 GiB"}, {1 << 50, "1.0 PiB"},
	} {
		if got := humanBytes(tc.n); got != tc.want {
			t.Errorf("humanBytes(%d) = %q, want %q", tc.n, got, tc.want)
		}
	}
}

func TestCountAndPercent(t *testing.T) {
	for _, tc := range []struct {
		n    int64
		want string
	}{{0, "0"}, {999, "999"}, {1000, "1 000"}, {1234567, "1 234 567"}, {-4321, "-4 321"}} {
		if got := count(tc.n); got != tc.want {
			t.Errorf("count(%d) = %q, want %q", tc.n, got, tc.want)
		}
	}
	if got := percentString(-1); got != "—" {
		t.Errorf("a ratio with nothing to divide: %q", got)
	}
	if got := percentString(0.756); got != "75.6 %" {
		t.Errorf("percentString(0.756) = %q", got)
	}
	if got := percentOf(1, 0); got != -1 {
		t.Errorf("percentOf(1, 0) = %d", got)
	}
}

func TestHumanDuration(t *testing.T) {
	for _, tc := range []struct {
		d    time.Duration
		want string
	}{
		{0, "just started"},
		{45 * time.Second, "45s"},
		{90 * time.Second, "1m 30s"},
		{90 * time.Minute, "1h 30m"},
		{50 * time.Hour, "2d 2h"},
	} {
		if got := humanDuration(tc.d); got != tc.want {
			t.Errorf("humanDuration(%s) = %q, want %q", tc.d, got, tc.want)
		}
	}
}

// TestAnUpstreamThatFailedOnceIsNotCalledRecovered: an upstream that refused
// one connection and has not been asked since has recovered from nothing —
// nobody tried. The badge says what is true (it is up, and there was an error
// at that time) and the message itself stays in the title, where it does not
// push the badges of a repo with several upstreams off the line.
func TestAnUpstreamThatFailedOnceIsNotCalledRecovered(t *testing.T) {
	deps, _ := testDeps(t)
	failed := testTime.Add(-90 * time.Second)
	deps.Engine = fakeEngine{st: cache.Status{Repos: []cache.RepoStatus{
		{Name: "pypi", Upstreams: []cache.UpstreamStatus{
			{Name: "pypi.org", LastError: "dial tcp: connection refused", LastErrorAt: failed},
		}},
		{Name: "tools", Upstreams: []cache.UpstreamStatus{{Name: "up"}}},
	}}}
	body := render(t, deps).Body.String()
	if strings.Contains(body, "recovered") {
		t.Error(`the page says "recovered" for an upstream nobody asked again`)
	}
	for _, want := range []string{
		"pypi.org: up · last error " + failed.UTC().Format(time.RFC3339),
		`title="dial tcp: connection refused`,
		"up: up",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the page does not contain %q", want)
		}
	}
}

// On a phone the whole document would scroll sideways: the events table is
// as wide as its longest message. It scrolls inside its own box, like the
// traffic table, and the message column wraps.
func TestTheEventsTableScrollsInsideItsOwnBox(t *testing.T) {
	deps, _ := testDeps(t)
	body := render(t, deps).Body.String()
	i := strings.Index(body, `<table class="events">`)
	if i < 0 {
		t.Fatal("the events table is missing")
	}
	if !strings.Contains(body[max(0, i-120):i], "overflow-x:auto") {
		t.Error("the events table is not in a box that scrolls")
	}
	if !strings.Contains(body, "overflow-wrap: anywhere") {
		t.Error("a long message does not wrap")
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./internal/dashboard/`
Expected: FAIL to build with `undefined: Build`, `undefined: Handler` and others.

- [ ] **Step 3: Write the implementation**

Create `internal/dashboard/status.go`:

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
}

// StoreDoc is the header's store line: size against max_size, free disk.
type StoreDoc struct {
	Bytes          int64  `json:"bytes"`
	MaxBytes       int64  `json:"max_bytes"` // 0 means no limit
	DiskFreeBytes  uint64 `json:"disk_free_bytes"`
	DiskTotalBytes uint64 `json:"disk_total_bytes"`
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
}

// UpstreamDoc is one upstream's state. LastError carries the message the
// upstream client kept, which never holds a credential or a query string
// (spec §11.5).
type UpstreamDoc struct {
	Name        string     `json:"name"`
	BreakerOpen bool       `json:"breaker_open"`
	LastError   string     `json:"last_error,omitempty"`
	LastErrorAt *time.Time `json:"last_error_at,omitempty"`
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
	for _, repo := range reposOf(d, status, snap) {
		seen[repo.Name] = true
		doc.Repos = append(doc.Repos, repoDoc(repo, workers.FiguresOf(snap, repo.Name), byRepo[repo.Name], sinceFlush(live, snap, repo.Name)))
	}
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

Create `internal/dashboard/page.go`:

```go
package dashboard

import (
	_ "embed"
	"fmt"
	"html/template"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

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

// contentSecurityPolicy is the machine-readable form of "works in an air
// gap": the page's own inline style, and nothing else. It is what would catch
// an external font, image or script slipping into the template. Inline SVG is
// part of the document, not a fetch, so nothing has to allow it.
const contentSecurityPolicy = "default-src 'none'; style-src 'unsafe-inline'; base-uri 'none'; " +
	"form-action 'none'; frame-ancestors 'none'"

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
		var b strings.Builder
		if err := page.Execute(&b, build(d, r)); err != nil {
			http.Error(w, "the dashboard could not be rendered", http.StatusInternalServerError)
			return
		}
		h := w.Header()
		h.Set("Content-Type", "text/html; charset=utf-8")
		h.Set("Content-Security-Policy", contentSecurityPolicy)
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
	Version         string
	Uptime          string
	IndexRebuilding bool
	LowDisk         bool
	Store           storeLine
	Downloads       int
	FiguresAt       string
	RefreshSeconds  int
	GuidesURL       string
	Repos           []pageRepo
	Events          []pageEvent
}

type storeLine struct {
	Size      string
	Max       string // "" when there is no limit
	Percent   int    // of max_size, -1 without one
	DiskFree  string
	DiskTotal string
	DiskKnown bool // false before the first snapshot: "free of 0 B" is worse than nothing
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
	Guide                    *pageGuide
	Links                    []pageLink
}

type pageUpstream struct {
	Name, State, Detail string
	Bad                 bool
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
		Version: doc.Version, Uptime: humanDuration(time.Duration(doc.UptimeSeconds) * time.Second),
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
	if doc.FiguresAt != nil {
		p.FiguresAt = doc.FiguresAt.Format(time.RFC3339)
	}

	for _, rd := range doc.Repos {
		pr := pageRepo{
			Name: rd.Name, Format: rd.Format, Unconfigured: !rd.Configured, Downloads: rd.DownloadsInFlight,
			Size: humanBytes(rd.Bytes), Objects: count(rd.Objects), Packages: count(rd.Packages),
			Day: countersLine(rd.Day), Total: countersLine(rd.Total), Top: rd.TopPackages,
		}
		for _, up := range rd.Upstreams {
			// "up" is the state, and a past failure is said as a past failure.
			// An upstream that refused one connection and has not been asked
			// since is not "recovered": nothing recovered, nobody tried. The
			// message itself is in the title, where it does not push the
			// badges of a repo with several upstreams off the line.
			pu := pageUpstream{Name: up.Name, State: "up"}
			if up.BreakerOpen {
				pu.State, pu.Bad = "breaker open", true
			}
			if up.LastError != "" {
				pu.Detail = up.LastError
				when := ""
				if up.LastErrorAt != nil {
					when = " " + up.LastErrorAt.Format(time.RFC3339)
					pu.Detail += " (" + up.LastErrorAt.Format(time.RFC3339) + ")"
				}
				pu.State += " · last error" + when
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
		p.Repos = append(p.Repos, pr)
	}

	for _, e := range doc.Events {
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
	g, err := d.Guides.Render(cfgRepo.Format, env, guides.DataForHost(host, cfgRepo))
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

Create `internal/dashboard/page.tmpl`:

```
<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta http-equiv="refresh" content="{{.RefreshSeconds}}">
<title>KissMirror</title>
<style>
:root {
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
footer { color: var(--dim); font-size: 0.8rem; margin-top: 2rem; }
.events td:first-child { white-space: nowrap; color: var(--dim); font-size: 0.8rem; }
.events tr.warn td:last-child { color: var(--warn); }
/* A long message must wrap inside its column rather than widen the document:
   on a phone the whole page would otherwise scroll sideways. The box scrolls
   too, for the timestamp column, which cannot be broken. */
.events td:last-child { overflow-wrap: anywhere; }
</style>
</head>
<body>
<main>

<header>
  <h1>KissMirror <span>{{.Version}}</span></h1>
  {{if .IndexRebuilding}}<span class="badge warn">index rebuilding</span>{{end}}
  {{if .LowDisk}}<span class="badge warn">low disk: not caching</span>{{end}}
</header>

<section class="facts">
  <div class="fact"><small>uptime</small><b>{{.Uptime}}</b></div>
  <div class="fact"><small>store</small><b>{{.Store.Size}}{{if .Store.Max}} / {{.Store.Max}}{{end}}</b></div>
  {{if ge .Store.Percent 0}}<div class="fact"><small>of max_size</small><b>{{.Store.Percent}} %</b></div>{{end}}
  <div class="fact"><small>disk free</small><b>{{.Store.DiskFree}}{{if .Store.DiskKnown}} of {{.Store.DiskTotal}}{{end}}</b></div>
  <div class="fact"><small>downloads in flight</small><b>{{.Downloads}}</b></div>
  <div class="fact"><small>figures</small><b>{{.FiguresAt}}</b></div>
</section>

{{range .Repos}}
<section class="repo">
  <div class="repo-head">
    <h2>{{.Name}}</h2>
    {{if .Format}}<span class="badge">{{.Format}}</span>{{end}}
    {{if .Unconfigured}}<span class="badge warn">no longer configured</span>{{end}}
    {{range .Upstreams}}<span class="badge{{if .Bad}} warn{{end}}" title="{{.Detail}}">{{.Name}}: {{.State}}</span>{{end}}
    {{if gt .Downloads 0}}<span class="badge">{{.Downloads}} downloading</span>{{end}}
  </div>

  <h3>store</h3>
  <div class="grid">
    <div class="fact"><small>size</small><b>{{.Size}}</b></div>
    <div class="fact"><small>files</small><b>{{.Objects}}</b></div>
    <div class="fact"><small>packages</small><b>{{.Packages}}</b></div>
  </div>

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
{{else}}
<section class="repo"><p class="muted">No repository is enabled.</p></section>
{{end}}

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
  Read-only; every change goes through the admin listener on loopback.
  This page refreshes every {{.RefreshSeconds}} seconds.
  <a href="{{.GuidesURL}}">Integration guides</a> · <a href="/_status">/_status</a> · <a href="/_metrics">/_metrics</a>
</footer>

</main>
</body>
</html>
```

- [ ] **Step 4: Run the tests**

Run: `gofmt -l . ; go vet ./... && CGO_ENABLED=1 go test -race -count=1 ./internal/dashboard/`
Expected: `gofmt` prints nothing, `vet` is silent, PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/dashboard
git commit -m "feat(dashboard): the read-only dashboard and /_status"
```

---

### Task 7: Server: the admin listener, the dashboard routes, the non-repo log line; serve wired

`server.Options` gains `Dashboard` and `Status` (mounted at `/` and `/_status` when set; a nil `Dashboard` keeps the one-line page for `dashboard: false`), `Admin` and `AdminListen` (a second `http.Server` on a second socket, bound by `Listen`, closed at once by `Shutdown`, no TLS, no drain; a warning when the address is not loopback; behind the recoverer, with one log line per request; nothing on the public listener reaches it). Requests that name no repo get one log line (`/_health` and `/_metrics` at debug); `RequestLog` and `ClientAddr` take the trusted-proxies predicate; `ClientAddr` reads `X-Forwarded-For` rightmost-untrusted (the first element from the right that is not a trusted proxy; it must parse as an IP, else the peer is the client). `serve` wires it all: the workers (closed before the index and the store), the admin handler with the cleanup closure, the dashboard and `/_status`, the loopback warning event, the `ready` hook with both addresses.

**Files:**
- Replace: `internal/server/server.go`
- Replace: `internal/server/log.go`
- Replace: `internal/server/middleware.go`
- Replace: `internal/server/writer.go`
- Create: `internal/server/admin.go`
- Replace: `cmd/kissmirror/serve_cmd.go`
- Test: `internal/server/harness_test.go`
- Test: `internal/server/log_test.go`
- Test: `internal/server/admin_test.go`
- Test: `internal/server/dashboard_test.go`
- Test: `internal/server/nonrepo_log_test.go`
- Test: `internal/server/trusted_test.go`
- Test: `cmd/kissmirror/serve_cmd_test.go`

**Interfaces:**
- Consumes: Tasks 2, 4, 5, 6; Plan C's server.
- Produces: `server.Options.Dashboard, Status, Admin http.Handler`, `AdminListen string`; `RequestLog(log, trusted func(remote string) bool)`, `ClientAddr(r, trusted)`, `IsLoopback(addr) bool`, `AdminNotLoopback` (the §11.1 warning sentence, shared with `serve`'s event); `(*Server).AdminAddr() string`; `serveHooks.ready func(addr, adminAddr string)`.

- [ ] **Step 1: Write the failing tests**

Replace `internal/server/harness_test.go`:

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

// all returns the attributes of every record with that message, oldest
// first: what a test asks for when several requests are logged and it wants
// one of them by an attribute rather than by its place in the list.
func (h *logRecorder) all(msg string) []map[string]any {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []map[string]any
	for i := range h.records {
		if h.records[i].Message != msg {
			continue
		}
		attrs := map[string]any{}
		h.records[i].Attrs(func(a slog.Attr) bool {
			attrs[a.Key] = a.Value.Any()
			return true
		})
		out = append(out, attrs)
	}
	return out
}

// rigOptions are what a test changes about the instance under it.
type rigOptions struct {
	WriteGrace time.Duration
	WriteRate  int64
	WriteChunk int64
	Health     func() bool
	TLS        bool
	// TrustedProxies defaults to loopback, because that is where the tests
	// connect from and most of them are about what a proxy in front says. A
	// test about an untrusted peer sets it to an address nothing uses.
	TrustedProxies []string
	// Dashboard, Status and Admin are the handlers of §11.2 and §11.3. The
	// server mounts whatever it is given; what they answer is their packages'
	// business, so the rig passes stubs.
	Dashboard, Status, Admin http.Handler
	AdminListen              string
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
	if o.TrustedProxies == nil {
		o.TrustedProxies = []string{"127.0.0.1", "::1"}
	}
	if err := g.cfg.SetTrustedProxies(o.TrustedProxies); err != nil {
		t.Fatal(err)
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
		Logger: logger, OnRequest: g.record(RequestLog(logger, g.cfg.TrustsProxy)),
	})
	if err != nil {
		t.Fatal(err)
	}
	rawFormat := raw.New(format.Deps{Engine: g.eng, Index: nopIndex{}, Logger: logger})
	guideReg := guides.New()
	for _, tmpl := range rawFormat.Guides() {
		guideReg.Add(rawFormat.Name(), tmpl)
	}
	if o.Admin != nil && o.AdminListen == "" {
		o.AdminListen = "127.0.0.1:0"
	}
	g.srv, err = New(Options{
		Config: g.cfg, Engine: g.eng, Registry: reg, Logger: logger, Guides: guideReg,
		Formats:     map[string]format.Format{config.FormatRaw: rawFormat, "stub": stubFormat{h: &g.stub}},
		Health:      o.Health,
		Dashboard:   o.Dashboard,
		Status:      o.Status,
		Admin:       o.Admin,
		AdminListen: o.AdminListen,
		WriteGrace:  o.WriteGrace, WriteRate: o.WriteRate, WriteChunk: o.WriteChunk,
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

Replace `internal/server/log_test.go`:

```go
package server

import (
	"net"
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
	g.get("/tools/dist/tool.tar.gz?token=secret&v=2", "X-Forwarded-For", "203.0.113.7")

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
		t.Errorf("client %v, want the address the trusted proxy named", attrs["client"])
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

// ClientAddr walks X-Forwarded-For from the right and takes the first element
// no trusted proxy accounts for. A proxy appends the peer it saw, so the
// leftmost element is whatever the client itself sent: taking that would let
// the thing being logged dictate what the log says about it.
func TestClientAddr(t *testing.T) {
	// Two sets: the estate's proxies (10.0.0.0/8, which the peer belongs to),
	// and one that names the peer alone.
	estate := func(remote string) bool { return prefixed(remote, "10.") }
	peerOnly := func(remote string) bool { return prefixed(remote, "10.1.2.3") }
	for _, tc := range []struct {
		name    string
		trusted func(string) bool
		remote  string
		xff     string
		want    string
	}{
		{"no header", estate, "10.1.2.3:4567", "", "10.1.2.3"},
		{"one hop", estate, "10.1.2.3:4567", "203.0.113.7", "203.0.113.7"},
		{"the proxy appended itself", estate, "10.1.2.3:4567", " 203.0.113.7 , 10.0.0.1", "203.0.113.7"},
		{"the inner hop is not trusted here", peerOnly, "10.1.2.3:4567", " 203.0.113.7 , 10.0.0.1", "10.0.0.1"},
		{"the client prepended a name", estate, "10.1.2.3:4567", "evil, 203.0.113.7", "203.0.113.7"},
		{"no address at all", estate, "10.1.2.3:4567", "not-an-ip", "10.1.2.3"},
		{"every element is a trusted proxy", estate, "10.1.2.3:4567", "10.0.0.2, 10.0.0.1", "10.1.2.3"},
		{"an empty element", estate, "10.1.2.3:4567", ",10.0.0.1", "10.1.2.3"},
		{"an interface zone is not the client", peerOnly, "10.1.2.3:4567", "fe80::1%eth0", "fe80::1"},
		{"an untrusted peer decides nothing", estate, "203.0.113.9:1234", "198.51.100.1", "203.0.113.9"},
		{"a peer that is no address", estate, "a-unix-socket", "", "a-unix-socket"},
	} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.RemoteAddr = tc.remote
		if tc.xff != "" {
			r.Header.Set("X-Forwarded-For", tc.xff)
		}
		if got := ClientAddr(r, tc.trusted); got != tc.want {
			t.Errorf("%s (remote %q, xff %q): %q, want %q", tc.name, tc.remote, tc.xff, got, tc.want)
		}
	}
	// Nobody named, nobody believed.
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.RemoteAddr = "10.1.2.3:4567"
	r.Header.Set("X-Forwarded-For", "203.0.113.7")
	if got := ClientAddr(r, nil); got != "10.1.2.3" {
		t.Errorf("without trusted_proxies: %q, want the peer", got)
	}
}

// prefixed is the tests' stand-in for a prefix list: the address with or
// without its port begins with this.
func prefixed(remote, with string) bool {
	if host, _, err := net.SplitHostPort(remote); err == nil {
		remote = host
	}
	return strings.HasPrefix(remote, with)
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

Create `internal/server/admin_test.go`:

```go
package server

import (
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/metrics"
)

// adminStub answers on the admin listener and remembers that it was reached.
func adminStub(reached *bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*reached = true
		io.WriteString(w, `{"ok":true}`)
	})
}

// The admin API is a second listener, not a route: what separates it from the
// internet is which address it binds (spec §11.1).
func TestAdminListenerIsSeparate(t *testing.T) {
	var reached bool
	g := newRig(t, func(o *rigOptions) { o.Admin = adminStub(&reached) })

	addr := g.srv.AdminAddr()
	if addr == "" || addr == g.srv.Addr() {
		t.Fatalf("admin addr %q, public addr %q", addr, g.srv.Addr())
	}
	// The rig's client, like every other request here: http.DefaultClient has
	// no timeout, so a listener that stopped answering would hang the test
	// instead of failing it.
	resp, err := g.client.Get("http://" + addr + "/status")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "ok") {
		t.Fatalf("status %d, body %q", resp.StatusCode, body)
	}
	if !reached {
		t.Error("the admin handler was not reached")
	}
	// And it is nowhere on the public listener.
	if resp, _ := g.get("/status"); resp.StatusCode != http.StatusNotFound {
		t.Errorf("the admin API answers on the public listener: %d", resp.StatusCode)
	}
}

// The operator's own socket gets the same two wrappers as the public one: a
// line per request (spec §11.5 — only purge and invalidate log themselves),
// and a recovered panic instead of a dead process.
func TestAdminRequestsAreLoggedAndRecovered(t *testing.T) {
	g := newRig(t, func(o *rigOptions) {
		o.Admin = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/boom" {
				panic("an admin handler broke")
			}
			io.WriteString(w, `{"ok":true}`)
		})
	})
	base := "http://" + g.srv.AdminAddr()

	resp, err := g.client.Get(base + "/objects?repo=tools")
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()

	var attrs map[string]any
	eventually(t, "the admin request to be logged", func() bool {
		for _, candidate := range g.logs.all("request") {
			if candidate["listener"] == "admin" {
				attrs = candidate
				return true
			}
		}
		return false
	})
	if attrs["path"] != "/objects" || attrs["status"] != int64(200) || attrs["bytes"] != int64(11) {
		t.Errorf("%v: the line must name the path, the status and the bytes", attrs)
	}
	if attrs["method"] != http.MethodGet || attrs["client"] == "" {
		t.Errorf("%v", attrs)
	}

	// A panic is answered, not fatal, and the process is still serving.
	resp, err = g.client.Get(base + "/boom")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusInternalServerError {
		t.Errorf("a panicking admin handler answered %d", resp.StatusCode)
	}
	if resp, err := g.client.Get(base + "/objects"); err != nil {
		t.Errorf("the admin listener died with the panic: %v", err)
	} else {
		resp.Body.Close()
	}
}

// The admin listener closes with the public one, at once: nothing
// load-balances it, so there is nothing to drain.
func TestAdminListenerClosesOnShutdown(t *testing.T) {
	var reached bool
	g := newRig(t, func(o *rigOptions) { o.Admin = adminStub(&reached) })
	addr := g.srv.AdminAddr()

	// The rig's cleanup shuts the server down too and waits for Serve; this
	// one only proves that the admin socket is gone as soon as Shutdown
	// returns, so it does not consume the served channel.
	if err := g.srv.Shutdown(ctx, 0, 5*time.Second); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the admin listener to close", func() bool {
		c, err := net.DialTimeout("tcp", addr, time.Second)
		if err != nil {
			return true
		}
		c.Close()
		return false
	})
}

// Binding the admin API away from loopback is warned about at start: it has
// no authentication, so the address is the whole of its protection.
func TestAdminListenerWarnsWhenItIsNotLoopback(t *testing.T) {
	var reached bool
	logs := &logRecorder{}
	cfg := &config.Config{Listen: "127.0.0.1:0", AdminListen: "0.0.0.0:0"}
	srv, err := New(Options{
		Config: cfg, Registry: metrics.NewRegistry(), Logger: slog.New(logs),
		Admin: adminStub(&reached),
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = srv
	attrs, ok := logs.find(AdminNotLoopback)
	if !ok {
		t.Fatal("no warning about a non-loopback admin listener")
	}
	if attrs["admin_listen"] != "0.0.0.0:0" {
		t.Errorf("admin_listen %v", attrs["admin_listen"])
	}

	// And nothing is said about the default.
	quiet := &logRecorder{}
	if _, err := New(Options{
		Config:   &config.Config{Listen: "127.0.0.1:0", AdminListen: "127.0.0.1:0"},
		Registry: metrics.NewRegistry(), Logger: slog.New(quiet), Admin: adminStub(&reached),
	}); err != nil {
		t.Fatal(err)
	}
	if _, ok := quiet.find(AdminNotLoopback); ok {
		t.Error("a loopback admin listener was warned about")
	}
}

// A handler with nowhere to listen is a wiring mistake, and a silent one: the
// operator would find out by running `kissmirror admin`.
func TestAdminHandlerWithoutAnAddressIsAStartupError(t *testing.T) {
	var reached bool
	_, err := New(Options{
		Config: &config.Config{Listen: "127.0.0.1:0"}, Registry: metrics.NewRegistry(),
		Admin: adminStub(&reached),
	})
	if err == nil || !strings.Contains(err.Error(), "admin_listen") {
		t.Fatalf("err %v", err)
	}
}

// Without a handler there is no second listener at all: an open port that
// answers nothing is worse than no port.
func TestNoAdminHandlerNoListener(t *testing.T) {
	g := newRig(t)
	if addr := g.srv.AdminAddr(); addr != "" {
		t.Fatalf("admin addr %q", addr)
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
```

Create `internal/server/dashboard_test.go`:

```go
package server

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/guides"
)

func textHandler(body string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		io.WriteString(w, body)
	})
}

// The dashboard replaces the one-line page at / (spec §11.3).
func TestDashboardIsServedAtTheRoot(t *testing.T) {
	g := newRig(t, func(o *rigOptions) { o.Dashboard = textHandler("the dashboard") })
	resp, body := g.get("/")
	if resp.StatusCode != http.StatusOK || body != "the dashboard" {
		t.Fatalf("status %d, body %q", resp.StatusCode, body)
	}
}

// `dashboard: false` keeps the one-line page: an instance must still say what
// it is and where its guides are.
func TestWithoutADashboardTheOneLinePageStays(t *testing.T) {
	g := newRig(t)
	resp, body := g.get("/")
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(body, "KissMirror ") || !strings.Contains(body, guides.Path) {
		t.Fatalf("status %d, body %q", resp.StatusCode, body)
	}
}

func TestStatusIsServed(t *testing.T) {
	g := newRig(t, func(o *rigOptions) { o.Status = textHandler(`{"v":1}`) })
	resp, body := g.get("/_status")
	if resp.StatusCode != http.StatusOK || body != `{"v":1}` {
		t.Fatalf("status %d, body %q", resp.StatusCode, body)
	}
}

// Without one it is a reserved path like any other: 404, never a route to
// something else.
func TestStatusWithoutAHandlerIs404(t *testing.T) {
	g := newRig(t)
	if resp, _ := g.get("/_status"); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("status %d", resp.StatusCode)
	}
}
```

Create `internal/server/nonrepo_log_test.go`:

```go
package server

import (
	"log/slog"
	"net/http"
	"testing"

	"github.com/jonhicks/kissmirror/internal/guides"
)

// lines returns the attributes of every "request" record, newest last.
func (h *logRecorder) lines() []map[string]any {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []map[string]any
	for _, r := range h.records {
		if r.Message != "request" {
			continue
		}
		attrs := map[string]any{"__level": r.Level}
		r.Attrs(func(a slog.Attr) bool {
			attrs[a.Key] = a.Value.Any()
			return true
		})
		out = append(out, attrs)
	}
	return out
}

// lineFor returns the last line logged for a path.
func (h *logRecorder) lineFor(path string) (map[string]any, bool) {
	all := h.lines()
	for i := len(all) - 1; i >= 0; i-- {
		if all[i]["path"] == path {
			return all[i], true
		}
	}
	return nil, false
}

// A request that names no repo never reached the engine, so until Plan D it
// was not logged at all. One line per client request (spec §11.5).
func TestNonRepoRequestsAreLogged(t *testing.T) {
	g := newRig(t, func(o *rigOptions) { o.Status = textHandler(`{"v":1}`) })
	for _, path := range []string{"/", "/_metrics", "/_status", guides.Path, "/nope/a"} {
		g.get(path)
	}
	for _, tc := range []struct {
		path   string
		status int64
		level  slog.Level
	}{
		// /_metrics is a scrape, like /_health: a machine asking every fifteen
		// seconds for ever is not news (M7).
		{"/", 200, slog.LevelInfo},
		{"/_metrics", 200, slog.LevelDebug},
		{"/_status", 200, slog.LevelInfo},
		{guides.Path, 200, slog.LevelInfo},
		{"/nope/a", 404, slog.LevelInfo},
	} {
		attrs, ok := g.logs.lineFor(tc.path)
		if !ok {
			t.Errorf("%s was not logged", tc.path)
			continue
		}
		if attrs["status"] != tc.status {
			t.Errorf("%s: status %v, want %d", tc.path, attrs["status"], tc.status)
		}
		if attrs["__level"] != tc.level {
			t.Errorf("%s: level %v, want %v", tc.path, attrs["__level"], tc.level)
		}
		if attrs["method"] != http.MethodGet || attrs["client"] == nil || attrs["duration_ms"] == nil {
			t.Errorf("%s: %v", tc.path, attrs)
		}
		// Neither repo nor result: that is what "this named no repo" looks
		// like, and the engine's own lines carry both.
		if _, ok := attrs["repo"]; ok {
			t.Errorf("%s: the line carries a repo", tc.path)
		}
	}
}

// /_health is polled every few seconds by a load balancer and /_metrics every
// fifteen by Prometheus: at info the two would be the whole log.
func TestHealthAndMetricsAreLoggedAtDebug(t *testing.T) {
	g := newRig(t)
	for _, path := range []string{"/_health", "/_metrics"} {
		g.get(path)
		attrs, ok := g.logs.lineFor(path)
		if !ok {
			t.Fatalf("%s was not logged", path)
		}
		if attrs["__level"] != slog.LevelDebug {
			t.Fatalf("%s: level %v, want debug", path, attrs["__level"])
		}
	}
}

// A repo's request is the engine's line, with its repo and its cache result.
// It must not be logged twice.
func TestARepoRequestIsLoggedOnce(t *testing.T) {
	g := newRig(t)
	g.serveFile("/a.txt", "x")
	g.get("/tools/a.txt")
	eventually(t, "the request to be logged", func() bool { return g.requestLines() > 0 })
	if n := g.requestLines(); n != 1 {
		t.Fatalf("%d lines for one request", n)
	}
	attrs, _ := g.logs.lineFor("/tools/a.txt")
	if attrs["repo"] != "tools" || attrs["result"] == nil {
		t.Errorf("the engine's line is missing its repo or result: %v", attrs)
	}
}

// The bytes of the answer are in the line: a scrape that is suddenly empty,
// or a dashboard that renders nothing, is visible.
func TestTheNonRepoLineCountsTheBytes(t *testing.T) {
	g := newRig(t)
	_, body := g.get("/")
	attrs, ok := g.logs.lineFor("/")
	if !ok {
		t.Fatal("/ was not logged")
	}
	if attrs["bytes"] != int64(len(body)) {
		t.Fatalf("bytes %v, want %d", attrs["bytes"], len(body))
	}
}
```

Create `internal/server/trusted_test.go`:

```go
package server

import (
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/guides"
)

// X-Forwarded-For is believed only from a peer the operator named. The tests
// connect from loopback, so the two cases are "loopback is trusted" and "it
// is not".
func TestRequestLogHonoursTrustedProxies(t *testing.T) {
	g := newRig(t)
	g.serveFile("/a.txt", "x")
	g.get("/tools/a.txt", "X-Forwarded-For", "203.0.113.7")
	var attrs map[string]any
	eventually(t, "the request to be logged", func() bool {
		var ok bool
		attrs, ok = g.logs.find("request")
		return ok
	})
	if attrs["client"] != "203.0.113.7" {
		t.Errorf("client %v, want the header's value from a trusted proxy", attrs["client"])
	}
	if remote, _ := attrs["remote"].(string); remote == "" || remote == "203.0.113.7" {
		t.Errorf("remote %v: the connection's own address is logged beside the header's", attrs["remote"])
	}
}

// Without trusted_proxies nobody is a proxy: a client cannot decide what the
// log says about it, and a log that the thing it records can dictate is not
// evidence.
func TestRequestLogIgnoresAnUntrustedForwardedFor(t *testing.T) {
	g := newRig(t, func(o *rigOptions) { o.TrustedProxies = []string{"198.51.100.0/24"} })
	g.serveFile("/a.txt", "x")
	g.get("/tools/a.txt", "X-Forwarded-For", "203.0.113.7")
	var attrs map[string]any
	eventually(t, "the request to be logged", func() bool {
		var ok bool
		attrs, ok = g.logs.find("request")
		return ok
	})
	client, _ := attrs["client"].(string)
	if client == "203.0.113.7" {
		t.Fatalf("an untrusted client named itself: %v", attrs)
	}
	if !strings.HasPrefix(client, "127.0.0.1") && !strings.HasPrefix(client, "::1") {
		t.Errorf("client %q, want the connection's own address", client)
	}
	// With nothing to compare against there is no second address to log.
	if _, ok := attrs["remote"]; ok {
		t.Errorf("remote %v: it would only repeat client", attrs["remote"])
	}
}

// The guides print URLs a whole organisation copies, so the same rule decides
// their host (spec §11.7).
func TestGuidesHonourTrustedProxies(t *testing.T) {
	g := newRig(t)
	_, body := g.get(guides.Path+"tools/curl", "X-Forwarded-Host", "mirror.corp", "X-Forwarded-Proto", "https")
	if !strings.Contains(body, "https://mirror.corp") {
		t.Errorf("a trusted proxy's host did not reach the guide:\n%s", body)
	}

	g2 := newRig(t, func(o *rigOptions) { o.TrustedProxies = []string{"198.51.100.0/24"} })
	_, body = g2.get(guides.Path+"tools/curl", "X-Forwarded-Host", "evil.example")
	if strings.Contains(body, "evil.example") {
		t.Errorf("an untrusted peer decided what the guide tells users to configure:\n%s", body)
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
	cfg := filepath.Join(t.TempDir(), "kissmirror.yaml")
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

Run: `go test -count=1 ./internal/server/ ./cmd/kissmirror/`
Expected: FAIL to build with `unknown field Dashboard in struct literal`, `srv.AdminAddr undefined` and others.

- [ ] **Step 3: Write the implementation**

Replace `internal/server/server.go`:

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

	// admin is the second listener of spec §11.1. It carries no TLS and is
	// not drained: it is the operator's own socket on loopback, and an
	// operator who stops the process is not waiting for their own request to
	// be load-balanced away.
	adminAddr string
	adminSrv  *http.Server
	adminOnce sync.Once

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
		trusted: o.Config.TrustsProxy,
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
	s.handler = s.instrument(s.recoverer(s.router(routes{
		repos: repos, guides: guideHandler, registry: o.Registry,
		dashboard: o.Dashboard, status: o.Status,
	})))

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
	return s, nil
}

// Handler is the whole stack, from the front door's ResponseWriter to the
// formats. Tests and later steps that serve it themselves use it; Serve uses
// the same value.
func (s *Server) Handler() http.Handler { return s.handler }

// routes is what the router dispatches to.
type routes struct {
	repos             map[string]http.Handler
	guides            http.Handler
	registry          *metrics.Registry
	dashboard, status http.Handler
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
			default:
				http.NotFound(w, r)
			}
		default:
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
		case <-done:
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

Replace `internal/server/log.go`:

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
// trusted decides whether the connection's X-Forwarded-For may name the
// client (`trusted_proxies`); nil trusts nobody, which is the default.
func RequestLog(log *slog.Logger, trusted func(remote string) bool) func(*http.Request, string, cache.Outcome, time.Duration) {
	return func(r *http.Request, repo string, o cache.Outcome, took time.Duration) {
		result := string(o.Result)
		if result == "" {
			// A refused method or a client that left has no result; the
			// histogram labels it the same way (spec §6.8).
			result = "none"
		}
		client := ClientAddr(r, trusted)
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
		// Whenever a header replaced the client address, the connection's own
		// address is logged beside it: even from a trusted proxy the header is
		// a claim the proxy passed on, so the log keeps who really connected.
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

// ClientAddr is the client as the logs name it: the rightmost element of
// X-Forwarded-For that no trusted proxy accounts for, when the connection
// itself comes from a trusted proxy; the connection's own address otherwise.
// The port is dropped; it says nothing and changes every request.
//
// Rightmost-untrusted, not leftmost: a proxy *appends* the peer it saw, so a
// client that sends a header of its own puts its string at the front of the
// list. Taking the first element would let the thing being recorded dictate
// what the log says about it — exactly what `trusted_proxies` exists to
// prevent. Walking from the right and stopping at the first element no
// trusted proxy vouches for yields the address the innermost trusted hop
// really saw, however much the client prepended.
//
// The value must parse as an IP address; anything else — and any element left
// of something that does not parse — is a claim rather than an address, and
// the peer is used instead. An IPv6 zone is dropped: it names an interface of
// the machine that wrote it, not the client.
//
// trusted is asked about the connection's own address and about each element
// (`trusted_proxies`). A nil trusted trusts nobody, which is the default of
// spec §11.5 and the only safe one for an anonymous listener.
func ClientAddr(r *http.Request, trusted func(remote string) bool) string {
	peer := RemoteAddr(r)
	if trusted == nil || !trusted(r.RemoteAddr) {
		return peer
	}
	hops := strings.Split(r.Header.Get("X-Forwarded-For"), ",")
	for i := len(hops) - 1; i >= 0; i-- {
		hop := strings.TrimSpace(hops[i])
		if zone := strings.IndexByte(hop, '%'); zone >= 0 {
			hop = hop[:zone]
		}
		if hop == "" {
			continue
		}
		if trusted(hop) {
			continue
		}
		if net.ParseIP(hop) == nil {
			// Whatever a client wrote. Nothing to its left can be believed
			// either: the list is only as good as its rightmost real hop.
			break
		}
		return hop
	}
	return peer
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

Replace `internal/server/middleware.go`:

```go
package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"runtime/debug"
	"sync/atomic"
	"time"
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

// dispatchKey carries the flag the router raises when a request reached a
// repo. The engine logs those, with the repo and the cache result; instrument
// logs the rest, and the flag is how it tells them apart.
type dispatchKey struct{}

// dispatched marks a request as answered by a repo's format.
func dispatched(r *http.Request) {
	if p, ok := r.Context().Value(dispatchKey{}).(*atomic.Bool); ok {
		p.Store(true)
	}
}

// instrument wraps every request in the front door's ResponseWriter, so that
// the status, the bytes and the write deadline are the same for every
// endpoint, formats included; it remembers the path the client asked for; and
// it writes the log line of every request that named no repo.
//
// Until Plan D those requests were silent, because the log was the engine's
// hook and nothing but a repo reaches the engine. An operator debugging a 404
// on /_guides/, a scrape that never arrives or a dashboard nobody can load
// had nothing to read (spec §11.5: one line per client request).
func (s *Server) instrument(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var toRepo atomic.Bool
		ctx := context.WithValue(r.Context(), origPathKey{}, r.URL.Path)
		ctx = context.WithValue(ctx, dispatchKey{}, &toRepo)
		r = r.WithContext(ctx)
		cw := newWriter(w, s.grace, s.rate, s.chunk)
		// net/http does not clear a write deadline between two requests of
		// the same connection, and it flushes the end of the response after
		// the handler returns: the deadline is set once more here, so that
		// neither that flush nor the next request inherits a deadline this
		// one set for a large write long ago.
		defer cw.deadline(0)
		started := time.Now()
		next.ServeHTTP(cw, r)
		if !toRepo.Load() {
			s.logRequest(r, cw, time.Since(started))
		}
	})
}

// logRequest writes the one line of a request that named no repo. /_health
// and /_metrics are polled every few seconds by a load balancer and by
// Prometheus, so they go to debug: a machine that asks the same question for
// ever is not news, and four info lines a minute for the life of the process
// would bury the ones that are. Anything else is a person, and goes to info.
func (s *Server) logRequest(r *http.Request, cw *writer, took time.Duration) {
	level := slog.LevelInfo
	switch r.URL.Path {
	case "/_health", "/_metrics":
		level = slog.LevelDebug
	}
	status := cw.status
	if status == 0 {
		// A handler that wrote nothing: net/http sends 200 when the body is
		// empty, and that is what the client saw.
		status = http.StatusOK
	}
	client := ClientAddr(r, s.trusted)
	attrs := []any{
		"method", r.Method,
		"path", boundedPath(r),
		"status", status,
		"bytes", cw.n,
		"duration_ms", float64(took.Microseconds()) / 1000,
		"client", client,
	}
	if remote := RemoteAddr(r); remote != client {
		attrs = append(attrs, "remote", remote)
	}
	// The same message as the engine's line, with neither repo nor result:
	// that is what "this request named no repo" looks like in the log.
	s.log.Log(r.Context(), level, "request", attrs...)
}

// recoverer keeps one broken request from taking the process with it.
//
// http.ErrAbortHandler is re-panicked untouched: the engine drops a
// connection that way on purpose, when a body could not be delivered whole
// and the client must see a broken transfer rather than a short file
// (spec §6.6). net/http understands that panic and says nothing about it.
func (s *Server) recoverer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			v := recover()
			if v == nil {
				return
			}
			if err, ok := v.(error); ok && errors.Is(err, http.ErrAbortHandler) {
				panic(v)
			}
			s.log.Error("panic while answering a request",
				"method", r.Method, "path", boundedPath(r), "client", ClientAddr(r, s.trusted),
				"panic", v, "stack", string(debug.Stack()))
			if cw, ok := w.(interface{ wrote() bool }); ok && cw.wrote() {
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

Replace `internal/server/writer.go`:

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

// wrote says that the header is already gone, which is what the recoverer
// asks before deciding whether it can still send a 500. The admin listener's
// own writer answers the same question.
func (w *writer) wrote() bool { return w.status != 0 }
```

Create `internal/server/admin.go`:

```go
package server

import (
	"errors"
	"net"
	"net/http"
	"time"
)

// The admin listener of spec §11.1. It is a second http.Server on a second
// listener rather than a route of the public one, because what separates the
// two is the socket: the admin API has no authentication in step 1, so the
// only thing standing between it and the internet is which address it binds.
// A route could be reached by anyone who reaches the public port.
//
// It carries no TLS (loopback, and a certificate for 127.0.0.1 is a fiction)
// and it is not drained (nothing load-balances it).

// AdminNotLoopback is the warning of spec §11.1. It is exported because
// `serve` records the same finding as an event, word for word: two sentences
// for one condition would eventually disagree.
const AdminNotLoopback = "the admin listener is not on loopback and the admin API has no authentication: " +
	"anyone who reaches this address can purge the cache"

// setUpAdmin builds the second server when there is a handler and an address
// for it, and warns when that address is not loopback.
func (s *Server) setUpAdmin(o Options) error {
	if o.Admin == nil {
		return nil
	}
	addr := o.AdminListen
	if addr == "" {
		addr = o.Config.AdminListen
	}
	if addr == "" {
		// A handler with nowhere to listen is a wiring mistake, and a silent
		// one: the operator would find out by running `kissmirror admin`.
		return errNoAdminAddr
	}
	if !IsLoopback(addr) {
		s.log.Warn(AdminNotLoopback, "admin_listen", addr)
	}
	s.adminAddr = addr
	s.adminSrv = &http.Server{
		// The same two wrappers the public listener has: a panic in an admin
		// handler must not take the process with it, and the operator's own
		// socket is at least as worth a log line as the anonymous one — only
		// purge and invalidate log themselves, so `ls`, `search` and `status`
		// would otherwise leave no trace at all.
		Handler:           s.recoverer(s.logAdmin(o.Admin)),
		ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout:       readTimeout,
		IdleTimeout:       idleTimeout,
		ErrorLog:          errorLog(s.log),
	}
	return nil
}

// logAdmin writes the one line per request of spec §11.5 for the admin
// listener. It carries listener=admin, so that an operator's own call is
// never read as a client's; only purge and invalidate log themselves, so
// without this `ls`, `search` and `status` leave no trace at all.
//
// The client is the connection's address and nothing else: this socket is on
// loopback and has no reverse proxy in front of it to believe.
func (s *Server) logAdmin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		aw := &adminWriter{ResponseWriter: w}
		started := time.Now()
		next.ServeHTTP(aw, r)
		status := aw.status
		if status == 0 {
			// A handler that wrote nothing: net/http sends 200 with an empty
			// body, and that is what the caller saw.
			status = http.StatusOK
		}
		s.log.Info("request", "listener", "admin", "method", r.Method, "path", boundedPath(r),
			"status", status, "bytes", aw.n,
			"duration_ms", float64(time.Since(started).Microseconds())/1000,
			"client", RemoteAddr(r))
	})
}

// adminWriter records the status and the bytes of one admin answer. The
// public listener's own writer is not used here: it carries the rolling write
// deadline of a large transfer, and this API answers small JSON documents.
type adminWriter struct {
	http.ResponseWriter
	status int
	n      int64
}

func (w *adminWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *adminWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	n, err := w.ResponseWriter.Write(b)
	w.n += int64(n)
	return n, err
}

// wrote says that the header is already gone, which is what the recoverer
// asks before deciding whether it can still send a 500.
func (w *adminWriter) wrote() bool { return w.status != 0 }

// AdminAddr is the bound address of the admin listener, empty when there is
// none or before Listen.
func (s *Server) AdminAddr() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.adminLn == nil {
		return ""
	}
	return s.adminLn.Addr().String()
}

// closeAdmin stops the admin listener at once. It is called from Shutdown,
// from Serve's own cleanup and from the context watcher, so it is idempotent.
func (s *Server) closeAdmin() {
	s.mu.Lock()
	srv := s.adminSrv
	s.mu.Unlock()
	if srv == nil {
		return
	}
	s.adminOnce.Do(func() { srv.Close() })
}

// IsLoopback reports whether a listen address is reachable only from this
// host: an explicit loopback address, or a host name that resolves to
// loopback alone. An address with no host — ":8081" — is every interface,
// which is not loopback.
//
// It is exported because `serve` records the same finding as an event, and
// two answers to "is this loopback?" would eventually disagree.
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

// errNoAdminAddr is the wiring mistake above.
var errNoAdminAddr = errors.New("server: an admin handler was given without an address to listen on (set admin_listen, or Options.AdminListen)")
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
	"strings"
	"syscall"
	"time"

	"github.com/jonhicks/kissmirror/internal/admin"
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
		Logger: log, OnRequest: server.RequestLog(log, cfg.TrustsProxy),
	})
	if err != nil {
		return err
	}
	defer eng.Close()

	formats := newFormats(format.Deps{Engine: eng, Index: ix, Logger: log, Events: events, Now: time.Now})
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
	statusHandler := dashboard.StatusHandler(deps)
	// `dashboard: false` replaces the page with the server's one-line text
	// page; /_status is not a page and stays either way, because it is what
	// `admin status` and any monitoring read (spec §11.1, §11.3).
	var pageHandler http.Handler
	if cfg.Dashboard {
		pageHandler = dashboard.Handler(deps)
	}

	adminHandler := admin.Handler(admin.Deps{
		Config: cfg, Store: st, Index: ix, Engine: eng, Status: statusHandler,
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

	srv, err := server.New(server.Options{
		Config: cfg, Engine: eng, Formats: formats, Guides: guideReg,
		Registry: reg, Logger: log,
		Health:    func() bool { return writable(st) },
		Now:       time.Now,
		Dashboard: pageHandler,
		Status:    statusHandler,
		Admin:     adminHandler,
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
	if !server.IsLoopback(cfg.AdminListen) {
		// The log line above says where it is; this one is what the dashboard
		// shows, because an admin API reachable from the network is the one
		// configuration mistake that hands the cache to anyone (spec §11.1).
		// The sentence is the server's own, word for word: two of them for one
		// condition would eventually disagree.
		events.Add(metrics.Event{Level: "warn", Message: server.AdminNotLoopback})
	}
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

Run: `gofmt -l . ; go vet ./... && CGO_ENABLED=1 go test -race -count=5 ./internal/server/ ./cmd/kissmirror/`
Expected: `gofmt` prints nothing, `vet` is silent, PASS.

- [ ] **Step 5: Commit**

```bash
git add cmd/kissmirror/serve_cmd.go cmd/kissmirror/serve_cmd_test.go internal/server internal/server/harness_test.go internal/server/log.go internal/server/log_test.go internal/server/middleware.go internal/server/server.go internal/server/writer.go
git commit -m "feat(server,cmd): the admin listener, the dashboard and /_status routes, the non-repo log line; serve wires the workers"
```

---

### Task 8: The admin CLI and packaging

`kissmirror admin status|ls|search|purge|invalidate|cleanup` with `--admin URL` (default from the configuration's `admin_listen`), `--config` and `--walk`; `status` and `cleanup` print the instance's JSON, `ls` and `search` a table; a 503 says to retry or pass `--walk`. `contrib/systemd/kissmirror.service` runs the binary as its own user with the data directory on `/var/lib/kissmirror` (a drop-in adds `--config`), `contrib/docker/Dockerfile` builds a scratch image whose `/data` volume is writable by the runtime user, `contrib/grafana/kissmirror.json` is one dashboard over every §11.4 family. The contrib test checks the three files against a running instance's `/_metrics` and by shape.

**Files:**
- Create: `cmd/kissmirror/admin_cmd.go`
- Create: `contrib/systemd/kissmirror.service`
- Create: `contrib/docker/Dockerfile`
- Create: `contrib/grafana/kissmirror.json`
- Test: `cmd/kissmirror/admin_cmd_test.go`
- Test: `cmd/kissmirror/contrib_test.go`

**Interfaces:**
- Consumes: Task 5 (`admin.Client`), Task 7.
- Produces: the `admin` command; `contrib/systemd/kissmirror.service`, `contrib/docker/Dockerfile`, `contrib/grafana/kissmirror.json`.

- [ ] **Step 1: Write the failing tests**

Create `cmd/kissmirror/admin_cmd_test.go`:

```go
package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/index"
)

// adminRun runs `kissmirror admin …` against a running instance.
func adminRun(t *testing.T, in *instance, args ...string) (int, string, string) {
	t.Helper()
	return runCLI(append([]string{"admin", "--admin", "http://" + in.adminAddr}, args...)...)
}

// The whole of §11.2 against a real instance: the CLI is a client of the
// admin API, and the API is the running instance's own engine, index and
// store.
func TestAdminAgainstARunningInstance(t *testing.T) {
	up := upstreamServing(t, map[string]string{
		"/dist/a-1.0.tgz": "aaaa",
		"/dist/a-2.0.tgz": "bbbbb",
		"/notes/read.txt": "c",
	})
	in := startServe(t, t.TempDir(), up.URL)
	for _, p := range []string{"/tools/dist/a-1.0.tgz", "/tools/dist/a-2.0.tgz", "/tools/notes/read.txt"} {
		if resp, _ := in.get(p); resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s: %d", p, resp.StatusCode)
		}
	}
	// The objects are committed and indexed by the time `ls` sees all three.
	var listing string
	eventually(t, "the objects to be indexed", func() bool {
		code, out, _ := adminRun(t, in, "ls", "tools")
		listing = out
		return code == 0 && strings.Count(out, "tools") >= 3
	})
	for _, want := range []string{"REPO", "dist/a-1.0.tgz", "notes/read.txt", "3 objects"} {
		if !strings.Contains(listing, want) {
			t.Errorf("ls: no %q in\n%s", want, listing)
		}
	}

	// A glob narrows it.
	code, out, errs := adminRun(t, in, "ls", "tools", "dist/*")
	if code != 0 || !strings.Contains(out, "2 objects") || strings.Contains(out, "read.txt") {
		t.Fatalf("ls glob: code %d\n%s\n%s", code, out, errs)
	}

	// search finds by key.
	if code, out, _ := adminRun(t, in, "search", "read"); code != 0 || !strings.Contains(out, "notes/read.txt") {
		t.Fatalf("search: code %d\n%s", code, out)
	}

	// status prints the /_status document, indented.
	code, out, errs = adminRun(t, in, "status")
	if code != 0 {
		t.Fatalf("status: code %d\n%s", code, errs)
	}
	var doc struct {
		V     int `json:"v"`
		Repos []struct {
			Name string `json:"name"`
		} `json:"repos"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("status is not JSON: %v\n%s", err, out)
	}
	if doc.V != 1 || len(doc.Repos) != 1 || doc.Repos[0].Name != "tools" {
		t.Errorf("status: %+v", doc)
	}

	// invalidate keeps the bytes; the file is still served.
	if code, out, _ := adminRun(t, in, "invalidate", "tools", "dist/*"); code != 0 || !strings.Contains(out, "2 objects") {
		t.Fatalf("invalidate: code %d\n%s", code, out)
	}
	if resp, body := in.get("/tools/dist/a-1.0.tgz"); resp.StatusCode != http.StatusOK || body != "aaaa" {
		t.Fatalf("after invalidate: status %d, body %q", resp.StatusCode, body)
	}

	// cleanup runs a pass now and prints its report. The report is part of
	// the API's contract, so it is snake_case like everything else it
	// answers, not the spelling of a Go struct.
	code, out, errs = adminRun(t, in, "cleanup")
	if code != 0 || !strings.Contains(out, `"reason": "admin"`) {
		t.Fatalf("cleanup: code %d\n%s\n%s", code, out, errs)
	}
	for _, bad := range []string{`"Reason"`, `"Deleted"`, `"ByRule"`, `"Failed"`} {
		if strings.Contains(out, bad) {
			t.Errorf("the cleanup report carries a Go field name %s:\n%s", bad, out)
		}
	}

	// purge deletes; what it deleted is gone from the listing.
	code, out, errs = adminRun(t, in, "purge", "tools", "dist/*")
	if code != 0 || !strings.Contains(out, "2 objects deleted") {
		t.Fatalf("purge: code %d\n%s\n%s", code, out, errs)
	}
	if code, out, _ := adminRun(t, in, "ls", "tools"); code != 0 || strings.Contains(out, "dist/") {
		t.Fatalf("after purge: code %d\n%s", code, out)
	}
	// And the file is fetched again rather than served from a hole.
	if resp, body := in.get("/tools/dist/a-1.0.tgz"); resp.StatusCode != http.StatusOK || body != "aaaa" {
		t.Fatalf("after purge: status %d, body %q", resp.StatusCode, body)
	}
}

// --all is spelled out; a purge with neither a glob nor --all is a usage
// error, not an emptied repo.
func TestAdminPurgeAll(t *testing.T) {
	up := upstreamServing(t, map[string]string{"/a.txt": "x"})
	in := startServe(t, t.TempDir(), up.URL)
	in.get("/tools/a.txt")
	eventually(t, "the object to be indexed", func() bool {
		_, out, _ := adminRun(t, in, "ls", "tools")
		return strings.Contains(out, "a.txt")
	})
	if code, _, _ := adminRun(t, in, "purge", "tools"); code != 2 {
		t.Fatalf("purge without a glob: code %d, want a usage error", code)
	}
	if code, out, _ := adminRun(t, in, "purge", "tools", "--all"); code != 0 || !strings.Contains(out, "1 objects deleted") {
		t.Fatalf("purge --all: code %d\n%s", code, out)
	}
}

// The admin URL comes from the configuration when --admin is not given, so
// that the command works with no flags on the machine that runs the instance.
func TestAdminReadsAdminListenFromTheConfiguration(t *testing.T) {
	up := upstreamServing(t, nil)
	in := startServe(t, t.TempDir(), up.URL)
	// The instance bound port 0, so the configuration's admin_listen names a
	// port nothing is on: the call must fail at the connection, which proves
	// that the address came from the file and not from a default.
	code, _, errs := runCLI("admin", "--config", in.configPath, "status")
	if code != 1 || !strings.Contains(errs, "127.0.0.1:0") {
		t.Fatalf("code %d, stderr %q", code, errs)
	}
}

func TestAdminUsage(t *testing.T) {
	for _, args := range [][]string{
		{"admin"},
		{"admin", "nope"},
		{"admin", "status", "extra"},
		{"admin", "ls"},
		{"admin", "search"},
		{"admin", "invalidate"},
		{"admin", "--nope"},
	} {
		if code, _, _ := runCLI(args...); code != 2 {
			t.Errorf("%v: code %d, want 2", args, code)
		}
	}
	// The two things about the flags that are not obvious from their names:
	// --walk does nothing for cleanup, and `ls` is bounded by default.
	_, _, usage := runCLI("admin")
	for _, want := range []string{"cleanup ignores it", "default 1000", "0 lists every row"} {
		if !strings.Contains(usage, want) {
			t.Errorf("the usage text does not say %q:\n%s", want, usage)
		}
	}
}

// `admin ls` is bounded by default: a repo of a million objects must not be
// printed whole because the operator typed two words.
func TestAdminLsIsBoundedByDefault(t *testing.T) {
	var asked []string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.URL.Query().Get("limit"))
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"source":"index","count":0,"objects":[]}`))
	}))
	defer api.Close()

	if code, _, errs := runCLI("admin", "--admin", api.URL, "ls", "tools"); code != 0 {
		t.Fatalf("code %d: %s", code, errs)
	}
	if code, _, errs := runCLI("admin", "--admin", api.URL, "ls", "tools", "--limit", "0"); code != 0 {
		t.Fatalf("code %d: %s", code, errs)
	}
	// The second call asks for no limit at all: 0 is "every row".
	if len(asked) != 2 || asked[0] != strconv.Itoa(defaultRows) || asked[1] != "" {
		t.Errorf("the limits asked for were %q, want %d then none", asked, defaultRows)
	}
}

func TestHumanBytesOfTheCLI(t *testing.T) {
	for _, tc := range []struct {
		n    int64
		want string
	}{{0, "0 B"}, {1024, "1.0 KiB"}, {100 << 20, "100 MiB"}, {3 << 30, "3.0 GiB"}} {
		if got := humanBytes(tc.n); got != tc.want {
			t.Errorf("humanBytes(%d) = %q, want %q", tc.n, got, tc.want)
		}
	}
}

// An instance whose index cannot be opened serves every request as usual and
// refuses every administrative enumeration with one 503 and one sentence —
// `cleanup` included, which is the pass that would otherwise evict by an
// index that describes a fraction of the store. The message the command adds
// names its own flag: the instance says "walk=1", which is a query parameter
// nobody types.
func TestAdminReportsAnIndexThatIsBeingRebuilt(t *testing.T) {
	up := upstreamServing(t, map[string]string{"/a.txt": "x"})
	data := t.TempDir()
	// One run makes the data directory, so that the store accepts it; then a
	// directory is left where the index file was. It cannot be opened, and it
	// is not the unreadable-file case the index repairs by itself.
	startServe(t, data, up.URL).stop()
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if err := os.RemoveAll(filepath.Join(data, index.FileName+suffix)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(data, index.FileName), 0o755); err != nil {
		t.Fatal(err)
	}
	in := startServe(t, data, up.URL)
	if resp, body := in.get("/tools/a.txt"); resp.StatusCode != http.StatusOK || body != "x" {
		t.Fatalf("serving must not depend on the index: %d %q", resp.StatusCode, body)
	}
	for _, args := range [][]string{{"cleanup"}, {"ls", "tools"}, {"purge", "tools", "--all"}} {
		code, _, errs := adminRun(t, in, args...)
		if code != 1 {
			t.Errorf("admin %v: code %d, want 1\n%s", args, code, errs)
		}
		if !strings.Contains(errs, "rebuilt") {
			t.Errorf("admin %v: %q does not say the index is being rebuilt", args, errs)
		}
		if !strings.Contains(errs, "--walk") {
			t.Errorf("admin %v: %q does not name the command's own flag", args, errs)
		}
	}
}
```

Create `cmd/kissmirror/contrib_test.go`:

```go
package main

import (
	"encoding/json"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// publishedFamilies is the registry itself, not a copy of it: `serve` builds
// one through the constructors of internal/{cache,upstream,workers,index} and
// registerBuildInfo, and /_metrics is that registry's WriteText, so the
// `# TYPE kissmirror_…` lines are every family this binary publishes. Both
// dashboard tests below read their list from here rather than from a
// hand-written one, so a family added to the code is a failing test instead of
// a panel nobody noticed was missing (spec §11.4).
func publishedFamilies(t *testing.T) map[string]bool {
	t.Helper()
	up := upstreamServing(t, nil)
	in := startServe(t, t.TempDir(), up.URL)
	resp, body := in.get("/_metrics")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("metrics: status %d", resp.StatusCode)
	}
	families := map[string]bool{}
	for _, line := range strings.Split(body, "\n") {
		if !strings.HasPrefix(line, "# TYPE kissmirror_") {
			continue
		}
		if f := strings.Fields(line); len(f) >= 3 {
			families[f[2]] = true
		}
	}
	// A floor, not a list: the names are the registry's, but a coverage test
	// whose list came back nearly empty would pass without checking anything.
	// Spec §11.4 has 22 families; more is fine, fewer is a family that went
	// away and a dashboard panel that now draws nothing.
	if len(families) < 22 {
		t.Fatalf("the registry published %d families, spec §11.4 lists 22:\n%s", len(families), body)
	}
	return families
}

// The packaged Grafana dashboard is only useful if it asks for metrics this
// binary actually publishes. A renamed family would otherwise be found by an
// operator staring at an empty graph, months later (spec §11.4, §11.6).
func TestGrafanaDashboardNamesOnlyRealMetrics(t *testing.T) {
	published := publishedFamilies(t)

	b, err := os.ReadFile("../../contrib/grafana/kissmirror.json")
	if err != nil {
		t.Fatal(err)
	}
	// A histogram is published as one family and queried with the _bucket,
	// _sum and _count series Prometheus derives from it.
	suffixes := []string{"_bucket", "_sum", "_count"}
	var missing []string
	seen := map[string]bool{}
	for _, m := range regexp.MustCompile(`kissmirror_[a-z0-9_]+`).FindAllString(string(b), -1) {
		name := m
		for _, s := range suffixes {
			if strings.HasSuffix(name, s) && published[strings.TrimSuffix(name, s)] {
				name = strings.TrimSuffix(name, s)
				break
			}
		}
		if published[name] || seen[m] {
			continue
		}
		seen[m] = true
		missing = append(missing, m)
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		names := make([]string, 0, len(published))
		for n := range published {
			names = append(names, n)
		}
		sort.Strings(names)
		t.Fatalf("the Grafana dashboard names metrics this binary does not publish: %v\npublished: %v", missing, names)
	}
}

// Every family of spec §11.4 should be on the dashboard: one that is
// published and graphed nowhere is a figure nobody will look at. The list is
// the registry's, so adding a family to the code and no panel for it fails
// here rather than being discovered by whoever goes looking for the graph.
func TestGrafanaDashboardCoversEveryFamily(t *testing.T) {
	b, err := os.ReadFile("../../contrib/grafana/kissmirror.json")
	if err != nil {
		t.Fatal(err)
	}
	json := string(b)
	families := make([]string, 0, 32)
	for family := range publishedFamilies(t) {
		families = append(families, family)
	}
	sort.Strings(families)
	for _, family := range families {
		if !strings.Contains(json, family) {
			t.Errorf("the Grafana dashboard graphs nothing from %s", family)
		}
	}
}

// The dashboard is 1 200 lines of JSON that nothing else reads: a panel whose
// query was lost in an edit (or in a transcription of this file into a plan)
// imports cleanly and draws an empty graph. This is the structural check the
// two tests above cannot make from the text alone.
func TestGrafanaDashboardIsWellFormed(t *testing.T) {
	b, err := os.ReadFile("../../contrib/grafana/kissmirror.json")
	if err != nil {
		t.Fatal(err)
	}
	var dash struct {
		UID           string `json:"uid"`
		Title         string `json:"title"`
		SchemaVersion int    `json:"schemaVersion"`
		Panels        []struct {
			ID      int    `json:"id"`
			Type    string `json:"type"`
			Title   string `json:"title"`
			GridPos struct {
				H, W int
			} `json:"gridPos"`
			Targets []struct {
				Expr string `json:"expr"`
			} `json:"targets"`
		} `json:"panels"`
	}
	if err := json.Unmarshal(b, &dash); err != nil {
		t.Fatalf("contrib/grafana/kissmirror.json is not valid JSON: %v", err)
	}
	if dash.UID == "" || dash.Title == "" || dash.SchemaVersion == 0 {
		t.Errorf("the dashboard has no uid, title or schemaVersion: %q %q %d", dash.UID, dash.Title, dash.SchemaVersion)
	}
	if len(dash.Panels) < 15 {
		t.Fatalf("the dashboard holds %d panels", len(dash.Panels))
	}
	ids := map[int]bool{}
	for _, p := range dash.Panels {
		if ids[p.ID] {
			t.Errorf("two panels share the id %d", p.ID)
		}
		ids[p.ID] = true
		if p.Title == "" {
			t.Errorf("panel %d has no title", p.ID)
		}
		if p.GridPos.H == 0 || p.GridPos.W == 0 {
			t.Errorf("panel %q has no gridPos", p.Title)
		}
		if p.Type == "row" {
			continue // a row is a heading: it carries no query
		}
		if len(p.Targets) == 0 {
			t.Errorf("panel %q asks for nothing", p.Title)
		}
		for i, target := range p.Targets {
			if strings.TrimSpace(target.Expr) == "" {
				t.Errorf("panel %q: target %d has an empty expr", p.Title, i)
			}
		}
	}
}

// The unit file has to outlast the shutdown it asks for, or systemd kills the
// process in the middle of a download (spec §11.1: drain, then a 30-second
// grace).
func TestSystemdUnitOutlastsTheShutdown(t *testing.T) {
	b, err := os.ReadFile("../../contrib/systemd/kissmirror.service")
	if err != nil {
		t.Fatal(err)
	}
	unit := string(b)
	for _, want := range []string{
		"User=kissmirror",
		"--data /var/lib/kissmirror",
		"Restart=on-failure",
		"LimitNOFILE=65536",
		"KillSignal=SIGTERM",
		"TimeoutStopSec=50s", // 10s drain + 30s grace + 10s of margin
	} {
		if !strings.Contains(unit, want) {
			t.Errorf("the unit file has no %q", want)
		}
	}
}

// `serve` handles SIGINT and SIGTERM and nothing else; SIGHUP's default action
// terminates a Go process, so an ExecReload built on it would make
// `systemctl reload kissmirror` a crash followed by Restart=on-failure. And the
// unit must start on a machine where nobody wrote a configuration file: the
// built-in defaults are the product's first run.
func TestSystemdUnitHasNoReloadAndStartsWithoutAConfigFile(t *testing.T) {
	b, err := os.ReadFile("../../contrib/systemd/kissmirror.service")
	if err != nil {
		t.Fatal(err)
	}
	var execStart []string
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "ExecReload=") {
			t.Errorf("the unit has %q: SIGHUP kills the process, it does not reload it", line)
		}
		if strings.HasPrefix(line, "ExecStart=") {
			execStart = append(execStart, line)
		}
	}
	if len(execStart) != 1 {
		t.Fatalf("the unit has %d ExecStart lines: %v", len(execStart), execStart)
	}
	if strings.Contains(execStart[0], "--config") {
		t.Errorf("%q names a configuration file that a fresh install does not have; "+
			"the unit runs on the defaults and a drop-in adds --config", execStart[0])
	}
	// And the comment says where such a file goes, so the operator is not left
	// to guess after this change.
	if !strings.Contains(string(b), "/etc/kissmirror/kissmirror.yaml") {
		t.Error("the unit says nothing about where a configuration file goes")
	}
}

// A scratch image with no CA bundle cannot reach an HTTPS upstream, and one
// without a volume throws the cache away on every new image (spec §11.6).
func TestDockerfileIsAStaticScratchImageWithAVolume(t *testing.T) {
	b, err := os.ReadFile("../../contrib/docker/Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	f := string(b)
	for _, want := range []string{
		"FROM golang:",
		"FROM scratch",
		"CGO_ENABLED=0",
		"ca-certificates.crt",
		`VOLUME ["/data"]`,
		"EXPOSE 8080",
		"buildinfo.Version=",
	} {
		if !strings.Contains(f, want) {
			t.Errorf("the Dockerfile has no %q", want)
		}
	}

	// The volume has to be writable by the runtime user. Docker seeds a new
	// named volume from what the image holds at the mount point, ownership
	// included; a VOLUME over a path the image does not hold is created
	// root-owned and USER 65532 then cannot write its own store. The image
	// therefore carries /data, chown'd, copied in before VOLUME.
	copyAt := strings.Index(f, "COPY --from=build --chown=65532:65532 /data /data")
	if copyAt < 0 {
		t.Error("the Dockerfile never copies a /data owned by 65532:65532 into the image: " +
			"the data volume is root-owned and the container cannot write to it")
	}
	if volumeAt := strings.Index(f, `VOLUME ["/data"]`); copyAt >= 0 && volumeAt >= 0 && copyAt > volumeAt {
		t.Error("the /data copy comes after VOLUME: a volume is seeded from the image as it was before the VOLUME line")
	}
	if !strings.Contains(f, "chown 65532:65532 /data") {
		t.Error("the build stage never creates /data for the runtime user")
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./cmd/kissmirror/`
Expected: FAIL: `TestAdmin…` fail with `unknown command "admin"`; `TestContrib…` fail because the files do not exist.

- [ ] **Step 3: Write the implementation**

Create `cmd/kissmirror/admin_cmd.go`:

```go
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/jonhicks/kissmirror/internal/admin"
	"github.com/jonhicks/kissmirror/internal/config"
)

// The `kissmirror admin` commands of spec §11.2. They are a client of the
// admin API and nothing more: everything they do, the running instance does,
// under its own locks. A command that changed the store itself would race the
// instance that is serving it.
//
// The URL comes from --admin, or from `admin_listen` in the configuration —
// the same file the instance was started with, which is why --config is
// accepted here too.

func init() {
	register("admin", "administer a running instance (status, ls, search, purge, invalidate, cleanup)", runAdmin)
}

const adminUsage = `Usage: kissmirror admin <command> [flags]

Commands:
  status                                  print the instance's /_status document
  ls <repo> [glob] [--upstream name]      list cached objects
  search <text>                           find objects by key or package name
  purge <repo> (<glob> | --all) [--upstream name]
                                          delete objects, sidecars and rows
  invalidate <repo> [glob]                revalidate on the next request, keeping the bytes
  cleanup                                 run one cleanup pass now

Flags:
  --admin URL     the instance's admin listener (default: admin_listen from the configuration)
  --config file   the configuration file to read admin_listen from
  --walk          walk the store instead of the index, for use while the index is rebuilding
                  (ls, search, purge, invalidate; cleanup ignores it)
  --limit n       at most n rows (ls, search); 0 lists every row (default 1000)
  --upstream name only this upstream (ls, purge, invalidate)
  --all           the whole repo (purge)`

// defaultRows is what `ls` and `search` list without --limit: enough to read,
// bounded enough not to print a repo of a million objects by accident.
const defaultRows = 1000

func runAdmin(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, adminUsage)
		return 2
	}
	fs := flag.NewFlagSet("admin", flag.ContinueOnError)
	fs.SetOutput(stderr)
	adminURL := fs.String("admin", "", "the instance's admin listener, such as http://127.0.0.1:8081")
	cfgPath := fs.String("config", "", "configuration file to read admin_listen from")
	upstream := fs.String("upstream", "", "only this upstream")
	all := fs.Bool("all", false, "the whole repo (purge)")
	walk := fs.Bool("walk", false, "walk the store instead of the index (while the index is rebuilding)")
	// A default of "every row" turns `admin ls pypi` on a million-object repo
	// into a table nobody asked for; 0 is still there for a script that wants
	// all of them.
	limit := fs.Int("limit", defaultRows, "at most this many rows; 0 means every row")
	// flag stops at the first argument that is not a flag, so the set is
	// parsed again after each one: a command a person types puts its flags
	// where it likes — `admin --admin URL ls tools`, `admin ls tools --limit
	// 20`, `admin purge tools --all` — and all three must work.
	var pos []string
	for rest := args; ; {
		if err := fs.Parse(rest); err != nil {
			return 2
		}
		if fs.NArg() == 0 {
			break
		}
		pos = append(pos, fs.Arg(0))
		rest = fs.Args()[1:]
	}
	if len(pos) == 0 {
		fmt.Fprintln(stderr, adminUsage)
		return 2
	}
	sub, args := pos[0], pos[1:]

	base, err := adminBase(*adminURL, *cfgPath)
	if err != nil {
		fmt.Fprintln(stderr, "kissmirror:", err)
		return 1
	}
	client := &admin.Client{Base: base}
	ctx := context.Background()

	var runErr error
	switch sub {
	case "status":
		if len(args) != 0 {
			return adminUsageError(stderr)
		}
		runErr = adminStatus(ctx, client, stdout)
	case "ls":
		if len(args) < 1 || len(args) > 2 {
			return adminUsageError(stderr)
		}
		glob := ""
		if len(args) == 2 {
			glob = args[1]
		}
		runErr = adminLs(ctx, client, stdout, admin.ObjectsQuery{
			Repo: args[0], Glob: glob, Upstream: *upstream, Limit: *limit, Walk: *walk,
		})
	case "search":
		if len(args) != 1 {
			return adminUsageError(stderr)
		}
		runErr = adminSearch(ctx, client, stdout, args[0], *limit, *walk)
	case "purge":
		req := admin.PurgeRequest{Upstream: *upstream, All: *all}
		switch {
		case len(args) == 1 && *all:
			req.Repo = args[0]
		case len(args) == 2 && !*all:
			req.Repo, req.Glob = args[0], args[1]
		default:
			return adminUsageError(stderr)
		}
		runErr = adminPurge(ctx, client, stdout, req, *walk)
	case "invalidate":
		if len(args) < 1 || len(args) > 2 {
			return adminUsageError(stderr)
		}
		req := admin.InvalidateRequest{Repo: args[0], Upstream: *upstream}
		if len(args) == 2 {
			req.Glob = args[1]
		}
		runErr = adminInvalidate(ctx, client, stdout, req, *walk)
	case "cleanup":
		if len(args) != 0 {
			return adminUsageError(stderr)
		}
		runErr = adminCleanup(ctx, client, stdout)
	default:
		fmt.Fprintf(stderr, "kissmirror: unknown admin command %q\n\n%s\n", sub, adminUsage)
		return 2
	}
	if runErr != nil {
		fmt.Fprintln(stderr, "kissmirror:", runErr)
		// The instance says "pass walk=1", which is its own query parameter.
		// Here the operator has a flag, and it is the flag they must be told
		// about: a message that names an HTTP parameter sends them to the API.
		var apiErr *admin.Error
		if errors.As(runErr, &apiErr) && apiErr.NotReady() {
			fmt.Fprintln(stderr, "kissmirror: retry in a moment, or pass --walk to walk the store instead")
		}
		return 1
	}
	return 0
}

func adminUsageError(stderr io.Writer) int {
	fmt.Fprintln(stderr, adminUsage)
	return 2
}

// adminBase is the URL of the admin listener. --admin wins; otherwise the
// configuration is read, which is how the command works with no flags on the
// machine that runs the instance. The configuration is loaded with
// DataOptional, because an operator on that machine may not be the user that
// owns the data directory and this command never opens it.
func adminBase(flagURL, cfgPath string) (string, error) {
	if flagURL != "" {
		return admin.URLFor(flagURL), nil
	}
	cfg, err := config.Load(config.Options{Path: cfgPath, DataOptional: true})
	if err != nil {
		return "", err
	}
	if cfg.AdminListen == "" {
		return "", fmt.Errorf("no admin listener is configured; pass --admin")
	}
	return admin.URLFor(cfg.AdminListen), nil
}

// adminStatus prints the document as the instance sent it, indented. It is
// the same JSON as /_status, so a field a later version adds reaches the
// operator without a change here.
func adminStatus(ctx context.Context, c *admin.Client, out io.Writer) error {
	raw, err := c.Status(ctx)
	if err != nil {
		return err
	}
	return printJSON(out, raw)
}

func adminLs(ctx context.Context, c *admin.Client, out io.Writer, q admin.ObjectsQuery) error {
	res, err := c.Objects(ctx, q)
	if err != nil {
		return err
	}
	return printObjects(out, res)
}

func adminSearch(ctx context.Context, c *admin.Client, out io.Writer, text string, limit int, walk bool) error {
	res, err := c.Search(ctx, text, limit, walk)
	if err != nil {
		return err
	}
	return printObjects(out, res)
}

func adminPurge(ctx context.Context, c *admin.Client, out io.Writer, req admin.PurgeRequest, walk bool) error {
	res, err := c.Purge(ctx, req, walk)
	if err != nil {
		// A purge that stopped half way still deleted what it deleted, and
		// running it again is safe: the operator is told how much is gone
		// rather than only that one object could not go.
		var apiErr *admin.Error
		if errors.As(err, &apiErr) && apiErr.Deleted > 0 {
			fmt.Fprintf(out, "%d objects were deleted before the failure, %s freed\n",
				apiErr.Deleted, humanBytes(apiErr.Bytes))
		}
		return err
	}
	what := "deleted"
	if !res.Configured {
		what = "deleted from a repo that is no longer configured"
	}
	fmt.Fprintf(out, "%d objects %s, %s freed\n", res.Deleted, what, humanBytes(res.Bytes))
	return nil
}

func adminInvalidate(ctx context.Context, c *admin.Client, out io.Writer, req admin.InvalidateRequest, walk bool) error {
	res, err := c.Invalidate(ctx, req, walk)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "%d objects will be revalidated on their next request; their bytes are kept\n", res.Invalidated)
	return nil
}

func adminCleanup(ctx context.Context, c *admin.Client, out io.Writer) error {
	raw, err := c.Cleanup(ctx)
	if err != nil {
		return err
	}
	return printJSON(out, raw)
}

// printObjects writes the table of `ls` and `search`: one line per object,
// columns aligned, so that it can be read and also cut with awk.
func printObjects(out io.Writer, res admin.ObjectsResult) error {
	if res.Count == 0 {
		fmt.Fprintln(out, "no object matches")
		return nil
	}
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "REPO\tUPSTREAM\tKEY\tKIND\tNAME\tSIZE\tHITS\tLAST ACCESS")
	for _, o := range res.Objects {
		last := "-"
		if o.LastAccess != nil {
			last = o.LastAccess.Format(time.RFC3339)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%d\t%s\n",
			o.Repo, o.Upstream, o.Key, o.Kind, dash(o.Name), humanBytes(o.Size), o.Hits, last)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	if res.Source == "store" {
		// A walk knows nothing about accesses, and the operator asked for it:
		// say so, rather than let the dashes read as "never used".
		fmt.Fprintf(out, "\n%d objects, walked from the store (the index was not used: hits and last access are unknown)\n", res.Count)
		return nil
	}
	fmt.Fprintf(out, "\n%d objects\n", res.Count)
	return nil
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// printJSON indents a document the instance sent. It is printed as it
// arrived, only re-indented: nothing here interprets it.
func printJSON(out io.Writer, raw []byte) error {
	var buf bytes.Buffer
	if err := json.Indent(&buf, raw, "", "  "); err != nil {
		// Not JSON after all: print what came, so that the operator sees it
		// instead of an error about it.
		_, err := out.Write(append(bytes.TrimRight(raw, "\n"), '\n'))
		return err
	}
	_, err := fmt.Fprintln(out, strings.TrimRight(buf.String(), "\n"))
	return err
}

// humanBytes prints a size the way an operator reads it, in the binary units
// `max_size` is written in.
func humanBytes(n int64) string {
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	units := []string{"KiB", "MiB", "GiB", "TiB", "PiB"}
	v, i := float64(n), -1
	for v >= 1024 && i < len(units)-1 {
		v /= 1024
		i++
	}
	if v >= 100 {
		return fmt.Sprintf("%.0f %s", v, units[i])
	}
	return fmt.Sprintf("%.1f %s", v, units[i])
}
```

Create `contrib/systemd/kissmirror.service`:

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
# No --config: the built-in defaults serve /pypi/ from pypi.org, and a unit
# that names a file which does not exist fails at start. To configure the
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

Create `contrib/docker/Dockerfile`:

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

# No configuration file: the built-in defaults serve /pypi/ from pypi.org.
# Mount one over /etc/kissmirror.yaml and add --config to override.
ENTRYPOINT ["/kissmirror"]
CMD ["serve", "--data", "/data"]
```

Create `contrib/grafana/kissmirror.json`:

```json
{
  "annotations": {
    "list": [
      {
        "builtIn": 1,
        "datasource": {
          "type": "grafana",
          "uid": "-- Grafana --"
        },
        "enable": true,
        "hide": true,
        "iconColor": "rgba(0, 211, 255, 1)",
        "name": "Annotations & Alerts",
        "type": "dashboard"
      }
    ]
  },
  "description": "KissMirror: the metric families of spec §11.4. One row per group — clients, upstreams, store and housekeeping — so that the question 'is the cache working?' is answered by the first two panels and everything else explains why.",
  "editable": true,
  "graphTooltip": 1,
  "links": [],
  "panels": [
    {
      "id": 100,
      "type": "row",
      "title": "Clients",
      "collapsed": false,
      "gridPos": {
        "h": 1,
        "w": 24,
        "x": 0,
        "y": 0
      },
      "panels": []
    },
    {
      "id": 1,
      "type": "timeseries",
      "title": "Client requests by result",
      "description": "Every answered request, by the cache result of spec §6.8. Misses and stale are work the upstream did; hits are what KissMirror is for.",
      "datasource": {
        "type": "prometheus",
        "uid": "${datasource}"
      },
      "gridPos": {
        "h": 8,
        "w": 12,
        "x": 0,
        "y": 1
      },
      "fieldConfig": {
        "defaults": {
          "unit": "reqps",
          "custom": {
            "drawStyle": "line",
            "lineWidth": 1,
            "fillOpacity": 30,
            "showPoints": "never",
            "spanNulls": true,
            "axisLabel": "",
            "gradientMode": "none",
            "stacking": {
              "mode": "normal",
              "group": "A"
            }
          },
          "color": {
            "mode": "palette-classic"
          }
        },
        "overrides": []
      },
      "options": {
        "legend": {
          "displayMode": "list",
          "placement": "bottom",
          "showLegend": true,
          "calcs": []
        },
        "tooltip": {
          "mode": "multi",
          "sort": "desc"
        }
      },
      "targets": [
        {
          "datasource": {
            "type": "prometheus",
            "uid": "${datasource}"
          },
          "editorMode": "code",
          "expr": "sum by (result) (rate(kissmirror_client_requests_total{repo=~\"$repo\"}[$__rate_interval]))",
          "legendFormat": "{{result}}",
          "range": true,
          "refId": "A"
        }
      ]
    },
    {
      "id": 2,
      "type": "timeseries",
      "title": "Hit ratio",
      "description": "Hits over the requests that could have been hits (hits, misses and stale). A 404 or a denied name is not a cache failure, so it does not count against the ratio — the same definition as the dashboard's.",
      "datasource": {
        "type": "prometheus",
        "uid": "${datasource}"
      },
      "gridPos": {
        "h": 8,
        "w": 12,
        "x": 12,
        "y": 1
      },
      "fieldConfig": {
        "defaults": {
          "unit": "percentunit",
          "custom": {
            "drawStyle": "line",
            "lineWidth": 1,
            "fillOpacity": 8,
            "showPoints": "never",
            "spanNulls": true,
            "axisLabel": "",
            "gradientMode": "none"
          },
          "color": {
            "mode": "palette-classic"
          },
          "min": 0,
          "max": 1
        },
        "overrides": []
      },
      "options": {
        "legend": {
          "displayMode": "list",
          "placement": "bottom",
          "showLegend": true,
          "calcs": []
        },
        "tooltip": {
          "mode": "multi",
          "sort": "desc"
        }
      },
      "targets": [
        {
          "datasource": {
            "type": "prometheus",
            "uid": "${datasource}"
          },
          "editorMode": "code",
          "expr": "sum(rate(kissmirror_client_requests_total{repo=~\"$repo\",result=\"hit\"}[$__rate_interval])) / clamp_min(sum(rate(kissmirror_client_requests_total{repo=~\"$repo\",result=~\"hit|miss|stale\"}[$__rate_interval])), 0.001)",
          "legendFormat": "hit ratio",
          "range": true,
          "refId": "A"
        }
      ]
    },
    {
      "id": 3,
      "type": "timeseries",
      "title": "Request latency",
      "description": "Time to answer a client request. A hit is a disk read and should stay flat; the tail follows the upstreams.",
      "datasource": {
        "type": "prometheus",
        "uid": "${datasource}"
      },
      "gridPos": {
        "h": 8,
        "w": 12,
        "x": 0,
        "y": 9
      },
      "fieldConfig": {
        "defaults": {
          "unit": "s",
          "custom": {
            "drawStyle": "line",
            "lineWidth": 1,
            "fillOpacity": 8,
            "showPoints": "never",
            "spanNulls": true,
            "axisLabel": "",
            "gradientMode": "none"
          },
          "color": {
            "mode": "palette-classic"
          }
        },
        "overrides": []
      },
      "options": {
        "legend": {
          "displayMode": "list",
          "placement": "bottom",
          "showLegend": true,
          "calcs": []
        },
        "tooltip": {
          "mode": "multi",
          "sort": "desc"
        }
      },
      "targets": [
        {
          "datasource": {
            "type": "prometheus",
            "uid": "${datasource}"
          },
          "editorMode": "code",
          "expr": "histogram_quantile(0.50, sum by (le) (rate(kissmirror_client_request_duration_seconds_bucket{repo=~\"$repo\"}[$__rate_interval])))",
          "legendFormat": "p50",
          "range": true,
          "refId": "A"
        },
        {
          "datasource": {
            "type": "prometheus",
            "uid": "${datasource}"
          },
          "editorMode": "code",
          "expr": "histogram_quantile(0.99, sum by (le) (rate(kissmirror_client_request_duration_seconds_bucket{repo=~\"$repo\"}[$__rate_interval])))",
          "legendFormat": "p99",
          "range": true,
          "refId": "B"
        }
      ]
    },
    {
      "id": 4,
      "type": "timeseries",
      "title": "Bytes served and fetched",
      "description": "What clients received, by source, against what crossed the egress link. The gap between them is the bandwidth the cache saved.",
      "datasource": {
        "type": "prometheus",
        "uid": "${datasource}"
      },
      "gridPos": {
        "h": 8,
        "w": 12,
        "x": 12,
        "y": 9
      },
      "fieldConfig": {
        "defaults": {
          "unit": "Bps",
          "custom": {
            "drawStyle": "line",
            "lineWidth": 1,
            "fillOpacity": 8,
            "showPoints": "never",
            "spanNulls": true,
            "axisLabel": "",
            "gradientMode": "none"
          },
          "color": {
            "mode": "palette-classic"
          }
        },
        "overrides": []
      },
      "options": {
        "legend": {
          "displayMode": "list",
          "placement": "bottom",
          "showLegend": true,
          "calcs": []
        },
        "tooltip": {
          "mode": "multi",
          "sort": "desc"
        }
      },
      "targets": [
        {
          "datasource": {
            "type": "prometheus",
            "uid": "${datasource}"
          },
          "editorMode": "code",
          "expr": "sum by (source) (rate(kissmirror_client_response_bytes_total{repo=~\"$repo\"}[$__rate_interval]))",
          "legendFormat": "served from {{source}}",
          "range": true,
          "refId": "A"
        },
        {
          "datasource": {
            "type": "prometheus",
            "uid": "${datasource}"
          },
          "editorMode": "code",
          "expr": "sum(rate(kissmirror_upstream_bytes_total{repo=~\"$repo\"}[$__rate_interval]))",
          "legendFormat": "fetched from upstreams",
          "range": true,
          "refId": "B"
        }
      ]
    },
    {
      "id": 200,
      "type": "row",
      "title": "Upstreams",
      "collapsed": false,
      "gridPos": {
        "h": 1,
        "w": 24,
        "x": 0,
        "y": 17
      },
      "panels": []
    },
    {
      "id": 5,
      "type": "timeseries",
      "title": "Upstream requests by code class",
      "description": "What the upstreams answered. A rising 5xx or error line is what opens a breaker.",
      "datasource": {
        "type": "prometheus",
        "uid": "${datasource}"
      },
      "gridPos": {
        "h": 8,
        "w": 6,
        "x": 0,
        "y": 18
      },
      "fieldConfig": {
        "defaults": {
          "unit": "reqps",
          "custom": {
            "drawStyle": "line",
            "lineWidth": 1,
            "fillOpacity": 30,
            "showPoints": "never",
            "spanNulls": true,
            "axisLabel": "",
            "gradientMode": "none",
            "stacking": {
              "mode": "normal",
              "group": "A"
            }
          },
          "color": {
            "mode": "palette-classic"
          }
        },
        "overrides": []
      },
      "options": {
        "legend": {
          "displayMode": "list",
          "placement": "bottom",
          "showLegend": true,
          "calcs": []
        },
        "tooltip": {
          "mode": "multi",
          "sort": "desc"
        }
      },
      "targets": [
        {
          "datasource": {
            "type": "prometheus",
            "uid": "${datasource}"
          },
          "editorMode": "code",
          "expr": "sum by (upstream, code_class) (rate(kissmirror_upstream_requests_total{repo=~\"$repo\"}[$__rate_interval]))",
          "legendFormat": "{{upstream}} {{code_class}}",
          "range": true,
          "refId": "A"
        }
      ]
    },
    {
      "id": 6,
      "type": "timeseries",
      "title": "Upstream errors",
      "description": "Requests that never reached a status: connection refused, timeout, TLS failure.",
      "datasource": {
        "type": "prometheus",
        "uid": "${datasource}"
      },
      "gridPos": {
        "h": 8,
        "w": 6,
        "x": 6,
        "y": 18
      },
      "fieldConfig": {
        "defaults": {
          "unit": "reqps",
          "custom": {
            "drawStyle": "line",
            "lineWidth": 1,
            "fillOpacity": 8,
            "showPoints": "never",
            "spanNulls": true,
            "axisLabel": "",
            "gradientMode": "none"
          },
          "color": {
            "mode": "palette-classic"
          }
        },
        "overrides": []
      },
      "options": {
        "legend": {
          "displayMode": "list",
          "placement": "bottom",
          "showLegend": true,
          "calcs": []
        },
        "tooltip": {
          "mode": "multi",
          "sort": "desc"
        }
      },
      "targets": [
        {
          "datasource": {
            "type": "prometheus",
            "uid": "${datasource}"
          },
          "editorMode": "code",
          "expr": "sum by (upstream) (rate(kissmirror_upstream_requests_total{repo=~\"$repo\",code_class=\"error\"}[$__rate_interval]))",
          "legendFormat": "{{upstream}}",
          "range": true,
          "refId": "A"
        }
      ]
    },
    {
      "id": 7,
      "type": "timeseries",
      "title": "Breaker open",
      "description": "1 while an upstream's circuit breaker is open: KissMirror is serving what it holds and not asking that upstream (spec §7.2).",
      "datasource": {
        "type": "prometheus",
        "uid": "${datasource}"
      },
      "gridPos": {
        "h": 8,
        "w": 6,
        "x": 12,
        "y": 18
      },
      "fieldConfig": {
        "defaults": {
          "unit": "short",
          "custom": {
            "drawStyle": "line",
            "lineWidth": 1,
            "fillOpacity": 8,
            "showPoints": "never",
            "spanNulls": true,
            "axisLabel": "",
            "gradientMode": "none"
          },
          "color": {
            "mode": "palette-classic"
          },
          "min": 0,
          "max": 1
        },
        "overrides": []
      },
      "options": {
        "legend": {
          "displayMode": "list",
          "placement": "bottom",
          "showLegend": true,
          "calcs": []
        },
        "tooltip": {
          "mode": "multi",
          "sort": "desc"
        }
      },
      "targets": [
        {
          "datasource": {
            "type": "prometheus",
            "uid": "${datasource}"
          },
          "editorMode": "code",
          "expr": "max by (repo, upstream) (kissmirror_upstream_breaker_open{repo=~\"$repo\"})",
          "legendFormat": "{{repo}}/{{upstream}}",
          "range": true,
          "refId": "A"
        }
      ]
    },
    {
      "id": 20,
      "type": "timeseries",
      "title": "Upstream latency",
      "description": "Time to an upstream's response headers. This is the miss path's floor: a client's p99 that follows this line is the upstream being slow, not KissMirror.",
      "datasource": {
        "type": "prometheus",
        "uid": "${datasource}"
      },
      "gridPos": {
        "h": 8,
        "w": 6,
        "x": 18,
        "y": 18
      },
      "fieldConfig": {
        "defaults": {
          "unit": "s",
          "custom": {
            "drawStyle": "line",
            "lineWidth": 1,
            "fillOpacity": 8,
            "showPoints": "never",
            "spanNulls": true,
            "axisLabel": "",
            "gradientMode": "none"
          },
          "color": {
            "mode": "palette-classic"
          }
        },
        "overrides": []
      },
      "options": {
        "legend": {
          "displayMode": "list",
          "placement": "bottom",
          "showLegend": true,
          "calcs": []
        },
        "tooltip": {
          "mode": "multi",
          "sort": "desc"
        }
      },
      "targets": [
        {
          "datasource": {
            "type": "prometheus",
            "uid": "${datasource}"
          },
          "editorMode": "code",
          "expr": "histogram_quantile(0.50, sum by (le) (rate(kissmirror_upstream_request_duration_seconds_bucket{repo=~\"$repo\"}[$__rate_interval])))",
          "legendFormat": "p50",
          "range": true,
          "refId": "A"
        },
        {
          "datasource": {
            "type": "prometheus",
            "uid": "${datasource}"
          },
          "editorMode": "code",
          "expr": "histogram_quantile(0.99, sum by (le) (rate(kissmirror_upstream_request_duration_seconds_bucket{repo=~\"$repo\"}[$__rate_interval])))",
          "legendFormat": "p99",
          "range": true,
          "refId": "B"
        }
      ]
    },
    {
      "id": 8,
      "type": "timeseries",
      "title": "Downloads in flight",
      "description": "Fills in progress. Many readers of one file are one download (spec §6.6), so this is upstream work, not client load.",
      "datasource": {
        "type": "prometheus",
        "uid": "${datasource}"
      },
      "gridPos": {
        "h": 8,
        "w": 8,
        "x": 0,
        "y": 26
      },
      "fieldConfig": {
        "defaults": {
          "unit": "short",
          "custom": {
            "drawStyle": "line",
            "lineWidth": 1,
            "fillOpacity": 8,
            "showPoints": "never",
            "spanNulls": true,
            "axisLabel": "",
            "gradientMode": "none"
          },
          "color": {
            "mode": "palette-classic"
          }
        },
        "overrides": []
      },
      "options": {
        "legend": {
          "displayMode": "list",
          "placement": "bottom",
          "showLegend": true,
          "calcs": []
        },
        "tooltip": {
          "mode": "multi",
          "sort": "desc"
        }
      },
      "targets": [
        {
          "datasource": {
            "type": "prometheus",
            "uid": "${datasource}"
          },
          "editorMode": "code",
          "expr": "sum by (repo) (kissmirror_downloads_in_flight{repo=~\"$repo\"})",
          "legendFormat": "{{repo}}",
          "range": true,
          "refId": "A"
        }
      ]
    },
    {
      "id": 9,
      "type": "timeseries",
      "title": "Readers coalesced",
      "description": "Clients that joined a download already in progress instead of starting another.",
      "datasource": {
        "type": "prometheus",
        "uid": "${datasource}"
      },
      "gridPos": {
        "h": 8,
        "w": 8,
        "x": 8,
        "y": 26
      },
      "fieldConfig": {
        "defaults": {
          "unit": "reqps",
          "custom": {
            "drawStyle": "line",
            "lineWidth": 1,
            "fillOpacity": 8,
            "showPoints": "never",
            "spanNulls": true,
            "axisLabel": "",
            "gradientMode": "none"
          },
          "color": {
            "mode": "palette-classic"
          }
        },
        "overrides": []
      },
      "options": {
        "legend": {
          "displayMode": "list",
          "placement": "bottom",
          "showLegend": true,
          "calcs": []
        },
        "tooltip": {
          "mode": "multi",
          "sort": "desc"
        }
      },
      "targets": [
        {
          "datasource": {
            "type": "prometheus",
            "uid": "${datasource}"
          },
          "editorMode": "code",
          "expr": "sum by (repo) (rate(kissmirror_download_readers_coalesced_total{repo=~\"$repo\"}[$__rate_interval]))",
          "legendFormat": "{{repo}}",
          "range": true,
          "refId": "A"
        }
      ]
    },
    {
      "id": 10,
      "type": "timeseries",
      "title": "Hash mismatches",
      "description": "Bytes that did not match the hash the upstream announced. Never zero-tolerance noise: each one is a file that was refused rather than served.",
      "datasource": {
        "type": "prometheus",
        "uid": "${datasource}"
      },
      "gridPos": {
        "h": 8,
        "w": 8,
        "x": 16,
        "y": 26
      },
      "fieldConfig": {
        "defaults": {
          "unit": "short",
          "custom": {
            "drawStyle": "line",
            "lineWidth": 1,
            "fillOpacity": 8,
            "showPoints": "never",
            "spanNulls": true,
            "axisLabel": "",
            "gradientMode": "none"
          },
          "color": {
            "mode": "palette-classic"
          }
        },
        "overrides": []
      },
      "options": {
        "legend": {
          "displayMode": "list",
          "placement": "bottom",
          "showLegend": true,
          "calcs": []
        },
        "tooltip": {
          "mode": "multi",
          "sort": "desc"
        }
      },
      "targets": [
        {
          "datasource": {
            "type": "prometheus",
            "uid": "${datasource}"
          },
          "editorMode": "code",
          "expr": "sum by (repo, upstream) (rate(kissmirror_hash_mismatch_total{repo=~\"$repo\"}[$__rate_interval]))",
          "legendFormat": "{{repo}}/{{upstream}}",
          "range": true,
          "refId": "A"
        }
      ]
    },
    {
      "id": 300,
      "type": "row",
      "title": "Store and housekeeping",
      "collapsed": false,
      "gridPos": {
        "h": 1,
        "w": 24,
        "x": 0,
        "y": 34
      },
      "panels": []
    },
    {
      "id": 11,
      "type": "timeseries",
      "title": "Store size against max_size",
      "description": "Bytes held per repo, stacked, with the configured limit as a line. Cleanup rule 2 brings the store back to 90% of the limit (spec §10).",
      "datasource": {
        "type": "prometheus",
        "uid": "${datasource}"
      },
      "gridPos": {
        "h": 8,
        "w": 12,
        "x": 0,
        "y": 35
      },
      "fieldConfig": {
        "defaults": {
          "unit": "bytes",
          "custom": {
            "drawStyle": "line",
            "lineWidth": 1,
            "fillOpacity": 30,
            "showPoints": "never",
            "spanNulls": true,
            "axisLabel": "",
            "gradientMode": "none",
            "stacking": {
              "mode": "normal",
              "group": "A"
            }
          },
          "color": {
            "mode": "palette-classic"
          }
        },
        "overrides": []
      },
      "options": {
        "legend": {
          "displayMode": "list",
          "placement": "bottom",
          "showLegend": true,
          "calcs": []
        },
        "tooltip": {
          "mode": "multi",
          "sort": "desc"
        }
      },
      "targets": [
        {
          "datasource": {
            "type": "prometheus",
            "uid": "${datasource}"
          },
          "editorMode": "code",
          "expr": "sum by (repo) (kissmirror_store_bytes{repo=~\"$repo\"})",
          "legendFormat": "{{repo}}",
          "range": true,
          "refId": "A"
        },
        {
          "datasource": {
            "type": "prometheus",
            "uid": "${datasource}"
          },
          "editorMode": "code",
          "expr": "max(kissmirror_store_max_bytes) > 0",
          "legendFormat": "max_size",
          "range": true,
          "refId": "B"
        }
      ]
    },
    {
      "id": 12,
      "type": "timeseries",
      "title": "Free disk",
      "description": "Free space on the filesystem that holds the data directory. Under min_free the engine proxies what it does not hold instead of caching it (spec §10).",
      "datasource": {
        "type": "prometheus",
        "uid": "${datasource}"
      },
      "gridPos": {
        "h": 8,
        "w": 12,
        "x": 12,
        "y": 35
      },
      "fieldConfig": {
        "defaults": {
          "unit": "bytes",
          "custom": {
            "drawStyle": "line",
            "lineWidth": 1,
            "fillOpacity": 8,
            "showPoints": "never",
            "spanNulls": true,
            "axisLabel": "",
            "gradientMode": "none"
          },
          "color": {
            "mode": "palette-classic"
          }
        },
        "overrides": []
      },
      "options": {
        "legend": {
          "displayMode": "list",
          "placement": "bottom",
          "showLegend": true,
          "calcs": []
        },
        "tooltip": {
          "mode": "multi",
          "sort": "desc"
        }
      },
      "targets": [
        {
          "datasource": {
            "type": "prometheus",
            "uid": "${datasource}"
          },
          "editorMode": "code",
          "expr": "kissmirror_disk_free_bytes",
          "legendFormat": "free",
          "range": true,
          "refId": "A"
        }
      ]
    },
    {
      "id": 13,
      "type": "stat",
      "title": "Objects held",
      "description": "Objects in the store, by repo.",
      "datasource": {
        "type": "prometheus",
        "uid": "${datasource}"
      },
      "gridPos": {
        "h": 6,
        "w": 6,
        "x": 0,
        "y": 43
      },
      "fieldConfig": {
        "defaults": {
          "unit": "short",
          "color": {
            "mode": "palette-classic"
          }
        },
        "overrides": []
      },
      "options": {
        "colorMode": "value",
        "graphMode": "area",
        "justifyMode": "auto",
        "orientation": "auto",
        "textMode": "auto",
        "reduceOptions": {
          "calcs": [
            "lastNotNull"
          ],
          "fields": "",
          "values": false
        }
      },
      "targets": [
        {
          "datasource": {
            "type": "prometheus",
            "uid": "${datasource}"
          },
          "editorMode": "code",
          "expr": "sum by (repo) (kissmirror_store_objects{repo=~\"$repo\"})",
          "legendFormat": "{{repo}}",
          "range": true,
          "refId": "A"
        }
      ]
    },
    {
      "id": 14,
      "type": "stat",
      "title": "Packages held",
      "description": "Distinct package names held, by repo.",
      "datasource": {
        "type": "prometheus",
        "uid": "${datasource}"
      },
      "gridPos": {
        "h": 6,
        "w": 6,
        "x": 6,
        "y": 43
      },
      "fieldConfig": {
        "defaults": {
          "unit": "short",
          "color": {
            "mode": "palette-classic"
          }
        },
        "overrides": []
      },
      "options": {
        "colorMode": "value",
        "graphMode": "area",
        "justifyMode": "auto",
        "orientation": "auto",
        "textMode": "auto",
        "reduceOptions": {
          "calcs": [
            "lastNotNull"
          ],
          "fields": "",
          "values": false
        }
      },
      "targets": [
        {
          "datasource": {
            "type": "prometheus",
            "uid": "${datasource}"
          },
          "editorMode": "code",
          "expr": "sum by (repo) (kissmirror_store_packages{repo=~\"$repo\"})",
          "legendFormat": "{{repo}}",
          "range": true,
          "refId": "A"
        }
      ]
    },
    {
      "id": 15,
      "type": "timeseries",
      "title": "Cleanup deletions (objects)",
      "description": "Objects cleanup deleted per second, by the rule that deleted it: unused (rule 1), size (rule 2), disk (rule 3). Bytes are the panel beside this one: a rate in bytes and a rate in objects share no axis.",
      "datasource": {
        "type": "prometheus",
        "uid": "${datasource}"
      },
      "gridPos": {
        "h": 6,
        "w": 6,
        "x": 12,
        "y": 43
      },
      "fieldConfig": {
        "defaults": {
          "unit": "short",
          "custom": {
            "drawStyle": "line",
            "lineWidth": 1,
            "fillOpacity": 8,
            "showPoints": "never",
            "spanNulls": true,
            "axisLabel": "objects/s",
            "gradientMode": "none"
          },
          "color": {
            "mode": "palette-classic"
          }
        },
        "overrides": []
      },
      "options": {
        "legend": {
          "displayMode": "list",
          "placement": "bottom",
          "showLegend": true,
          "calcs": []
        },
        "tooltip": {
          "mode": "multi",
          "sort": "desc"
        }
      },
      "targets": [
        {
          "datasource": {
            "type": "prometheus",
            "uid": "${datasource}"
          },
          "editorMode": "code",
          "expr": "sum by (reason) (rate(kissmirror_cleanup_deleted_objects_total{repo=~\"$repo\"}[$__rate_interval]))",
          "legendFormat": "{{reason}}",
          "range": true,
          "refId": "A"
        }
      ]
    },
    {
      "id": 19,
      "type": "timeseries",
      "title": "Cleanup deletions (bytes)",
      "description": "Bytes cleanup freed per second, by the rule that freed them. Read beside the panel on the left: the same deletions, counted the other way.",
      "datasource": {
        "type": "prometheus",
        "uid": "${datasource}"
      },
      "gridPos": {
        "h": 6,
        "w": 6,
        "x": 18,
        "y": 43
      },
      "fieldConfig": {
        "defaults": {
          "unit": "Bps",
          "custom": {
            "drawStyle": "line",
            "lineWidth": 1,
            "fillOpacity": 8,
            "showPoints": "never",
            "spanNulls": true,
            "axisLabel": "",
            "gradientMode": "none"
          },
          "color": {
            "mode": "palette-classic"
          }
        },
        "overrides": []
      },
      "options": {
        "legend": {
          "displayMode": "list",
          "placement": "bottom",
          "showLegend": true,
          "calcs": []
        },
        "tooltip": {
          "mode": "multi",
          "sort": "desc"
        }
      },
      "targets": [
        {
          "datasource": {
            "type": "prometheus",
            "uid": "${datasource}"
          },
          "editorMode": "code",
          "expr": "sum by (reason) (rate(kissmirror_cleanup_deleted_bytes_total{repo=~\"$repo\"}[$__rate_interval]))",
          "legendFormat": "{{reason}}",
          "range": true,
          "refId": "A"
        }
      ]
    },
    {
      "id": 16,
      "type": "timeseries",
      "title": "Negative cache",
      "description": "Remembered 404s: entries held, and the requests they answered without asking an upstream (spec §6.4).",
      "datasource": {
        "type": "prometheus",
        "uid": "${datasource}"
      },
      "gridPos": {
        "h": 6,
        "w": 8,
        "x": 0,
        "y": 49
      },
      "fieldConfig": {
        "defaults": {
          "unit": "short",
          "custom": {
            "drawStyle": "line",
            "lineWidth": 1,
            "fillOpacity": 8,
            "showPoints": "never",
            "spanNulls": true,
            "axisLabel": "",
            "gradientMode": "none"
          },
          "color": {
            "mode": "palette-classic"
          }
        },
        "overrides": []
      },
      "options": {
        "legend": {
          "displayMode": "list",
          "placement": "bottom",
          "showLegend": true,
          "calcs": []
        },
        "tooltip": {
          "mode": "multi",
          "sort": "desc"
        }
      },
      "targets": [
        {
          "datasource": {
            "type": "prometheus",
            "uid": "${datasource}"
          },
          "editorMode": "code",
          "expr": "kissmirror_negative_cache_entries",
          "legendFormat": "entries",
          "range": true,
          "refId": "A"
        },
        {
          "datasource": {
            "type": "prometheus",
            "uid": "${datasource}"
          },
          "editorMode": "code",
          "expr": "sum by (repo) (rate(kissmirror_negative_cache_hits_total{repo=~\"$repo\"}[$__rate_interval]))",
          "legendFormat": "hits: {{repo}}",
          "range": true,
          "refId": "B"
        }
      ]
    },
    {
      "id": 17,
      "type": "timeseries",
      "title": "Index rebuilds and write errors",
      "description": "A rebuild is normal after a crash or a new data directory; write errors are not, and they never fail a client request (spec §9.2).",
      "datasource": {
        "type": "prometheus",
        "uid": "${datasource}"
      },
      "gridPos": {
        "h": 6,
        "w": 8,
        "x": 8,
        "y": 49
      },
      "fieldConfig": {
        "defaults": {
          "unit": "short",
          "custom": {
            "drawStyle": "line",
            "lineWidth": 1,
            "fillOpacity": 8,
            "showPoints": "never",
            "spanNulls": true,
            "axisLabel": "",
            "gradientMode": "none"
          },
          "color": {
            "mode": "palette-classic"
          }
        },
        "overrides": []
      },
      "options": {
        "legend": {
          "displayMode": "list",
          "placement": "bottom",
          "showLegend": true,
          "calcs": []
        },
        "tooltip": {
          "mode": "multi",
          "sort": "desc"
        }
      },
      "targets": [
        {
          "datasource": {
            "type": "prometheus",
            "uid": "${datasource}"
          },
          "editorMode": "code",
          "expr": "increase(kissmirror_index_rebuilds_total[$__range])",
          "legendFormat": "rebuilds in range",
          "range": true,
          "refId": "A"
        },
        {
          "datasource": {
            "type": "prometheus",
            "uid": "${datasource}"
          },
          "editorMode": "code",
          "expr": "increase(kissmirror_index_write_errors_total[$__range])",
          "legendFormat": "write errors in range",
          "range": true,
          "refId": "B"
        }
      ]
    },
    {
      "id": 18,
      "type": "stat",
      "title": "Version",
      "description": "What this instance is running (kissmirror_build_info).",
      "datasource": {
        "type": "prometheus",
        "uid": "${datasource}"
      },
      "gridPos": {
        "h": 6,
        "w": 8,
        "x": 16,
        "y": 49
      },
      "fieldConfig": {
        "defaults": {
          "unit": "short",
          "color": {
            "mode": "palette-classic"
          }
        },
        "overrides": []
      },
      "options": {
        "colorMode": "value",
        "graphMode": "area",
        "justifyMode": "auto",
        "orientation": "auto",
        "textMode": "auto",
        "reduceOptions": {
          "calcs": [
            "lastNotNull"
          ],
          "fields": "",
          "values": false
        }
      },
      "targets": [
        {
          "datasource": {
            "type": "prometheus",
            "uid": "${datasource}"
          },
          "editorMode": "code",
          "expr": "kissmirror_build_info",
          "legendFormat": "{{version}} on {{goversion}}",
          "range": true,
          "refId": "A"
        }
      ]
    }
  ],
  "refresh": "30s",
  "schemaVersion": 39,
  "tags": [
    "kissmirror",
    "cache"
  ],
  "templating": {
    "list": [
      {
        "current": {},
        "hide": 0,
        "includeAll": false,
        "label": "Data source",
        "multi": false,
        "name": "datasource",
        "options": [],
        "query": "prometheus",
        "refresh": 1,
        "regex": "",
        "skipUrlSync": false,
        "type": "datasource"
      },
      {
        "current": {
          "selected": true,
          "text": [
            "All"
          ],
          "value": [
            "$__all"
          ]
        },
        "datasource": {
          "type": "prometheus",
          "uid": "${datasource}"
        },
        "definition": "label_values(kissmirror_client_requests_total, repo)",
        "hide": 0,
        "includeAll": true,
        "label": "Repo",
        "multi": true,
        "name": "repo",
        "options": [],
        "query": {
          "query": "label_values(kissmirror_client_requests_total, repo)",
          "refId": "repo"
        },
        "refresh": 2,
        "regex": "",
        "skipUrlSync": false,
        "sort": 1,
        "type": "query"
      }
    ]
  },
  "time": {
    "from": "now-24h",
    "to": "now"
  },
  "timepicker": {},
  "timezone": "",
  "title": "KissMirror",
  "uid": "kissmirror",
  "version": 1,
  "weekStart": ""
}
```

- [ ] **Step 4: Run the tests**

Run: `gofmt -l . ; go vet ./... && CGO_ENABLED=1 go test -race -count=1 ./cmd/kissmirror/`
Expected: `gofmt` prints nothing, `vet` is silent, PASS.

- [ ] **Step 5: Commit**

```bash
git add cmd/kissmirror contrib/docker contrib/grafana contrib/systemd
git commit -m "feat(cmd,contrib): the admin CLI; systemd unit, Dockerfile, Grafana dashboard"
```

---

### Task 9: The load generator

`test/bench/loadgen` (a standalone program, built to `bin/loadgen`): `seed` generates a deterministic tree (many 4 KiB files, a few 512 MiB ones; content a function of the seed and the path), serves it as a raw upstream and pulls every file once through the mirror, asserting `miss` then `hit` on a sample; `run` gives each client its own keep-alive HTTP/1.1 connection, assigns a class per client (`--mix 90:10` → 90 % of the clients loop on small files, 10 % on large), checks every body's length and `X-KissMirror-Cache: hit`, reads through a 1 MiB buffer into a counting sink, cancels in-flight requests at the deadline and counts the bytes read before it, so throughput is bytes over the duration; latency in a log-linear histogram (p50/p95/p99 within ~12 %); `/_metrics` before and after, the deltas compared with the clients' own counts; `results.json` (`v: 2`) and a Markdown table. `make bench` runs it for 30 s against a loopback instance (a smoke figure, recorded nowhere).

**Files:**
- Create: `test/bench/loadgen/main.go`
- Create: `test/bench/loadgen/seed.go`
- Create: `test/bench/loadgen/run.go`
- Create: `test/bench/loadgen/stats.go`
- Create: `test/bench/loadgen/promdelta.go`
- Create: `test/bench/loadgen/report.go`
- Create: `test/bench/local.sh`
- Test: `test/bench/loadgen/stats_test.go`
- Test: `test/bench/loadgen/promdelta_test.go`
- Test: `test/bench/loadgen/seed_test.go`
- Test: `test/bench/loadgen/run_test.go`
- Test: `test/bench/loadgen/integration_test.go`

**Interfaces:**
- Consumes: the binary (`bin/kissmirror`), a raw repo.
- Produces: `bin/loadgen` with `seed` and `run` (flags in `main.go`'s usage); `test/bench/local.sh` (what `make bench` runs); `results.json` v2 (per class: `clients`, `requests`, `bytes`, `errors`, `cut`, `requests_per_second`, `bytes_per_second`, `mean/p50/p95/p99/max_seconds`; `total`; the metrics deltas).

- [ ] **Step 1: Write the failing tests**

Create `test/bench/loadgen/stats_test.go`:

```go
package main

import (
	"math"
	"testing"
	"time"
)

func TestParseMix(t *testing.T) {
	for _, tc := range []struct {
		in    string
		small int
		large int
	}{
		{"90:10", 90, 10},
		{" 9 : 1 ", 9, 1},
		{"small:large=90:10", 90, 10},
		{"100:0", 100, 0},
	} {
		got, err := parseMix(tc.in)
		if err != nil {
			t.Fatalf("parseMix(%q): %v", tc.in, err)
		}
		if got.Small != tc.small || got.Large != tc.large {
			t.Errorf("parseMix(%q) = %v, want %d:%d", tc.in, got, tc.small, tc.large)
		}
	}
	for _, bad := range []string{"", "90", "a:b", "-1:1", "0:0", "90:"} {
		if _, err := parseMix(bad); err == nil {
			t.Errorf("parseMix(%q) was accepted", bad)
		}
	}
}

// TestMixSplitsTheClients is the property the benchmark rests on: the mix is a
// share of the clients, so both classes are exercised for the whole run
// whatever the ratio of the file sizes is. 200 clients at 90:10 are 180 and 20.
func TestMixSplitsTheClients(t *testing.T) {
	for _, tc := range []struct {
		mix                  string
		clients              int
		wantSmall, wantLarge int
	}{
		{"90:10", 200, 180, 20},
		{"90:10", 50, 45, 5},
		{"90:10", 4, 3, 1},
		{"90:10", 1, 1, 0},  // one client: the larger weight takes it
		{"99:1", 50, 49, 1}, // rounding would give 50; a class asked for gets one
		{"1:99", 50, 1, 49},
		{"100:0", 200, 200, 0},
		{"0:100", 200, 0, 200},
		{"1:1", 7, 4, 3},
	} {
		m, err := parseMix(tc.mix)
		if err != nil {
			t.Fatal(err)
		}
		small, large := m.counts(tc.clients)
		if small != tc.wantSmall || large != tc.wantLarge {
			t.Errorf("mix %s over %d clients = %d small, %d large; want %d and %d",
				tc.mix, tc.clients, small, large, tc.wantSmall, tc.wantLarge)
		}
		if small+large != tc.clients {
			t.Errorf("mix %s over %d clients assigned %d", tc.mix, tc.clients, small+large)
		}
		classes := m.split(tc.clients)
		if len(classes) != tc.clients {
			t.Fatalf("split(%d) gave %d classes", tc.clients, len(classes))
		}
		got := 0
		for _, c := range classes {
			if c == classSmall {
				got++
			}
		}
		if got != small {
			t.Errorf("split(%d) of mix %s gave %d small clients, counts says %d", tc.clients, tc.mix, got, small)
		}
	}
}

func TestMixDegenerate(t *testing.T) {
	m := mix{Small: 0, Large: 1}
	for _, c := range m.split(1000) {
		if c != classLarge {
			t.Fatalf("a 0:1 mix assigned a client to %q", c)
		}
	}
	if small, large := m.counts(0); small != 0 || large != 0 {
		t.Errorf("counts(0) = %d, %d; want 0, 0", small, large)
	}
}

// A client never lands on a class the tree cannot serve: the deadline
// cancellation and the per-class pools both assume the assignment is stable
// for the whole run.
func TestMixSplitIsStable(t *testing.T) {
	m := mix{Small: 90, Large: 10}
	a, b := m.split(37), m.split(37)
	for i := range a {
		if a[i] != b[i] {
			t.Fatalf("split is not deterministic at client %d: %q then %q", i, a[i], b[i])
		}
	}
}

// TestHistQuantiles checks the percentiles against a distribution whose exact
// quantiles are known. The buckets are exponential with a ratio of 10^(1/20),
// so a reported quantile is within about 12 % of the true one; the test holds
// it to that, and to the exact min and max.
func TestHistQuantiles(t *testing.T) {
	var h hist
	// 1..10000 milliseconds, one sample each: the exact q-th quantile is
	// q*10000 ms.
	for i := 1; i <= 10000; i++ {
		h.add(time.Duration(i) * time.Millisecond)
	}
	if h.n != 10000 {
		t.Fatalf("n = %d, want 10000", h.n)
	}
	for _, tc := range []struct {
		q    float64
		want float64 // seconds
	}{{0.5, 5.0}, {0.95, 9.5}, {0.99, 9.9}} {
		got := h.quantile(tc.q)
		if rel := math.Abs(got-tc.want) / tc.want; rel > 0.12 {
			t.Errorf("quantile(%.2f) = %.4f s, want %.4f s (off by %.1f %%)", tc.q, got, tc.want, rel*100)
		}
	}
	if math.Abs(h.max-10.0) > 1e-9 {
		t.Errorf("max = %.6f, want 10", h.max)
	}
	if math.Abs(h.min-0.001) > 1e-9 {
		t.Errorf("min = %.6f, want 0.001", h.min)
	}
	if mean := h.mean(); math.Abs(mean-5.0005) > 1e-6 {
		t.Errorf("mean = %.6f, want 5.0005", mean)
	}
}

// TestHistExtremes: a quantile is never outside what was really seen, which
// is what makes a reported p99 usable.
func TestHistExtremes(t *testing.T) {
	var h hist
	h.add(2 * time.Microsecond) // below the first bound
	h.add(500 * time.Second)    // above the last bound
	if q := h.quantile(0.5); q < h.min || q > h.max {
		t.Errorf("quantile(0.5) = %v, outside [%v, %v]", q, h.min, h.max)
	}
	if h.quantile(0.99) > h.max {
		t.Errorf("quantile(0.99) = %v > max %v", h.quantile(0.99), h.max)
	}
	var empty hist
	if empty.quantile(0.5) != 0 || empty.mean() != 0 {
		t.Error("an empty histogram must report zero, not a bound")
	}
}

func TestHistMerge(t *testing.T) {
	var a, b, want hist
	for i := 1; i <= 100; i++ {
		a.add(time.Duration(i) * time.Millisecond)
		want.add(time.Duration(i) * time.Millisecond)
	}
	for i := 101; i <= 200; i++ {
		b.add(time.Duration(i) * time.Millisecond)
		want.add(time.Duration(i) * time.Millisecond)
	}
	a.merge(&b)
	if a.n != want.n || math.Abs(a.sum-want.sum) > 1e-9 || a.min != want.min || a.max != want.max {
		t.Fatalf("merged = {n:%d sum:%f min:%f max:%f}, want {n:%d sum:%f min:%f max:%f}",
			a.n, a.sum, a.min, a.max, want.n, want.sum, want.min, want.max)
	}
	if a.counts != want.counts {
		t.Error("merged buckets differ from the buckets of the whole")
	}
}

func TestParseSize(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want int64
	}{
		{"4096", 4096}, {"4KiB", 4096}, {"4kib", 4096}, {"512MiB", 512 << 20},
		{"1GiB", 1 << 30}, {"1GB", 1000 * 1000 * 1000}, {"8M", 8 << 20}, {"512B", 512},
	} {
		got, err := parseSize(tc.in)
		if err != nil {
			t.Fatalf("parseSize(%q): %v", tc.in, err)
		}
		if got != tc.want {
			t.Errorf("parseSize(%q) = %d, want %d", tc.in, got, tc.want)
		}
	}
	for _, bad := range []string{"", "-1", "4 KiBs", "KiB", "1.5MiB"} {
		if _, err := parseSize(bad); err == nil {
			t.Errorf("parseSize(%q) was accepted", bad)
		}
	}
}

func TestHumanAndBits(t *testing.T) {
	if got := human(1536); got != "1.50 KiB" {
		t.Errorf("human(1536) = %q", got)
	}
	// 1.25 GB/s is the 10 GbE target of HA design §8.
	if got := bits(1.25e9); got != "10.00 Gbit/s" {
		t.Errorf("bits(1.25e9) = %q, want 10.00 Gbit/s", got)
	}
}
```

Create `test/bench/loadgen/promdelta_test.go`:

```go
package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// A real /_metrics excerpt, with the two families the report follows, a
// histogram (whose series must not be picked up by the delta) and a comment.
const beforeText = `# HELP kissmirror_client_requests_total Client requests, by result.
# TYPE kissmirror_client_requests_total counter
kissmirror_client_requests_total{repo="bench",format="raw",result="hit"} 10
kissmirror_client_requests_total{repo="bench",format="raw",result="miss"} 4
kissmirror_client_requests_total{repo="pypi",format="pypi",result="hit"} 1
# HELP kissmirror_client_response_bytes_total Body bytes sent to clients, by source.
# TYPE kissmirror_client_response_bytes_total counter
kissmirror_client_response_bytes_total{repo="bench",source="cache"} 4096
kissmirror_client_response_bytes_total{repo="bench",source="upstream"} 0
# TYPE kissmirror_client_request_duration_seconds histogram
kissmirror_client_request_duration_seconds_bucket{repo="bench",result="hit",le="0.01"} 9
kissmirror_store_bytes{repo="bench"} 123
`

const afterText = `kissmirror_client_requests_total{repo="bench",format="raw",result="hit"} 1010
kissmirror_client_requests_total{repo="bench",format="raw",result="miss"} 4
kissmirror_client_requests_total{repo="pypi",format="pypi",result="hit"} 1
kissmirror_client_response_bytes_total{repo="bench",source="cache"} 8196096
kissmirror_client_response_bytes_total{repo="bench",source="upstream"} 0
kissmirror_client_request_duration_seconds_bucket{repo="bench",result="hit",le="0.01"} 999
kissmirror_store_bytes{repo="bench"} 123
`

func TestParsePrometheus(t *testing.T) {
	s := parsePrometheus(beforeText)
	if got := s[`kissmirror_client_requests_total{repo="bench",format="raw",result="hit"}`]; got != 10 {
		t.Errorf("hit counter = %v, want 10", got)
	}
	if got := s[`kissmirror_store_bytes{repo="bench"}`]; got != 123 {
		t.Errorf("gauge = %v, want 123", got)
	}
	if _, ok := s["# HELP"]; ok {
		t.Error("a comment became a series")
	}
	// A line with a timestamp, which the format allows.
	s2 := parsePrometheus("some_total{a=\"b\"} 7 1700000000000\n")
	if got := s2[`some_total{a="b"}`]; got != 7 {
		t.Errorf("timestamped sample = %v, want 7", got)
	}
}

func TestDelta(t *testing.T) {
	d := delta(parsePrometheus(beforeText), parsePrometheus(afterText), followed)
	if len(d) != 2 {
		t.Fatalf("delta has %d series, want the two that moved: %v", len(d), d)
	}
	// Sorted by series, so the requests counter comes first.
	if d[0].Series != `kissmirror_client_requests_total{repo="bench",format="raw",result="hit"}` || d[0].Value != 1000 {
		t.Errorf("first delta = %+v", d[0])
	}
	if got := total(d, "kissmirror_client_requests_total"); got != 1000 {
		t.Errorf("requests delta = %v, want 1000", got)
	}
	if got := total(d, "kissmirror_client_response_bytes_total"); got != 8192000 {
		t.Errorf("bytes delta = %v, want 8192000", got)
	}
	if got := total(d, "kissmirror_client_request_duration_seconds_bucket"); got != 0 {
		t.Errorf("a family that is not followed leaked into the delta: %v", got)
	}
}

// A counter that only exists in the second snapshot counts from zero: that is
// what a series created during the run means.
func TestDeltaNewSeries(t *testing.T) {
	d := delta(snapshot{}, parsePrometheus(afterText), followed)
	if got := total(d, "kissmirror_client_requests_total"); got != 1015 {
		t.Errorf("requests delta from an empty snapshot = %v, want 1015", got)
	}
}

func TestMetricsURL(t *testing.T) {
	for in, want := range map[string]string{
		"http://host:8080/bench/":  "http://host:8080/_metrics",
		"http://host:8080/bench":   "http://host:8080/_metrics",
		"https://host:8443/bench/": "https://host:8443/_metrics",
		"http://host:8080/":        "http://host:8080/_metrics",
	} {
		if got := metricsURL(in); got != want {
			t.Errorf("metricsURL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestScrape(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(beforeText))
	}))
	defer srv.Close()
	s, err := scrape(srv.URL+"/_metrics", false)
	if err != nil {
		t.Fatal(err)
	}
	if len(s) == 0 {
		t.Fatal("the scrape returned nothing")
	}
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "no", http.StatusServiceUnavailable)
	}))
	defer bad.Close()
	if _, err := scrape(bad.URL+"/_metrics", false); err == nil {
		t.Error("a 503 scrape was accepted")
	}
}
```

Create `test/bench/loadgen/seed_test.go`:

```go
package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func smallTree(t *testing.T, dir string, small, large int) *manifest {
	t.Helper()
	m := &manifest{V: manifestVersion, Seed: 7,
		Small: classSpec{Count: small, Size: 1024}, Large: classSpec{Count: large, Size: 4096}}
	for i := range small {
		m.Files = append(m.Files, seedie{Path: fmt.Sprintf("small/%06d.bin", i), Size: 1024, Class: classSmall})
	}
	for i := range large {
		m.Files = append(m.Files, seedie{Path: fmt.Sprintf("large/%04d.bin", i), Size: 4096, Class: classLarge})
	}
	if err := generate(dir, m, io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := writeManifest(dir, m); err != nil {
		t.Fatal(err)
	}
	return m
}

// TestGenerateIsDeterministic: the same seed gives the same tree, and two
// files of the same size hold different bytes (the path is part of the seed,
// so a deduplicating filesystem cannot flatter the figure).
func TestGenerateIsDeterministic(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()
	smallTree(t, a, 3, 1)
	smallTree(t, b, 3, 1)
	first, err := os.ReadFile(filepath.Join(a, "small", "000000.bin"))
	if err != nil {
		t.Fatal(err)
	}
	again, err := os.ReadFile(filepath.Join(b, "small", "000000.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first, again) {
		t.Error("the same seed produced different bytes")
	}
	other, err := os.ReadFile(filepath.Join(a, "small", "000001.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(first, other) {
		t.Error("two files of the same size hold the same bytes")
	}
	if len(first) != 1024 {
		t.Errorf("file is %d bytes, want 1024", len(first))
	}
}

// A file that is already there with the right size is not rewritten: that is
// what makes a second seed on a live bench free.
func TestGenerateSkipsWhatIsThere(t *testing.T) {
	dir := t.TempDir()
	smallTree(t, dir, 2, 0)
	p := filepath.Join(dir, "small", "000000.bin")
	st, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	before := st.ModTime()
	smallTree(t, dir, 2, 0)
	st, err = os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if !st.ModTime().Equal(before) {
		t.Error("an existing file of the right size was rewritten")
	}
}

func TestManifestRoundTrip(t *testing.T) {
	dir := t.TempDir()
	m := smallTree(t, dir, 4, 2)
	back, err := readManifest(filepath.Join(dir, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(back.Files) != len(m.Files) || back.Seed != m.Seed || back.Large.Size != m.Large.Size {
		t.Fatalf("manifest round trip lost something: %+v", back)
	}
	pools := back.byClass()
	if len(pools[classSmall]) != 4 || len(pools[classLarge]) != 2 {
		t.Fatalf("pools = %d small, %d large", len(pools[classSmall]), len(pools[classLarge]))
	}
	// A manifest from another version is refused rather than guessed at.
	bad := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(bad, []byte(`{"v":99,"files":[{"path":"a","size":1,"class":"small"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := readManifest(bad); err == nil {
		t.Error("a manifest of an unknown version was accepted")
	}
}

// fakeMirror is a caching proxy in a dozen lines: it answers from the tree
// server and labels the answer the way KissMirror does. It is what the fill
// phase's own checks are tested against — the real thing is the integration
// test's job.
type fakeMirror struct {
	upstream   string
	alwaysMiss bool

	mu   sync.Mutex
	seen map[string]bool
}

func (f *fakeMirror) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	key := strings.TrimPrefix(r.URL.Path, "/")
	f.mu.Lock()
	first := !f.seen[key]
	f.seen[key] = true
	f.mu.Unlock()
	state := "hit"
	if first || f.alwaysMiss {
		state = "miss"
	}
	resp, err := http.Get(f.upstream + key)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	w.Header().Set(cacheHeader, state)
	w.Header().Set("Content-Length", resp.Header.Get("Content-Length"))
	w.WriteHeader(resp.StatusCode)
	if r.Method != http.MethodHead {
		io.Copy(w, resp.Body)
	}
}

func TestFillChecksTheCache(t *testing.T) {
	dir := t.TempDir()
	m := smallTree(t, dir, 6, 2)
	srv, addr, err := serveTree(dir, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	good := httptest.NewServer(&fakeMirror{upstream: "http://" + addr + "/", seen: map[string]bool{}})
	defer good.Close()
	rep, err := fill(context.Background(), good.URL+"/", m, 4, 3, 30*time.Second, false, io.Discard)
	if err != nil {
		t.Fatalf("fill against a mirror that caches: %v", err)
	}
	if rep.Misses != len(m.Files) || rep.Hits != 0 {
		t.Errorf("fill = %d misses, %d hits, want %d misses", rep.Misses, rep.Hits, len(m.Files))
	}
	if rep.Verified != 3+2 { // the small sample plus every large file, by HEAD
		t.Errorf("verified %d files, want 5", rep.Verified)
	}
	if rep.Bytes != m.bytes() {
		t.Errorf("filled %d bytes, want %d", rep.Bytes, m.bytes())
	}

	// A mirror that never caches must fail the sample check: without it the
	// bench would measure the upstream through a proxy and call it a hit rate.
	// The settle window is shortened so that the refusal is immediate.
	defer func(d time.Duration) { cacheSettle = d }(cacheSettle)
	cacheSettle = 50 * time.Millisecond
	bad := httptest.NewServer(&fakeMirror{upstream: "http://" + addr + "/", alwaysMiss: true, seen: map[string]bool{}})
	defer bad.Close()
	if _, err := fill(context.Background(), bad.URL+"/", m, 2, 2, 30*time.Second, false, io.Discard); err == nil {
		t.Error("a mirror that answered every request with a miss was accepted")
	}
}

func TestSampleOf(t *testing.T) {
	files := make([]seedie, 100)
	for i := range files {
		files[i] = seedie{Path: fmt.Sprintf("small/%06d.bin", i)}
	}
	got := sampleOf(files, 5)
	if len(got) != 5 {
		t.Fatalf("sampleOf(100, 5) took %d", len(got))
	}
	if got[0].Path == got[1].Path {
		t.Error("the sample is not spread over the tree")
	}
	if n := len(sampleOf(files[:3], 10)); n != 3 {
		t.Errorf("sampleOf(3, 10) took %d, want 3", n)
	}
	if sampleOf(nil, 3) != nil || sampleOf(files, 0) != nil {
		t.Error("an empty sample must be nil")
	}
}

func TestResultsMarkdown(t *testing.T) {
	r := &results{
		V: resultsVersion, Phase: "run", Label: "http", Mirror: "http://host:8080/bench/",
		StartedAt: time.Unix(0, 0).UTC(), Seconds: 10, Clients: 4, Mix: mix{Small: 90, Large: 10},
		Small: classSpec{Count: 10, Size: 4096}, Large: classSpec{Count: 2, Size: 1 << 20},
		Classes: map[string]*classResult{
			classSmall: {Clients: 3, Requests: 900, Bytes: 900 * 4096, RequestsPerSecond: 90, BytesPerSecond: 368640, P50Seconds: 0.001},
			classLarge: {Clients: 1, Requests: 100, Bytes: 100 << 20, RequestsPerSecond: 10, BytesPerSecond: 10 << 20, P50Seconds: 0.1, Cut: 1},
		},
		Total:         &classResult{Clients: 4, Requests: 1000, Bytes: 900*4096 + 100<<20, Cut: 1},
		MetricsTotals: map[string]float64{"kissmirror_client_requests_total": 1000, "kissmirror_client_response_bytes_total": 1},
		MetricsDelta:  []sample{{Series: `kissmirror_client_requests_total{repo="bench"}`, Value: 1000}},
	}
	md := r.Markdown()
	for _, want := range []string{
		"| class | clients | requests |", "| small | 3 |", "| large | 1 |", "**total**",
		"by client**: 3 loop on small files, 1 on large", "cut there",
		"http://host:8080/bench/", "kissmirror_client_requests_total",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("the table does not hold %q:\n%s", want, md)
		}
	}
}
```

Create `test/bench/loadgen/run_test.go`:

```go
package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// heldMirror answers the small files whole and holds the large ones open after
// their first chunk: a client that asks for one is still reading when the run's
// duration is up, which is the case the measurement has to get right.
type heldMirror struct {
	chunk  []byte
	size   int64
	closed chan struct{}
}

func (h *heldMirror) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set(cacheHeader, "hit")
	if !strings.Contains(r.URL.Path, "large/") {
		w.Header().Set("Content-Length", "16")
		w.WriteHeader(http.StatusOK)
		w.Write(make([]byte, 16))
		return
	}
	w.Header().Set("Content-Length", "1073741824") // never delivered whole
	w.WriteHeader(http.StatusOK)
	w.Write(h.chunk)
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	select {
	case <-h.closed:
	case <-r.Context().Done():
	}
}

// TestTheDeadlineCutsTheTransfersAndKeepsTheirBytes: the run's window is the
// duration and nothing else. A transfer still in flight when the duration is up
// is cancelled through the context, the bytes it had read are part of the
// throughput, and it is not an error — waiting for it instead would stretch the
// run into a drain during which fewer and fewer clients are active, and
// bytes/elapsed would then under-report the link.
func TestTheDeadlineCutsTheTransfersAndKeepsTheirBytes(t *testing.T) {
	const chunk = 64 << 10
	h := &heldMirror{chunk: make([]byte, chunk), closed: make(chan struct{})}
	srv := httptest.NewServer(h)
	t.Cleanup(func() { close(h.closed); srv.Close() })

	m := &manifest{V: manifestVersion, Seed: 1,
		Small: classSpec{Count: 1, Size: 16}, Large: classSpec{Count: 1, Size: 1 << 30},
		Files: []seedie{
			{Path: "small/000000.bin", Size: 16, Class: classSmall},
			{Path: "large/0000.bin", Size: 1 << 30, Class: classLarge},
		}}

	const clients = 3
	const duration = 300 * time.Millisecond
	start := time.Now()
	res, err := load(context.Background(), loadOptions{
		Mirror: srv.URL + "/", Manifest: m, Pools: m.byClass(), Clients: clients,
		Duration: duration, Mix: mix{Small: 0, Large: 100}, Seed: 1,
		Timeout: time.Minute, Label: "held", Scrape: false,
	}, testLog{t})
	if err != nil {
		t.Fatal(err)
	}
	large := res.Classes[classLarge]
	if large.Clients != clients {
		t.Errorf("a 0:100 mix put %d of %d clients on the large class", large.Clients, clients)
	}
	if large.Cut != clients {
		t.Errorf("%d transfers were cut at the deadline, want %d (one per client)", large.Cut, clients)
	}
	if res.Total.Errors != 0 {
		t.Errorf("a transfer the deadline cut was counted as an error: %v", res.ErrorSamples)
	}
	if want := int64(clients * chunk); large.Bytes != want {
		t.Errorf("the run counted %d bytes, and %d had been read before the deadline", large.Bytes, want)
	}
	// The window is the duration, not the duration plus a drain.
	if elapsed := time.Since(start); elapsed > duration+5*time.Second {
		t.Errorf("the run took %s for a %s duration: the deadline did not cut what was in flight", elapsed, duration)
	}
	if res.Seconds < duration.Seconds() {
		t.Errorf("the reported window is %.3f s, shorter than the duration %s", res.Seconds, duration)
	}
}

// TestTheProbeSaysWhenTheManifestIsEmpty: load's first request is a probe
// against one file of the manifest, and a manifest with neither a small nor a
// large file has none to probe. `run` refuses that combination before it gets
// here, so this is the last line of defence — and the difference between a
// sentence and an index-out-of-range panic in the middle of a paid run.
func TestTheProbeSaysWhenTheManifestIsEmpty(t *testing.T) {
	m := &manifest{V: manifestVersion, Seed: 1}
	_, err := load(context.Background(), loadOptions{
		Mirror: "http://127.0.0.1:1/", Manifest: m, Pools: m.byClass(), Clients: 1,
		Duration: time.Second, Mix: mix{Small: 90, Large: 10}, Seed: 1,
		Timeout: time.Second, Label: "empty", Scrape: false,
	}, testLog{t})
	if err == nil {
		t.Fatal("load returned no error for a manifest that holds no file at all")
	}
	if want := "loadgen: the manifest holds no small or large file"; !strings.Contains(err.Error(), want) {
		t.Errorf("load said %q, want it to name the empty manifest: %q", err, want)
	}
}

type testLog struct{ t *testing.T }

func (l testLog) Write(p []byte) (int, error) {
	l.t.Logf("%s", strings.TrimRight(string(p), "\n"))
	return len(p), nil
}
```

Create `test/bench/loadgen/integration_test.go`:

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
builtin_repos: false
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

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 -tags bench ./test/bench/...`
Expected: FAIL to build with `undefined: parseMix`, `undefined: newHistogram` and others.

- [ ] **Step 3: Write the implementation**

Create `test/bench/loadgen/main.go`:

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
  loadgen run  [flags]   N clients for D seconds against the filled cache

Run "loadgen seed -h" or "loadgen run -h" for the flags of a phase.`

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
	case "-h", "--help", "help":
		fmt.Fprintln(stdout, usage)
		return nil
	}
	fmt.Fprintln(stderr, usage)
	return fmt.Errorf("loadgen: %q is not a phase (seed, run)", args[0])
}
```

Create `test/bench/loadgen/seed.go`:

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
		mirror      = fs.String("mirror", "", "base URL of the mirror's raw repo, e.g. http://host:8080/bench/ (empty: generate and serve only)")
		smallN      = fs.Int("small", 10000, "number of small files (spec §13.1's metadata mix)")
		smallSize   = fs.String("small-size", "4KiB", "size of a small file")
		largeN      = fs.Int("large", 8, "number of large files")
		largeSize   = fs.String("large-size", "512MiB", "size of a large file")
		seed        = fs.Uint64("seed", 1, "seed of the generator; the same seed gives the same tree")
		concurrency = fs.Int("concurrency", 16, "parallel fills while the cache is being filled")
		sampleN     = fs.Int("verify-sample", 8, "files re-requested after the fill to prove they are hits")
		timeout     = fs.Duration("request-timeout", 10*time.Minute, "deadline of one fill request (a large file crosses the link twice)")
		insecure    = fs.Bool("insecure", false, "accept the mirror's certificate without verifying it (the self-signed HTTPS leg)")
		keep        = fs.Bool("keep", false, "keep serving the upstream after the fill, until SIGINT")
		out         = fs.String("out", "", "write the seed report as JSON to this file")
	)
	if err := fs.Parse(args); err != nil {
		// -h prints the flags and is not a failure; anything else has already
		// been reported by the flag package, usage included.
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return errFlags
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

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Errorf("loadgen: %w", err)
	}
	if err := os.WriteFile(path, append(b, '\n'), 0o644); err != nil {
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

Create `test/bench/loadgen/run.go`:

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
		mirror   = fs.String("mirror", "", "base URL of the mirror's raw repo, e.g. http://host:8080/bench/")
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
	)
	if err := fs.Parse(args); err != nil {
		// -h prints the flags and is not a failure; anything else has already
		// been reported by the flag package, usage included.
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return errFlags
	}
	if *mirror == "" {
		return fmt.Errorf("loadgen: --mirror is required")
	}
	if *clients < 1 {
		return fmt.Errorf("loadgen: --clients must be at least 1")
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

Create `test/bench/loadgen/stats.go`:

```go
package main

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

// Classes of request. The mix is expressed over these two, by client.
const (
	classSmall = "small"
	classLarge = "large"
)

// mix is the share of each class among the CLIENTS (spec §13.1: "a mix of
// small metadata files and large files"; plan D fixes the default at 90/10).
//
// By client and not by request: 4 KiB against 512 MiB is a ratio of 131 072,
// so a large transfer takes about a thousand times as long as a small one. A
// client that picked its class per request would spend ~99 % of the run inside
// a large transfer — on the reference node all 200 clients are inside their
// first 512 MiB file within a second of the start, the "small" figure is a
// handful of requests made before that, and the "large" p50 is the whole run.
// With the class fixed per client, `--mix 90:10` means 180 clients looping on
// small files and 20 on large ones, both classes are exercised from the first
// second to the last, and each figure means something on its own: the small
// clients measure metadata service (requests/s and latency under load), the
// large clients measure the link.
type mix struct {
	Small int `json:"small"`
	Large int `json:"large"`
}

// parseMix accepts "90:10" and "small:large=90:10" — the second is the form
// the design brief wrote, the first is what anyone types. Both weights must be
// non-negative and at least one positive; they are weights, not percentages,
// so "9:1" is the same mix as "90:10".
func parseMix(s string) (mix, error) {
	v := strings.TrimSpace(s)
	if _, rest, ok := strings.Cut(v, "="); ok {
		v = strings.TrimSpace(rest)
	}
	small, large, ok := strings.Cut(v, ":")
	if !ok {
		return mix{}, fmt.Errorf("loadgen: mix %q is not small:large", s)
	}
	a, err := strconv.Atoi(strings.TrimSpace(small))
	if err != nil {
		return mix{}, fmt.Errorf("loadgen: mix %q: small share: %w", s, err)
	}
	b, err := strconv.Atoi(strings.TrimSpace(large))
	if err != nil {
		return mix{}, fmt.Errorf("loadgen: mix %q: large share: %w", s, err)
	}
	if a < 0 || b < 0 || a+b == 0 {
		return mix{}, fmt.Errorf("loadgen: mix %q: the shares must be non-negative and not both zero", s)
	}
	return mix{Small: a, Large: b}, nil
}

func (m mix) String() string { return fmt.Sprintf("%d:%d", m.Small, m.Large) }

// counts is how many of n clients loop on each class. The share is rounded to
// the nearest client, and a class whose weight is positive always gets at
// least one client when there are two to give: a mix that asks for both
// classes must exercise both, and "99:1 with 50 clients" is one large client,
// not none. With a single client the larger weight takes it.
func (m mix) counts(n int) (small, large int) {
	if n < 1 {
		return 0, 0
	}
	switch {
	case m.Large == 0:
		return n, 0
	case m.Small == 0:
		return 0, n
	}
	total := m.Small + m.Large
	small = (n*m.Small + total/2) / total
	if n >= 2 {
		small = min(max(small, 1), n-1)
	}
	return small, n - small
}

// split assigns a class to every client: the first counts(n) clients loop on
// small files and the rest on large ones.
func (m mix) split(n int) []string {
	small, _ := m.counts(n)
	out := make([]string, max(n, 0))
	for i := range out {
		if i < small {
			out[i] = classSmall
		} else {
			out[i] = classLarge
		}
	}
	return out
}

// Latency histogram.
//
// Percentiles are read from exponential buckets rather than from a slice of
// every sample: a minute at a few hundred thousand requests a second is tens
// of millions of samples, and growing a slice during the measurement is the
// one allocation that would show up in the figure. The bucket ratio below
// bounds the error of a reported percentile; min, max, sum and count are
// exact.
const (
	histBase    = 20 * time.Microsecond // lower bound of the first bucket
	histPerDec  = 20                    // buckets per decade: a ratio of 10^(1/20) = 1.122
	histDecades = 7                     // 20 µs to 200 s
	histBuckets = histPerDec*histDecades + 2
)

var histRatio = math.Pow(10, 1.0/histPerDec)

// hist is a latency histogram in seconds.
type hist struct {
	counts [histBuckets]uint64
	n      uint64
	sum    float64
	min    float64
	max    float64
}

// bucket is the index d falls in. Everything below histBase lands in bucket 0
// and everything above the last bound in the last bucket, which is why max is
// kept exactly.
func bucket(d time.Duration) int {
	if d <= histBase {
		return 0
	}
	i := int(math.Log(float64(d)/float64(histBase))/math.Log(histRatio)) + 1
	if i >= histBuckets {
		return histBuckets - 1
	}
	return i
}

// bound is the upper bound of bucket i, in seconds.
func bound(i int) float64 {
	if i == 0 {
		return histBase.Seconds()
	}
	return histBase.Seconds() * math.Pow(histRatio, float64(i))
}

func (h *hist) add(d time.Duration) {
	s := d.Seconds()
	h.counts[bucket(d)]++
	h.n++
	h.sum += s
	if h.n == 1 || s < h.min {
		h.min = s
	}
	if s > h.max {
		h.max = s
	}
}

// merge folds another histogram in, which is how the per-client histograms
// become the per-class one without a lock during the run.
func (h *hist) merge(o *hist) {
	if o.n == 0 {
		return
	}
	for i := range o.counts {
		h.counts[i] += o.counts[i]
	}
	if h.n == 0 || o.min < h.min {
		h.min = o.min
	}
	if o.max > h.max {
		h.max = o.max
	}
	h.n += o.n
	h.sum += o.sum
}

// quantile is the q-th quantile in seconds, interpolated inside the bucket
// that holds it, and clamped to the exact min and max. q is in [0, 1].
func (h *hist) quantile(q float64) float64 {
	if h.n == 0 {
		return 0
	}
	target := q * float64(h.n)
	var cumulative float64
	lower := 0.0
	for i := range h.counts {
		c := float64(h.counts[i])
		if cumulative+c >= target && c > 0 {
			upper := bound(i)
			v := lower + (upper-lower)*(target-cumulative)/c
			return math.Min(math.Max(v, h.min), h.max)
		}
		cumulative += c
		lower = bound(i)
	}
	return h.max
}

func (h *hist) mean() float64 {
	if h.n == 0 {
		return 0
	}
	return h.sum / float64(h.n)
}

// parseSize reads "4KiB", "512MiB", "1GB", "4096". Powers of two carry the
// "i"; the decimal forms are accepted because people type them.
func parseSize(s string) (int64, error) {
	v := strings.TrimSpace(s)
	if v == "" {
		return 0, fmt.Errorf("loadgen: empty size")
	}
	units := []struct {
		suffix string
		mul    int64
	}{
		{"KiB", 1 << 10}, {"MiB", 1 << 20}, {"GiB", 1 << 30}, {"TiB", 1 << 40},
		{"KB", 1000}, {"MB", 1000 * 1000}, {"GB", 1000 * 1000 * 1000}, {"TB", 1000 * 1000 * 1000 * 1000},
		{"K", 1 << 10}, {"M", 1 << 20}, {"G", 1 << 30}, {"B", 1},
	}
	for _, u := range units {
		if rest, ok := cutSuffixFold(v, u.suffix); ok {
			n, err := strconv.ParseInt(strings.TrimSpace(rest), 10, 64)
			if err != nil {
				return 0, fmt.Errorf("loadgen: size %q: %w", s, err)
			}
			if n < 0 {
				return 0, fmt.Errorf("loadgen: size %q is negative", s)
			}
			return n * u.mul, nil
		}
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("loadgen: size %q is not a size (4KiB, 512MiB, 1GB, 4096): %w", s, err)
	}
	if n < 0 {
		return 0, fmt.Errorf("loadgen: size %q is negative", s)
	}
	return n, nil
}

func cutSuffixFold(s, suffix string) (string, bool) {
	if len(s) >= len(suffix) && strings.EqualFold(s[len(s)-len(suffix):], suffix) {
		return s[:len(s)-len(suffix)], true
	}
	return "", false
}

// human is a byte count in the unit a reader expects in a report.
func human(n float64) string {
	abs := math.Abs(n)
	switch {
	case abs >= 1<<40:
		return fmt.Sprintf("%.2f TiB", n/(1<<40))
	case abs >= 1<<30:
		return fmt.Sprintf("%.2f GiB", n/(1<<30))
	case abs >= 1<<20:
		return fmt.Sprintf("%.2f MiB", n/(1<<20))
	case abs >= 1<<10:
		return fmt.Sprintf("%.2f KiB", n/(1<<10))
	}
	return fmt.Sprintf("%.0f B", n)
}

// bits is a bit rate, the unit a network link is sold in: what the 10 GbE
// acceptance of HA design §8 is read against.
func bits(bytesPerSecond float64) string {
	b := bytesPerSecond * 8
	switch {
	case b >= 1e9:
		return fmt.Sprintf("%.2f Gbit/s", b/1e9)
	case b >= 1e6:
		return fmt.Sprintf("%.1f Mbit/s", b/1e6)
	}
	return fmt.Sprintf("%.0f kbit/s", b/1e3)
}

// ms formats a latency in the unit the report uses.
func ms(seconds float64) string { return fmt.Sprintf("%.2f ms", seconds*1000) }
```

Create `test/bench/loadgen/promdelta.go`:

```go
package main

import (
	"crypto/tls"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
)

// The counters the report follows across a run. They are the client-facing
// families of spec §11.4; a run that served hits must show the same request
// count and the same byte count as the clients measured, and a difference is
// the interesting part of the figure (a request the mirror answered but the
// client never counted, or the other way round).
var followed = []string{
	"kissmirror_client_requests_total",
	"kissmirror_client_response_bytes_total",
}

// sample is one Prometheus series: the name with its labels exactly as
// exposed, and its value.
type sample struct {
	Series string  `json:"series"` // name{label="value",…}, labels sorted
	Value  float64 `json:"value"`
}

// snapshot is a parsed /_metrics document, by series.
type snapshot map[string]float64

// parsePrometheus reads the text exposition format: comments are skipped, and
// a line is "<name>[{labels}] <value>[ timestamp]". Anything that does not
// parse as a float is skipped rather than fatal: a scrape is context for the
// figure, not the figure.
func parsePrometheus(text string) snapshot {
	out := snapshot{}
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		// The series ends at the closing brace when there are labels (a label
		// value may hold spaces, so splitting on whitespace from the left
		// would cut one in half), and at the first space otherwise. What
		// follows is the value and, optionally, a timestamp.
		var series, rest string
		if i := strings.IndexByte(line, '{'); i >= 0 {
			j := strings.LastIndexByte(line, '}')
			if j < i {
				continue
			}
			series, rest = line[:j+1], line[j+1:]
		} else {
			i := strings.IndexAny(line, " \t")
			if i < 0 {
				continue
			}
			series, rest = line[:i], line[i:]
		}
		fields := strings.Fields(rest)
		if len(fields) == 0 {
			continue
		}
		v, err := strconv.ParseFloat(fields[0], 64)
		if err != nil {
			continue
		}
		out[series] = v
	}
	return out
}

// name is the metric name of a series, without its labels.
func metricName(series string) string {
	if i := strings.IndexByte(series, '{'); i >= 0 {
		return series[:i]
	}
	return series
}

// delta reports after − before for every series of the followed families,
// dropping the ones that did not move. A series that appears only in the
// second snapshot counts from zero, which is what a counter that was created
// during the run means.
func delta(before, after snapshot, families []string) []sample {
	keep := map[string]bool{}
	for _, f := range families {
		keep[f] = true
	}
	var out []sample
	for series, v := range after {
		if !keep[metricName(series)] {
			continue
		}
		if d := v - before[series]; d != 0 {
			out = append(out, sample{Series: series, Value: d})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Series < out[j].Series })
	return out
}

// total sums the deltas of one family, which is the number a report compares
// with what the clients counted.
func total(deltas []sample, family string) float64 {
	var sum float64
	for _, s := range deltas {
		if metricName(s.Series) == family {
			sum += s.Value
		}
	}
	return sum
}

// scrape fetches a /_metrics document. It is deliberately forgiving: the
// mirror may be behind a certificate the bench does not trust (--insecure),
// and a bench whose scrape failed still has its client-side figures.
func scrape(url string, insecure bool) (snapshot, error) {
	c := &http.Client{
		Timeout: 30 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig:   &tls.Config{InsecureSkipVerify: insecure}, //nolint:gosec // the bench certificate is self-signed on purpose
			DisableKeepAlives: true,
		},
	}
	resp, err := c.Get(url)
	if err != nil {
		return nil, fmt.Errorf("loadgen: scrape %s: %w", url, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, fmt.Errorf("loadgen: scrape %s: %w", url, err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("loadgen: scrape %s: status %d", url, resp.StatusCode)
	}
	return parsePrometheus(string(body)), nil
}

// metricsURL derives the mirror's metrics endpoint from the repo base URL the
// bench drives: /_metrics is on the same listener (spec §11.1).
func metricsURL(mirror string) string {
	base := strings.TrimSuffix(mirror, "/")
	// Strip the repo (and anything under it): the endpoint is at the root.
	if i := strings.Index(base, "://"); i >= 0 {
		host := base[i+3:]
		if j := strings.IndexByte(host, '/'); j >= 0 {
			base = base[:i+3+j]
		}
	}
	return base + "/_metrics"
}
```

Create `test/bench/loadgen/report.go`:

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
	Mix       mix       `json:"mix"`
	Small     classSpec `json:"small"`
	Large     classSpec `json:"large"`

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
		V: resultsVersion, Phase: "run", Label: o.Label, Mirror: o.Mirror,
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
	if len(before) > 0 && len(after) > 0 {
		res.MetricsDelta = delta(before, after, followed)
		res.MetricsTotals = map[string]float64{}
		for _, f := range followed {
			res.MetricsTotals[f] = total(res.MetricsDelta, f)
		}
	}
	return res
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

	if len(r.MetricsTotals) > 0 {
		fmt.Fprintln(&b, "The mirror's own counters over the same window (spec §11.4):")
		fmt.Fprintln(&b)
		fmt.Fprintln(&b, "| series | delta |")
		fmt.Fprintln(&b, "|---|---:|")
		for _, s := range r.MetricsDelta {
			fmt.Fprintf(&b, "| `%s` | %.0f |\n", s.Series, s.Value)
		}
		fmt.Fprintln(&b)
		req := r.MetricsTotals["kissmirror_client_requests_total"]
		bytes := r.MetricsTotals["kissmirror_client_response_bytes_total"]
		note := ""
		if r.Total.Cut > 0 {
			note = fmt.Sprintf(" — the mirror counts a request when it answers, so the %d transfers "+
				"the deadline cut are its and not the clients'", r.Total.Cut)
		}
		fmt.Fprintf(&b, "- mirror requests %.0f vs client requests %d (%+.0f)%s\n",
			req, r.Total.Requests, req-float64(r.Total.Requests), note)
		fmt.Fprintf(&b, "- mirror bytes %s vs client bytes %s (%+.0f B)\n\n", human(bytes), human(float64(r.Total.Bytes)), bytes-float64(r.Total.Bytes))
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

Create `test/bench/local.sh`:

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
builtin_repos: false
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

- [ ] **Step 4: Run the tests**

Run: `gofmt -l . ; go vet ./... && go vet -tags bench ./test/... && CGO_ENABLED=1 go test -race -count=3 ./test/bench/... && go test -tags bench -count=1 ./test/bench/...`
Expected: `gofmt` prints nothing, `vet` is silent, PASS. The tagged integration test seeds and runs 3 s against a loopback `bin/kissmirror` (build it first with `make build`); it skips without the binary.

- [ ] **Step 5: Commit**

```bash
git add test/bench test/bench/loadgen
git commit -m "test(bench): the load generator"
```

---

### Task 10: The crash, figures and live suites

`make crash` (tag `crash`): the real binary is killed with `kill -9` during first fills (the fixture serving held large bodies) and restarted — no partial object is served (every object matches its sidecar's size and hash, every cached path answers the sidecar's size) and `tmp/` is empty; the same during a replace (a held copy invalidated and fetched again, the fill held after the sidecar rename) — never the old bytes under the new sidecar; `index.sqlite` deleted and the service unaffected during the rebuild, the index back afterwards. The **figures test**: after a scripted run with known traffic, `/_status`, `/_metrics` and the stats table (through `admin status` and the index after shutdown) report the same hits, misses and bytes — within one snapshot period, since the current hour's delta is in the document. `make e2e-live` (tag `live`): the real binary with no configuration file against pypi.org — pip, uv and poetry (the matrix's images) install `jupyterlab` cold then warm, the warm run fetching no file (upstream bytes under a small threshold; pages may be revalidated); skipped without network or Docker unless `KISSMIRROR_E2E_REQUIRE=1`; nightly in CI, never blocking. The e2e harness's instance binds `admin_listen` to `127.0.0.1:0` so suites can run side by side.

**Files:**

- Test: `test/crash/harness_test.go`
- Test: `test/crash/upstream_test.go`
- Test: `test/crash/status_test.go`
- Test: `test/crash/crash_test.go`
- Test: `test/crash/replace_test.go`
- Test: `test/crash/figures_test.go`
- Test: `test/live/live_test.go`
- Test: `test/e2e/instance_test.go`

**Interfaces:**
- Consumes: the binary, `test/e2e/fixture`, the admin API, `/_status` (`index_ready`, `repos[].total`/`day`).
- Produces: the suites; `test/crash/harness_test.go` (an instance that survives its own process: start, kill, restart; `eventually`).

- [ ] **Step 1: Write the failing tests**

Create `test/crash/harness_test.go`:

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
builtin_repos: false
shutdown_drain: 0s
log: { level: info, format: json }
repos:
  raw:
    format: raw
    upstreams:
      - name: files
        url: %q
        # Long enough that nothing in the suite is a revalidation: what is
        # measured is hits, misses and what survived a kill.
        ttl: 8760h
`, in.data, upstreamURL)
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

Create `test/crash/upstream_test.go`:

```go
//go:build crash

package crash

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/jonhicks/kissmirror/test/e2e/fixture"
)

// The upstream of the crash suite is the offline e2e fixture (its raw tree:
// an example tarball, a multi-megabyte blob and a text file, all of known
// size) with one addition: a family of large bodies under slow/ that stop
// after their first chunk and stay open until the test lets them go.
//
// That is what a `kill -9` "during fills" needs. Timing a kill against a fast
// body would be a race dressed up as a test; here every client is known to be
// mid-download, because the upstream itself says so — it signals once it has
// flushed the first chunk and then blocks. No sleep synchronises anything.
type upstream struct {
	*fixture.Upstream
	srv *httptest.Server

	slowSize int64

	mu      sync.Mutex
	started map[string]chan struct{} // per path, closed once the first chunk is out
	release chan struct{}            // closed to let the held bodies finish
	fast    bool                     // after the restart: no holding, full bodies

	// The mutable file is what a revalidation finds changed: its bytes are
	// whatever the test last set, and one fill of it can be held open the way
	// the slow paths are, so that a kill lands in the middle of a replace.
	mutable     []byte
	mutableHold chan struct{}
	mutableAt   chan struct{}
}

// mutablePath is the key whose content the test changes under the mirror.
const mutablePath = "mutable/000.bin"

// slowPath is the key of the nth held body, under the repo and under the
// upstream's raw tree alike.
func slowPath(n int) string { return fmt.Sprintf("slow/%03d.bin", n) }

func startUpstream(t *testing.T, slowSize int64, paths int) *upstream {
	t.Helper()
	u := &upstream{
		Upstream: fixture.New(fixture.Options{Raw: true, LargeMiB: 8}),
		slowSize: slowSize,
		started:  map[string]chan struct{}{},
		release:  make(chan struct{}),
	}
	for i := range paths {
		u.started[slowPath(i)] = make(chan struct{})
	}
	mux := http.NewServeMux()
	mux.Handle("/raw/slow/", http.HandlerFunc(u.serveSlow))
	mux.Handle("/raw/"+mutablePath, http.HandlerFunc(u.serveMutable))
	mux.Handle("/", u.Upstream.Handler())
	u.srv = httptest.NewServer(mux)
	t.Cleanup(u.srv.Close)
	return u
}

func (u *upstream) url() string { return u.srv.URL + "/raw/" }

// started returns the channel that closes when that path's body has begun.
func (u *upstream) begun(path string) chan struct{} {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.started[path]
}

// goFast lets every held body finish and serves whole bodies from then on,
// which is what the restarted instance needs to fill the objects properly.
func (u *upstream) goFast() {
	u.mu.Lock()
	if !u.fast {
		u.fast = true
		close(u.release)
	}
	u.mu.Unlock()
}

// body is the deterministic content of a slow path: the same bytes whatever
// the mode, so that what the mirror stored after the restart can be compared
// with what the upstream holds.
func (u *upstream) body(path string) []byte {
	out := make([]byte, u.slowSize)
	seed := byte(len(path))
	for i := range out {
		out[i] = byte(i%251) ^ seed
	}
	return out
}

// setMutable changes what the mutable path answers from now on: the upstream
// file a revalidation will find different. It answers no conditional request,
// so a revalidation is always a 200 with a body — a replace, which is the
// window spec §4.5 protects with the stamp.
func (u *upstream) setMutable(b []byte) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.mutable = b
}

// holdMutable arms one held answer and returns the channel that closes once
// its first chunk is out: at that point a fill is certainly in flight, with
// bytes in tmp/ and the old pair still whole on disk. No sleep is involved —
// the upstream itself says when the test may kill.
func (u *upstream) holdMutable() <-chan struct{} {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.mutableHold = make(chan struct{})
	u.mutableAt = make(chan struct{})
	return u.mutableAt
}

// releaseMutable lets a held answer finish and stops holding new ones.
func (u *upstream) releaseMutable() {
	u.mu.Lock()
	hold := u.mutableHold
	u.mutableHold, u.mutableAt = nil, nil
	u.mu.Unlock()
	if hold != nil {
		close(hold)
	}
}

func (u *upstream) serveMutable(w http.ResponseWriter, r *http.Request) {
	u.mu.Lock()
	body, hold, at := u.mutable, u.mutableHold, u.mutableAt
	u.mutableAt = nil // only the first held answer signals; a second is not held
	if at == nil {
		hold = nil
	}
	u.mu.Unlock()
	if body == nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", fmt.Sprint(len(body)))
	w.WriteHeader(http.StatusOK)
	if hold == nil || len(body) <= firstChunk {
		w.Write(body)
		return
	}
	w.Write(body[:firstChunk])
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	close(at)
	select {
	case <-hold:
		w.Write(body[firstChunk:])
	case <-r.Context().Done():
	}
}

const firstChunk = 64 << 10

func (u *upstream) serveSlow(w http.ResponseWriter, r *http.Request) {
	key := r.URL.Path[len("/raw/"):]
	u.mu.Lock()
	ch, known := u.started[key]
	fast := u.fast
	u.mu.Unlock()
	if !known {
		http.NotFound(w, r)
		return
	}
	body := u.body(key)
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", fmt.Sprint(len(body)))
	w.WriteHeader(http.StatusOK)
	if fast {
		w.Write(body)
		return
	}
	// One chunk, flushed, then the body hangs: every reader is now certainly
	// mid-download, with bytes in the mirror's tmp/ and nothing committed.
	w.Write(body[:firstChunk])
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	u.mu.Lock()
	select {
	case <-ch:
	default:
		close(ch)
	}
	u.mu.Unlock()
	select {
	case <-u.release:
		w.Write(body[firstChunk:])
	case <-r.Context().Done():
	}
}
```

Create `test/crash/status_test.go`:

```go
//go:build crash

package crash

import (
	"encoding/json"
	"io"
	"net/http"
	"testing"
	"time"
)

// /_status is plan D's ruling 3: one versioned JSON document ("v": 1) carrying
// what the dashboard draws — the store, the repos, their counters, and whether
// the index is ready. This file is the suite's view of it: only the fields two
// tests read, so that a field added to the document does not touch this file,
// and a field nothing here asserts is not parsed at all.
//
// Two things about that document shape the tests below.
//
// Its **counters are live**. The store figures come from a snapshot the
// aggregates worker refreshes every 30 seconds (§10), which is why this file
// does not read them, but the per-repo counters are the index's stats rows plus
// the tallies this process has not flushed yet, so /_status reports the same
// hits, misses and bytes as /_metrics at every instant of this process's life.
// There is therefore nothing to wait for except the first aggregates pass,
// which is what brings a repo into the document at all.
//
// "Index rebuilding" is the false state of `index_ready`.
//
// The endpoint is not optional: a /_status that 404s is a failure of this
// suite, not a binary it makes allowances for.

type statusDoc struct {
	V          int          `json:"v"`
	Version    string       `json:"version"`
	IndexReady bool         `json:"index_ready"`
	Repos      []statusRepo `json:"repos"`
}

// statusRepo is one repo of that document: its identity, and its counters over
// the last 24 hours and over all time.
type statusRepo struct {
	Name   string         `json:"name"`
	Format string         `json:"format"`
	Bytes  int64          `json:"bytes"`
	Day    statusCounters `json:"day"`
	Total  statusCounters `json:"total"`
}

type statusCounters struct {
	ClientRequests    int64 `json:"client_requests"`
	Hits              int64 `json:"hits"`
	Misses            int64 `json:"misses"`
	BytesFromCache    int64 `json:"bytes_from_cache"`
	BytesFromUpstream int64 `json:"bytes_from_upstream"`
}

func (c statusCounters) bytes() int64 { return c.BytesFromCache + c.BytesFromUpstream }

func (d statusDoc) rebuilding() bool { return !d.IndexReady }

func (d statusDoc) repo(name string) (statusRepo, bool) {
	for _, r := range d.Repos {
		if r.Name == name {
			return r, true
		}
	}
	return statusRepo{}, false
}

// fetchStatus reads /_status. Anything but a 200 carrying the document this
// suite knows is a failure: both the endpoint and the counters in it are
// features that have landed (plan D ruling 3), and a test that skipped when
// they were missing would hide the day one of them goes away.
func fetchStatus(t *testing.T, in *instance) statusDoc {
	t.Helper()
	resp, err := http.Get(in.url("/_status"))
	if err != nil {
		t.Fatalf("GET /_status: %v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("GET /_status: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /_status: status %d: %s", resp.StatusCode, body)
	}
	var doc statusDoc
	if err := json.Unmarshal(body, &doc); err != nil {
		t.Fatalf("GET /_status: the body is not the document this suite expects: %v\n%s", err, body)
	}
	if doc.V != 1 {
		t.Fatalf("GET /_status: document version %d, want 1 (plan D ruling 3)", doc.V)
	}
	return doc
}

// waitIndexReady blocks until /_status stops saying that the index is being
// rebuilt.
func waitIndexReady(t *testing.T, in *instance) {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for {
		if !fetchStatus(t, in).rebuilding() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("/_status still says the index is rebuilding after a minute")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// statusFigureLag is how long /_status is given to show a repo's traffic. The
// counters themselves are live — the document adds the tallies this process has
// not flushed yet to the rows it has — so what is waited for is the first
// aggregates pass that puts the repo in the document at all: one snapshot
// period (30 s), plus margin for a pass that fell just before the traffic.
const statusFigureLag = 45 * time.Second

// waitStatusFigures polls until the document covers the traffic the test made,
// and returns that repo's entry.
func waitStatusFigures(t *testing.T, in *instance, repo string, wantRequests int64) statusRepo {
	t.Helper()
	deadline := time.Now().Add(statusFigureLag)
	var last statusRepo
	for {
		doc := fetchStatus(t, in)
		r, found := doc.repo(repo)
		if !found {
			if time.Now().After(deadline) {
				t.Fatalf("/_status names no repo %q after %s: %+v", repo, statusFigureLag, doc.Repos)
			}
			time.Sleep(250 * time.Millisecond)
			continue
		}
		last = r
		if r.Total.ClientRequests >= wantRequests {
			return r
		}
		if time.Now().After(deadline) {
			t.Fatalf("/_status still reports %d client requests for %q after %s, and the run made %d "+
				"(the document adds the unflushed tallies to the stats rows, so it is not allowed to lag "+
				"/_metrics at all): %+v",
				last.Total.ClientRequests, repo, statusFigureLag, wantRequests, last)
		}
		time.Sleep(250 * time.Millisecond)
	}
}
```

Create `test/crash/crash_test.go`:

```go
//go:build crash

// Package crash is the crash suite of spec §13.1 and the figures test of the
// same section.
//
//		make crash
//
//	  - `kill -9` during fills, restart, and no partial object is ever served:
//	    every object matches its sidecar's size and hash, and tmp/ is empty
//	    (§13.2 item 6).
//	  - delete index.sqlite, restart, the service is unaffected and the index
//	    comes back (§13.2 item 7).
//	  - the figures test: after a scripted run with known traffic, /_status,
//	    /_metrics and the stats table report the same hits, misses and bytes
//	    (§13.2 item 9) — in figures_test.go.
//
// It needs the real binary and nothing else: the upstream is the offline e2e
// fixture, so there is no Docker and no network. It is behind the `crash` tag
// because a suite that kills processes has no business running inside
// `go test ./...`.
package crash

import (
	"bytes"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/test/e2e/fixture"
)

// cached is what the suite fills before it does anything violent: the three
// files of the fixture's raw tree, whose sizes it knows.
func cachedPaths() []string {
	return []string{fixture.RawExamplePath, fixture.RawLargePath, "notes/README.txt"}
}

// TestKillDuringFillsServesNoPartialObject is §13.2 item 6.
func TestKillDuringFillsServesNoPartialObject(t *testing.T) {
	const holders = 4
	u := startUpstream(t, 16<<20, holders)
	in := newInstance(t, u.url())
	in.start()

	// Something whole in the store first, so that the walk after the crash has
	// objects to confirm as well as fills to have discarded.
	for _, p := range cachedPaths() {
		body, cache, status := in.get("/raw/" + p)
		if status != http.StatusOK {
			t.Fatalf("GET %s: status %d", p, status)
		}
		if cache != "miss" {
			t.Errorf("the first GET of %s said %q, want miss", p, cache)
		}
		if want := u.Blob(p); !bytes.Equal(body, want) {
			t.Errorf("GET %s returned %d bytes, the upstream holds %d", p, len(body), len(want))
		}
		in.waitCached("/raw/" + p)
	}

	// Four clients, four distinct keys, all held by the upstream after their
	// first chunk. When the last channel closes, every one of them is in the
	// middle of a fill, with bytes in tmp/ and nothing committed.
	var wg sync.WaitGroup
	for i := range holders {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			resp, err := http.Get(in.url("/raw/" + slowPath(i)))
			if err != nil {
				return // the crash cuts this connection: that is the point
			}
			defer resp.Body.Close()
			io.Copy(io.Discard, resp.Body)
		}(i)
	}
	for i := range holders {
		<-u.begun(slowPath(i))
	}
	// The upstream closes `begun` as soon as its first chunk is in the socket,
	// and the fill publishes the answer to the client before it asks the store
	// for a temporary file — so the file need not be there the instant the last
	// channel closes. replace_test.go waits for the same effect; waiting here
	// too is what keeps this sanity check from failing a run it would then have
	// killed mid-fill anyway.
	eventually(t, "a temporary file while four fills are in flight", func() bool {
		return countFiles(t, filepath.Join(in.data, "tmp")) > 0
	})

	in.kill()
	wg.Wait()
	u.goFast() // the restarted instance must be able to fill these keys properly

	in.start()

	// tmp/ is empty: the store clears what a crash left behind when it opens
	// (spec §4.5, §13.1).
	if n := countFiles(t, filepath.Join(in.data, "tmp")); n != 0 {
		t.Errorf("tmp/ still holds %d files after the restart", n)
	}

	// Every object matches its own sidecar, in size and in hash. A fill that
	// was cut wrote into tmp/ and never renamed, so it must not appear here at
	// all; one that appeared and was short would be a partial object served as
	// a whole one.
	objects := walkStore(t, in.data)
	if len(objects) < len(cachedPaths()) {
		t.Fatalf("the store holds %d objects, and %d were fetched whole before the crash", len(objects), len(cachedPaths()))
	}
	orphanedSidecar := map[string]bool{}
	for _, o := range objects {
		sum, size, ok := hashFile(t, o.path)
		if !ok {
			// A sidecar whose object is not there: legal after a kill between
			// steps 2 and 3 of §4.5. It is not a partial object — there are no
			// bytes at all — and what must happen is a refetch, asserted below.
			t.Logf("%s: a sidecar without an object (a kill between the sidecar rename and the object rename)", o.meta.Key)
			orphanedSidecar[o.meta.Key] = true
			continue
		}
		if size != o.meta.Size {
			t.Errorf("%s: the object is %d bytes, its sidecar says %d", o.meta.Key, size, o.meta.Size)
		}
		if sum != o.meta.SHA256 {
			t.Errorf("%s: the object hashes to %s, its sidecar says %s", o.meta.Key, sum, o.meta.SHA256)
		}
	}

	// And what is served is what the sidecar describes, byte for byte — or, for
	// a sidecar the crash left without an object, a fresh fetch of the whole
	// file from the upstream.
	for _, o := range objects {
		body, cache, status := in.get("/raw/" + o.meta.Key)
		if status != http.StatusOK {
			t.Errorf("GET %s after the restart: status %d", o.meta.Key, status)
			continue
		}
		if orphanedSidecar[o.meta.Key] {
			if cache != "miss" {
				t.Errorf("GET %s answered %q: a sidecar without an object describes no bytes, so it must be refetched",
					o.meta.Key, cache)
			}
			if want := u.Blob(o.meta.Key); want != nil && !bytes.Equal(body, want) {
				t.Errorf("GET %s returned %d bytes, the upstream holds %d", o.meta.Key, len(body), len(want))
			}
			continue
		}
		if int64(len(body)) != o.meta.Size {
			t.Errorf("GET %s returned %d bytes, the sidecar says %d", o.meta.Key, len(body), o.meta.Size)
		}
		if got := sha256Of(body); got != o.meta.SHA256 {
			t.Errorf("GET %s returned bytes hashing to %s, the sidecar says %s", o.meta.Key, got, o.meta.SHA256)
		}
	}

	// The keys whose fill was killed: whatever the restart does with them, a
	// client asks for one and gets the whole file, never the first chunk.
	for i := range holders {
		p := slowPath(i)
		body, _, status := in.get("/raw/" + p)
		if status != http.StatusOK {
			t.Fatalf("GET %s after the restart: status %d", p, status)
		}
		if want := u.body(p); !bytes.Equal(body, want) {
			t.Errorf("GET %s after the restart returned %d bytes, the upstream holds %d: a fill that was cut "+
				"was served as if it were whole", p, len(body), len(want))
		}
	}
}

// TestIndexDeletedComesBack is §13.2 item 7: the index is disposable.
func TestIndexDeletedComesBack(t *testing.T) {
	u := startUpstream(t, 1<<20, 0)
	in := newInstance(t, u.url())
	in.start()
	for _, p := range cachedPaths() {
		if _, _, status := in.get("/raw/" + p); status != http.StatusOK {
			t.Fatalf("GET %s: status %d", p, status)
		}
		in.waitCached("/raw/" + p)
	}
	objects := walkStore(t, in.data)
	if len(objects) != len(cachedPaths()) {
		t.Fatalf("the store holds %d objects, want %d", len(objects), len(cachedPaths()))
	}
	in.stop()

	// The index is deleted, not corrupted: the store is the truth and the
	// index is rebuilt from it (spec §9.3).
	for _, suffix := range []string{"", "-wal", "-shm"} {
		p := filepath.Join(in.data, index.FileName+suffix)
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			t.Fatalf("removing %s: %v", p, err)
		}
	}

	in.start()
	// Service during the rebuild: /_health answered before this line (start
	// waits for it), and every cached path is served from the store, which
	// needs no index at all.
	for _, o := range objects {
		body, cache, status := in.get("/raw/" + o.meta.Key)
		if status != http.StatusOK {
			t.Errorf("GET %s while the index rebuilds: status %d", o.meta.Key, status)
			continue
		}
		if cache != "hit" {
			t.Errorf("GET %s while the index rebuilds: %q, want hit — the store answers without the index", o.meta.Key, cache)
		}
		if int64(len(body)) != o.meta.Size {
			t.Errorf("GET %s while the index rebuilds: %d bytes, want %d", o.meta.Key, len(body), o.meta.Size)
		}
	}

	// /_status's index_ready is what says the rebuild is over (plan D ruling
	// 3); asserting the index's contents before it would be a race.
	waitIndexReady(t, in)

	in.stop()
	ix, err := index.Open(filepath.Join(in.data, index.FileName))
	if err != nil {
		t.Fatalf("opening the rebuilt index: %v", err)
	}
	defer ix.Close()
	rows := 0
	if err := ix.Each(t.Context(), func(index.Row) error { rows++; return nil }); err != nil {
		t.Fatal(err)
	}
	if rows != len(objects) {
		t.Errorf("the rebuilt index holds %d rows and the store %d objects", rows, len(objects))
	}
}

// countFiles counts the regular files under a directory, which is how tmp/ is
// checked before and after a crash.
func countFiles(t *testing.T, dir string) int {
	t.Helper()
	n := 0
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			n++
		}
		return nil
	})
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("walking %s: %v", dir, err)
	}
	return n
}
```

Create `test/crash/replace_test.go`:

```go
//go:build crash

package crash

import (
	"bytes"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestKillDuringAReplaceNeverServesTheOldBytesUnderTheNewSidecar is the other
// half of §13.2 item 6. The first crash test kills during a *first* fill, where
// a partial object can only ever sit in tmp/ and the store is untouched. The
// dangerous window of spec §4.5 is a **replace**: a revalidation that got a 200
// writes the new sidecar and then renames the new object over the old one, and
// a crash between those two steps leaves the old bytes under a sidecar that
// describes the new ones. That is what the stamp — the object's modification
// time and size, checked against the sidecar on every lookup — exists for, and
// nothing in the suite exercised it.
//
// The test has two legs.
//
//  1. The real crash: the upstream file changes, the held copy is invalidated
//     through the admin API, the fill of the revalidation is held open by the
//     upstream after its first chunk, and the process is killed there. What is
//     on disk afterwards must be a whole pair, and the next GET must give the
//     new bytes.
//  2. The window itself. Between the sidecar rename and the object rename
//     there is no I/O to hold: it is a few microseconds of in-process work, and
//     timing a kill into it would be a race dressed up as a test. So the state
//     is built on disk while nothing is running — the sidecar of the new file
//     over the bytes of the old one, exactly what that crash leaves — and the
//     restarted instance must refuse to serve those bytes: it has no copy it
//     can describe, so it fetches the file again.
func TestKillDuringAReplaceNeverServesTheOldBytesUnderTheNewSidecar(t *testing.T) {
	u := startUpstream(t, 1<<20, 0)
	v1 := fillBytes('1', 512<<10)
	u.setMutable(v1)

	in := newInstance(t, u.url())
	in.start()

	body, cache, status := in.get("/raw/" + mutablePath)
	if status != http.StatusOK || cache != "miss" {
		t.Fatalf("the first GET of %s: status %d, %q", mutablePath, status, cache)
	}
	if !bytes.Equal(body, v1) {
		t.Fatalf("the first GET returned %d bytes, the upstream holds %d", len(body), len(v1))
	}
	in.waitCached("/raw/" + mutablePath)

	// Leg 1: killed in the middle of the replace.
	v2 := fillBytes('2', 768<<10) // a different length as well as different bytes
	u.setMutable(v2)
	in.invalidate("raw", mutablePath)

	begun := u.holdMutable()
	done := make(chan struct{})
	go func() {
		defer close(done)
		resp, err := http.Get(in.url("/raw/" + mutablePath))
		if err != nil {
			return // the crash cuts this connection: that is the point
		}
		defer resp.Body.Close()
		io.Copy(io.Discard, resp.Body)
	}()
	<-begun
	// The upstream holds its body once the headers are out; the fill creates
	// its temporary file a moment later, after it has published the answer.
	eventually(t, "the fill's temporary file", func() bool { return countFiles(t, filepath.Join(in.data, "tmp")) > 0 })
	in.kill()
	<-done
	u.releaseMutable()

	in.start()
	if n := countFiles(t, filepath.Join(in.data, "tmp")); n != 0 {
		t.Errorf("tmp/ still holds %d files after the restart", n)
	}
	assertStoreIsWhole(t, in)

	body, _, status = in.get("/raw/" + mutablePath)
	if status != http.StatusOK {
		t.Fatalf("GET %s after the crash: status %d", mutablePath, status)
	}
	if bytes.Equal(body, v1) {
		t.Fatalf("GET %s after a crash in the middle of a replace returned the OLD bytes", mutablePath)
	}
	if !bytes.Equal(body, v2) {
		t.Fatalf("GET %s after the crash returned %d bytes, the upstream holds %d", mutablePath, len(body), len(v2))
	}
	in.waitCached("/raw/" + mutablePath)

	// Leg 2: the window between the two renames, built on disk. The store now
	// holds v2; the upstream moves to v3 and the sidecar is rewritten to
	// describe v3 while the object still holds v2 — the state a kill between
	// §4.5 steps 2 and 3 leaves behind.
	in.stop()
	v3 := fillBytes('3', 640<<10)
	u.setMutable(v3)
	o := objectOf(t, in.data, mutablePath)
	before, _, ok := hashFile(t, o.path)
	if !ok {
		t.Fatalf("%s has no object to leave behind", mutablePath)
	}
	m := *o.meta
	m.Size = int64(len(v3))
	m.SHA256 = sha256Of(v3)
	m.FetchedAt = time.Now().UTC().Truncate(time.Second)
	sidecar, err := m.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(o.metaPath, sidecar, 0o600); err != nil {
		t.Fatal(err)
	}

	in.start()
	body, cache, status = in.get("/raw/" + mutablePath)
	if status != http.StatusOK {
		t.Fatalf("GET %s over a sidecar the object does not match: status %d", mutablePath, status)
	}
	if sha256Of(body) == before {
		t.Fatalf("GET %s served the OLD bytes under the NEW sidecar: the stamp check did not run "+
			"(the sidecar said %d bytes, the object held %d)", mutablePath, len(v3), len(v2))
	}
	if cache != "miss" {
		t.Errorf("GET %s answered %q: an object its sidecar does not describe is no copy at all, so it is refetched",
			mutablePath, cache)
	}
	if !bytes.Equal(body, v3) {
		t.Fatalf("GET %s returned %d bytes, the upstream holds %d", mutablePath, len(body), len(v3))
	}

	// And the refetch put a whole pair back: the repair is the ordinary miss
	// path, not something the operator has to run.
	in.waitCached("/raw/" + mutablePath)
	assertStoreIsWhole(t, in)
}

// assertStoreIsWhole checks every pair the store holds: the object is there and
// its sidecar describes it, in size and in hash. A sidecar without an object is
// legal (a kill between the two renames) and is only reported.
func assertStoreIsWhole(t *testing.T, in *instance) {
	t.Helper()
	for _, o := range walkStore(t, in.data) {
		sum, size, ok := hashFile(t, o.path)
		if !ok {
			t.Logf("%s: a sidecar without an object", o.meta.Key)
			continue
		}
		if size != o.meta.Size || sum != o.meta.SHA256 {
			t.Errorf("%s: the object is %d bytes hashing to %s, its sidecar says %d and %s",
				o.meta.Key, size, sum, o.meta.Size, o.meta.SHA256)
		}
	}
}

// objectOf is the pair of one key, read from the store's own files.
func objectOf(t *testing.T, data, key string) object {
	t.Helper()
	for _, o := range walkStore(t, data) {
		if o.meta.Key == key {
			return o
		}
	}
	t.Fatalf("the store holds no object for %q", key)
	return object{}
}

// fillBytes is a body of a known length whose bytes say which version it is,
// so that a failure message can name what was served.
func fillBytes(mark byte, n int) []byte {
	out := make([]byte, n)
	for i := range out {
		out[i] = mark ^ byte(i%251)
	}
	return out
}
```

Create `test/crash/figures_test.go`:

```go
//go:build crash

package crash

import (
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/index"
)

// TestFiguresAgree is the figures test of spec §13.1 and acceptance criterion
// §13.2 item 9: after a scripted run with known traffic, /_status, /_metrics
// and the stats table report the same hits, misses and bytes.
//
// The traffic is scripted rather than sampled: every file of the fixture's raw
// tree is fetched once (a miss each) and then warmRuns more times (a hit
// each), so the expected figures are arithmetic, not a measurement. Three
// places must agree with them:
//
//	/_metrics      the in-memory counters of §11.4, read while the instance runs
//	/_status       the same counters as the dashboard draws them (ruling 3)
//	the stats table the hourly rows the stats worker writes, read from the
//	                index after an orderly shutdown, which is when the last
//	                flush happens (§10)
//
// A disagreement between any two of them is the bug this test exists for: one
// set of counters feeds all three (§11.4), so a difference means something is
// counted twice or not at all.
func TestFiguresAgree(t *testing.T) {
	const warmRuns = 4
	u := startUpstream(t, 1<<20, 0)
	in := newInstance(t, u.url())
	in.start()

	paths := cachedPaths()
	// Every request the script makes is counted here, from the answer the
	// mirror gave it. The traffic is scripted — one cold pass and warmRuns warm
	// ones — but the classification is what came back rather than what was
	// expected: a fill commits just after its last byte reaches the client
	// (spec §4.5), so a second request can legitimately be one more miss, and
	// a test that assumed otherwise would be asserting a race instead of the
	// figures.
	var hits, misses, bytesFromCache, bytesFromUpstream int64
	ask := func(p string) string {
		body, cache, status := in.get("/raw/" + p)
		if status != http.StatusOK {
			t.Fatalf("GET %s: status %d", p, status)
		}
		switch cache {
		case "hit":
			hits++
			bytesFromCache += int64(len(body))
		case "miss":
			misses++
			bytesFromUpstream += int64(len(body))
		default:
			t.Fatalf("GET %s answered %q: this suite's traffic is only hits and misses", p, cache)
		}
		return cache
	}

	for _, p := range paths {
		if ask(p) != "miss" {
			t.Fatalf("the first GET of %s was not a miss: the store was not empty", p)
		}
		// Ask again until it is a hit, so that the warm pass below really is
		// one. Each of those requests is counted by ask.
		for deadline := time.Now().Add(10 * time.Second); ask(p) != "hit"; {
			if time.Now().After(deadline) {
				t.Fatalf("GET %s never became a hit", p)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	for range warmRuns {
		for _, p := range paths {
			if ask(p) != "hit" {
				t.Fatalf("a warm GET of %s was not a hit", p)
			}
		}
	}
	wantHits, wantMisses := hits, misses
	wantBytesCache, wantBytesUpstream := bytesFromCache, bytesFromUpstream
	if wantMisses != int64(len(paths)) {
		t.Logf("note: %d misses for %d files (a fill that committed after its reader left)", wantMisses, len(paths))
	}
	t.Logf("scripted traffic: %d misses, %d hits, %d bytes from the upstream, %d from the cache",
		wantMisses, wantHits, wantBytesUpstream, wantBytesCache)

	// 1. /_metrics.
	m := in.metrics()
	gotHits := metric(m, "kissmirror_client_requests_total", `repo="raw"`, `result="hit"`)
	gotMisses := metric(m, "kissmirror_client_requests_total", `repo="raw"`, `result="miss"`)
	gotCache := metric(m, "kissmirror_client_response_bytes_total", `repo="raw"`, `source="cache"`)
	gotUpstream := metric(m, "kissmirror_client_response_bytes_total", `repo="raw"`, `source="upstream"`)
	if int64(gotHits) != wantHits || int64(gotMisses) != wantMisses {
		t.Errorf("/_metrics: %.0f hits and %.0f misses, want %d and %d", gotHits, gotMisses, wantHits, wantMisses)
	}
	if int64(gotCache) != wantBytesCache || int64(gotUpstream) != wantBytesUpstream {
		t.Errorf("/_metrics: %.0f bytes from the cache and %.0f from the upstream, want %d and %d",
			gotCache, gotUpstream, wantBytesCache, wantBytesUpstream)
	}

	// 2. /_status — the same counters as the dashboard draws them. The document
	// adds the tallies this process has not flushed yet to the rows it has, so
	// it equals /_metrics at every instant; the only wait is for the first
	// aggregates pass to put the repo in the document at all (status_test.go).
	r := waitStatusFigures(t, in, "raw", wantHits+wantMisses)
	if r.Total.Hits != wantHits || r.Total.Misses != wantMisses {
		t.Errorf("/_status: %d hits and %d misses, want %d and %d (and /_metrics says %.0f and %.0f)",
			r.Total.Hits, r.Total.Misses, wantHits, wantMisses, gotHits, gotMisses)
	}
	if got := r.Total.bytes(); got != wantBytesCache+wantBytesUpstream {
		t.Errorf("/_status: %d bytes served, want %d", got, wantBytesCache+wantBytesUpstream)
	}
	if r.Total.BytesFromCache != wantBytesCache || r.Total.BytesFromUpstream != wantBytesUpstream {
		t.Errorf("/_status: %d bytes from the cache and %d from the upstream, want %d and %d",
			r.Total.BytesFromCache, r.Total.BytesFromUpstream, wantBytesCache, wantBytesUpstream)
	}
	// The 24-hour window holds this run too: it just happened.
	if r.Day.Hits != wantHits || r.Day.Misses != wantMisses {
		t.Errorf("/_status: the day window says %d hits and %d misses, want %d and %d",
			r.Day.Hits, r.Day.Misses, wantHits, wantMisses)
	}

	// And it agrees with /_metrics read a second time, after the document: the
	// two are the same counters, so a difference here is one of them drifting
	// (this suite makes no traffic of its own between the two reads besides
	// the /_status and /_metrics requests, which are not repo requests).
	again := in.metrics()
	if h := metric(again, "kissmirror_client_requests_total", `repo="raw"`, `result="hit"`); int64(h) != r.Total.Hits {
		t.Errorf("/_metrics says %.0f hits and /_status %d for the same instant", h, r.Total.Hits)
	}

	// 3. The stats table. The stats worker flushes every 60 s and at shutdown
	// (§10), so the orderly stop below is what puts the run in the table; then
	// the index is read from outside the process, the way an operator would.
	in.stop()
	ix, err := index.Open(filepath.Join(in.data, index.FileName))
	if err != nil {
		t.Fatalf("opening the index after the shutdown: %v", err)
	}
	defer ix.Close()
	totals, err := ix.Totals("raw")
	if err != nil {
		t.Fatal(err)
	}
	if totals == (index.Counters{}) {
		// The stats worker flushes every 60 s and at shutdown (§10). An empty
		// table after an orderly stop means that last flush did not happen,
		// which is the traffic of a whole minute lost on every restart.
		t.Fatalf("the stats table is empty after an orderly shutdown: the run made %d requests, "+
			"and the stats worker's flush at shutdown is what puts them there", wantHits+wantMisses)
	}
	if totals.Hits != wantHits || totals.Misses != wantMisses {
		t.Errorf("the stats table: %d hits and %d misses, want %d and %d", totals.Hits, totals.Misses, wantHits, wantMisses)
	}
	if totals.BytesFromCache != wantBytesCache || totals.BytesFromUpstream != wantBytesUpstream {
		t.Errorf("the stats table: %d bytes from the cache and %d from the upstream, want %d and %d",
			totals.BytesFromCache, totals.BytesFromUpstream, wantBytesCache, wantBytesUpstream)
	}
	if totals.ClientRequests != wantHits+wantMisses {
		t.Errorf("the stats table: %d client requests, want %d", totals.ClientRequests, wantHits+wantMisses)
	}
}
```

Create `test/live/live_test.go`:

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
// the listener is the default `:8080` of internal/config/defaults.yaml. A
// machine where that port is taken is a machine this suite skips — inventing a
// port would need a configuration file and would test something else.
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

// start runs the real binary with no configuration file, on the default
// listener, and waits for /_health.
func start(t *testing.T) *instance {
	t.Helper()
	bin := binary(t)
	// Both default listeners must be free: with no configuration file neither
	// can be moved, and the binary refuses to start when one is taken.
	for _, addr := range []string{defaultListen, defaultAdminListen} {
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			skipOrFail(t, fmt.Sprintf("%s is taken (%v), and the suite runs the binary with no "+
				"configuration file, so it cannot move", addr, err))
			return nil
		}
		ln.Close()
	}

	data := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, bin, "serve", "--data", data, "--allow-case-insensitive-fs")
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
	t.Logf("kissmirror on %s with no configuration file; containers reach it at %s", in.addr, in.host)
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
# Port 0, like the public listener: the default 8081 would collide with
# whatever is already running on the machine, and with a second suite.
admin_listen: "127.0.0.1:0"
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

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 -tags crash,live -run '^$' ./test/crash/ ./test/live/`
Expected: Not applicable: the packages do not exist yet (`go test` reports no Go files under `test/crash` and `test/live`).

- [ ] **Step 3: Write the implementation**

- [ ] **Step 4: Run the tests**

Run: `gofmt -l . ; go vet ./... && go vet -tags crash,live ./test/... && make build && go test -tags crash -count=1 -timeout 15m ./test/crash/ && go test -tags live -count=1 -run '^$' ./test/live/`
Expected: `gofmt` prints nothing, `vet` is silent, PASS. The crash suite takes about a second per test now that the figures agree at once; the live suite only compiles here (it needs :8080 free, Docker and the network).

- [ ] **Step 5: Commit**

```bash
git add test/crash test/e2e/instance_test.go test/live
git commit -m "test(crash,live): kill -9 during fills and replaces, the index deleted, the figures test, the live suite"
```

---

### Task 11: The Scaleway benchmark and the Makefile

`bench/scaleway`: Terraform for two `POP2-HC-48C-96G` instances in `fr-par-1` (48 vCPU, 96 GiB, 9.6 Gbit/s — 96 % of the 10 GbE reference; about EUR 2.60 per hour for both, EUR 1–1.50 per default run), a block volume for the store, two security groups (SSH from your public IP; 8080 and 8443 from the allow-list and the client; the seed port from the server only), cloud-init that writes the unit and the mount point; `run.sh` with `build` (cross-compile the binary and the load generator), `up` (apply; `YES=1` skips the prompt), `provision` (mount by label, push the binary and two configurations, a self-signed certificate, enable the service, wait for `/_health`), `seed`, `bench` (HTTP, then HTTPS after a restart with the second configuration; `HTTPS=0` skips it; `sar` and `iostat` and `/_metrics` captured around each leg), `report` (`out/run-<ts>/results.md`; `RECORD=1` copies it to `bench/results/<version>-<date>.md` — the per-release record of §13.1), `all`, `down` (destroy; `YES=1`). To keep the machines for manual tests, run `all` and not `down`; `ssh root@$(terraform -chdir=bench/scaleway output -raw server_ip)`. Credentials come only from the repository's `.env` (`SCW_*` lines). The `Makefile` gains `bench`, `loadgen`, `bench-cloud` (`all` then `down`), `bench-cloud-up`, `bench-cloud-down`, `crash`, `e2e-live`, and `vet` over every test tag.

**Files:**
- Create: `bench/scaleway/versions.tf`
- Create: `bench/scaleway/variables.tf`
- Create: `bench/scaleway/main.tf`
- Create: `bench/scaleway/outputs.tf`
- Create: `bench/scaleway/cloud-init/server.yaml.tftpl`
- Create: `bench/scaleway/cloud-init/client.yaml.tftpl`
- Create: `bench/scaleway/run.sh`
- Create: `bench/scaleway/report.py`
- Create: `bench/scaleway/README.md`
- Create: `bench/scaleway/.terraform.lock.hcl`
- Create: `bench/results/README.md`
- Replace: `Makefile`
- Replace: `.gitignore`


**Interfaces:**
- Consumes: Tasks 8–10; KISS3's `bench/scaleway` conventions.
- Produces: `bench/scaleway/{versions,variables,main,outputs}.tf`, `cloud-init/{server,client}.yaml.tftpl`, `run.sh`, `report.py`, `README.md`, the provider lock file; `bench/results/README.md`; the `Makefile` targets; `.gitignore` entries for the state, plugins and `out/`.

- [ ] **Step 1: Write the failing tests**

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./test/bench/loadgen/`
Expected: Not applicable: no test; `make bench-cloud` and the `bench/scaleway` directory do not exist yet.

- [ ] **Step 3: Write the implementation**

Create `bench/scaleway/versions.tf`:

```hcl
terraform {
  required_version = ">= 1.5"
  required_providers {
    scaleway = {
      source  = "scaleway/scaleway"
      version = "~> 2.40"
    }
    http = {
      source  = "hashicorp/http"
      version = "~> 3.4"
    }
  }
}

# Credentials come from the environment: SCW_ACCESS_KEY, SCW_SECRET_KEY,
# SCW_DEFAULT_PROJECT_ID (run.sh exports them from the repository's .env, and
# only the SCW_ lines of it). They are never written to a .tf file, a variable
# or the report.
provider "scaleway" {
  zone   = var.zone
  region = var.region
}
```

Create `bench/scaleway/variables.tf`:

```hcl
variable "zone" {
  description = "Scaleway availability zone for both instances and the data volume."
  type        = string
  default     = "fr-par-1"
}

variable "region" {
  description = "Scaleway region (must contain var.zone)."
  type        = string
  default     = "fr-par"
}

variable "name_prefix" {
  description = "Prefix for every resource name, so that several benches can coexist in one project."
  type        = string
  default     = "kissmirror-bench"
}

# Why these types. The acceptance criterion (spec §13.2 item 10, HA design §8)
# is a reference node of 16 cores, 64 GiB and a 10 GbE link, saturated by cache
# hits from at least 200 concurrent clients. Scaleway sells network bandwidth
# with vCPUs, and no 16-core type comes close to 10 Gbit/s: the best are
# POP2-16C-64G at 3.2 Gbit/s and STANDARD3-X16C-64G at 4.0 Gbit/s. What is
# available, from the Instance API's network.sum_internal_bandwidth per type in
# fr-par-1 (read on 2026-09-23, hourly prices excluding VAT):
#
#   POP2-HC-48C-96G    48 vCPU   96 GiB   9.6 Gbit/s   EUR 1.2700/h   (default)
#   COMPUTE3-X48C-96G  48 vCPU   96 GiB  16.0 Gbit/s   EUR 1.3970/h
#   POP2-HN-10          4 vCPU    8 GiB  10.0 Gbit/s   EUR 0.7264/h
#   GP1-XL             48 vCPU  256 GiB  10.0 Gbit/s   EUR 1.6738/h
#   COMPUTE3-X32C-64G  32 vCPU   64 GiB   8.0 Gbit/s   EUR 0.9363/h
#   POP2-16C-64G       16 vCPU   64 GiB   3.2 Gbit/s   EUR 0.5900/h
#
# The default is POP2-HC-48C-96G: 9.6 Gbit/s is 96 % of the reference link —
# the closest to 10 GbE at a sane price — and its block-storage bandwidth
# (5.9 GB/s) is far above the NIC, so a large object read from the volume
# instead of the page cache never becomes the limit. Its 48 cores are three
# times the reference's 16, which matters only for the HTTPS leg, where Go
# encrypts every byte in user space: read that figure as an upper bound for the
# reference node and record the core count with it (report.py does).
# COMPUTE3-X48C-96G is the type to pass when the question is "how far past
# 10 GbE does it go"; POP2-HN-10 is the cheapest exact 10.0 Gbit/s link, and
# fine for the plain-HTTP leg where sendfile does the work, but its 4 cores
# cannot carry the HTTPS one.
variable "server_type" {
  description = "Instance type of the KissMirror server. Default POP2-HC-48C-96G: 48 vCPU, 96 GiB, 9.6 Gbit/s (96 % of the 10 GbE reference of HA design §8), EUR 1.27/hour."
  type        = string
  default     = "POP2-HC-48C-96G"
}

variable "client_type" {
  description = "Instance type of the load-generating client. The same type as the server on purpose: a client with a narrower link caps the whole run and the figure would be the client's, not the mirror's."
  type        = string
  default     = "POP2-HC-48C-96G"
}

variable "image" {
  description = "Marketplace image label for both instances."
  type        = string
  default     = "ubuntu_noble"
}

variable "data_volume_gb" {
  description = "Size of the block volume mounted at /var/lib/kissmirror (the store). The default tree is about 4 GiB; the rest is room to raise LARGE."
  type        = number
  default     = 100
}

variable "volume_iops" {
  description = "Block volume IOPS class: 5000 (sbs_5k) or 15000 (sbs_15k). The default is sbs_15k, so that a cold read of a large object is never the bottleneck."
  type        = number
  default     = 15000
}

variable "server_root_volume_gb" {
  description = "Root volume of the server. The store is on the block volume; this holds the system and the binary."
  type        = number
  default     = 20
}

variable "client_root_volume_gb" {
  description = "Root volume of the client. It holds the generated tree (about 4 GiB by default), so it has room for a larger LARGE."
  type        = number
  default     = 60
}

variable "seed_port" {
  description = "Port the load generator serves the seed tree on, which the server's bench repo fetches from. The client's security group opens it to the server only."
  type        = number
  default     = 9080
}

variable "http_port" {
  description = "Plain-HTTP port of the mirror (the first bench leg)."
  type        = number
  default     = 8080
}

variable "https_port" {
  description = "HTTPS port of the mirror (the second leg, a self-signed certificate written by run.sh provision)."
  type        = number
  default     = 8443
}

variable "ssh_public_key_path" {
  description = "Public key injected through cloud-init for the root user on both instances."
  type        = string
  default     = "~/.ssh/id_ed25519.pub"
}

variable "allowed_cidrs" {
  description = "CIDRs allowed to reach SSH on both instances and the mirror's ports on the server. Empty: the public IP of the machine running terraform, as a /32."
  type        = list(string)
  default     = []
}
```

Create `bench/scaleway/main.tf`:

```hcl
# One KissMirror server with a block volume for its store, and one
# load-generating client, reachable only from the allow-list (the public IP of
# the machine running terraform by default) and from each other on exactly the
# two ports the bench needs.

data "http" "my_ip" {
  url = "https://api.ipify.org?format=text"
}

locals {
  allowed_cidrs  = length(var.allowed_cidrs) > 0 ? var.allowed_cidrs : ["${chomp(data.http.my_ip.response_body)}/32"]
  ssh_public_key = chomp(file(pathexpand(var.ssh_public_key_path)))
  common_tags    = ["kissmirror", "bench"]
}

# The addresses are reserved first, so that each security group can name the
# other machine's address without a cycle through the instances.
resource "scaleway_instance_ip" "server" {
  tags = local.common_tags
}

resource "scaleway_instance_ip" "client" {
  tags = local.common_tags
}

resource "scaleway_instance_security_group" "server" {
  name                    = "${var.name_prefix}-server"
  description             = "KissMirror bench server: SSH from the allow-list, the mirror's HTTP and HTTPS ports from the allow-list and the client"
  inbound_default_policy  = "drop"
  outbound_default_policy = "accept"
  stateful                = true
  tags                    = local.common_tags

  dynamic "inbound_rule" {
    for_each = local.allowed_cidrs
    content {
      action   = "accept"
      protocol = "TCP"
      port     = 22
      ip_range = inbound_rule.value
    }
  }

  # The mirror's two ports, from the allow-list (so that a human can open the
  # dashboard during a run) and from the client (which is what measures).
  dynamic "inbound_rule" {
    for_each = { for pair in setproduct(local.allowed_cidrs, [var.http_port, var.https_port]) : "${pair[0]}-${pair[1]}" => pair }
    content {
      action   = "accept"
      protocol = "TCP"
      port     = inbound_rule.value[1]
      ip_range = inbound_rule.value[0]
    }
  }

  dynamic "inbound_rule" {
    for_each = [var.http_port, var.https_port]
    content {
      action   = "accept"
      protocol = "TCP"
      port     = inbound_rule.value
      ip_range = "${scaleway_instance_ip.client.address}/32"
    }
  }

  # The admin listener (spec §11.1) stays on loopback and is reached over SSH,
  # so it is not opened here.
}

resource "scaleway_instance_security_group" "client" {
  name                    = "${var.name_prefix}-client"
  description             = "KissMirror bench client: SSH from the allow-list, the seed tree from the server only"
  inbound_default_policy  = "drop"
  outbound_default_policy = "accept"
  stateful                = true
  tags                    = local.common_tags

  dynamic "inbound_rule" {
    for_each = local.allowed_cidrs
    content {
      action   = "accept"
      protocol = "TCP"
      port     = 22
      ip_range = inbound_rule.value
    }
  }

  # The load generator serves the seed tree here, and the mirror's `bench` repo
  # fetches from it during the seed phase. Only the server may reach it: the
  # tree is the upstream, and nothing else has any business reading it.
  inbound_rule {
    action   = "accept"
    protocol = "TCP"
    port     = var.seed_port
    ip_range = "${scaleway_instance_ip.server.address}/32"
  }
}

# The store lives on its own volume: an NVMe-class block volume, mounted at
# /var/lib/kissmirror by run.sh's provision phase (by label, so that an
# instance replacement finds it again).
resource "scaleway_block_volume" "data" {
  name       = "${var.name_prefix}-data"
  iops       = var.volume_iops
  size_in_gb = var.data_volume_gb
  tags       = local.common_tags
}

resource "scaleway_instance_server" "server" {
  name              = "${var.name_prefix}-server"
  type              = var.server_type
  image             = var.image
  ip_id             = scaleway_instance_ip.server.id
  security_group_id = scaleway_instance_security_group.server.id
  tags              = concat(local.common_tags, ["server"])

  root_volume {
    volume_type = "sbs_volume"
    size_in_gb  = var.server_root_volume_gb
  }

  additional_volume_ids = [scaleway_block_volume.data.id]

  user_data = {
    cloud-init = templatefile("${path.module}/cloud-init/server.yaml.tftpl", {
      ssh_public_key = local.ssh_public_key
    })
  }
}

resource "scaleway_instance_server" "client" {
  name              = "${var.name_prefix}-client"
  type              = var.client_type
  image             = var.image
  ip_id             = scaleway_instance_ip.client.id
  security_group_id = scaleway_instance_security_group.client.id
  tags              = concat(local.common_tags, ["client"])

  root_volume {
    volume_type = "sbs_volume"
    size_in_gb  = var.client_root_volume_gb
  }

  user_data = {
    cloud-init = templatefile("${path.module}/cloud-init/client.yaml.tftpl", {
      ssh_public_key = local.ssh_public_key
    })
  }
}
```

Create `bench/scaleway/outputs.tf`:

```hcl
output "server_ip" {
  description = "Public IPv4 of the KissMirror server (SSH as root; the dashboard on the HTTP port)."
  value       = scaleway_instance_ip.server.address
}

output "client_ip" {
  description = "Public IPv4 of the load-generating client (SSH as root)."
  value       = scaleway_instance_ip.client.address
}

output "mirror_url" {
  description = "The mirror as the client and the allow-list reach it over plain HTTP; the bench repo is at mirror_url/bench/."
  value       = "http://${scaleway_instance_ip.server.address}:${var.http_port}"
}

output "mirror_https_url" {
  description = "The mirror over TLS, with the self-signed certificate run.sh's provision phase writes (the second bench leg; HTTPS=0 skips it)."
  value       = "https://${scaleway_instance_ip.server.address}:${var.https_port}"
}

output "seed_url" {
  description = "The load generator's seed tree on the client, which the server's bench repo fetches from."
  value       = "http://${scaleway_instance_ip.client.address}:${var.seed_port}/"
}

output "allowed_cidrs" {
  description = "The allow-list applied to both security groups."
  value       = local.allowed_cidrs
}

output "instance_types" {
  description = "The instance types the run used, recorded in the report next to the figure."
  value       = { server = var.server_type, client = var.client_type }
}
```

Create `bench/scaleway/cloud-init/server.yaml.tftpl`:

```
#cloud-config
# KissMirror benchmark server. cloud-init only prepares the box: the user, the
# service unit, the mount point and the kernel settings a 10 GbE run needs. The
# binary, the configuration and the certificate are pushed by run.sh's
# provision phase, and the block volume is mounted there too (by label, so that
# an instance replacement finds its store again).
ssh_authorized_keys:
  - ${ssh_public_key}
package_update: true
packages:
  - curl
  - jq
  - sysstat
  - glances
  - openssl
  - ca-certificates
users:
  - default
  # The service runs as an unprivileged user, as contrib/systemd's unit does
  # (spec §11.6): the bench must not be the one configuration nobody runs.
  - name: kissmirror
    system: true
    shell: /usr/sbin/nologin
    homedir: /var/lib/kissmirror
    create_home: false
write_files:
  - path: /etc/systemd/system/kissmirror.service
    permissions: "0644"
    content: |
      [Unit]
      Description=KissMirror package proxy cache (benchmark server)
      Documentation=https://github.com/jonhicks/kissmirror
      After=network-online.target
      Wants=network-online.target

      [Service]
      User=kissmirror
      Group=kissmirror
      ExecStart=/usr/local/bin/kissmirror serve --config /etc/kissmirror/kissmirror.yaml
      Restart=on-failure
      RestartSec=2
      # 65536 descriptors: 200 client connections is nothing, but a run with
      # thousands of them must not end in "too many open files" and be read as
      # a throughput result.
      LimitNOFILE=65536
      KillSignal=SIGTERM
      # shutdown_drain (10 s by default) plus the 30 s grace of §11.1 plus 10 s.
      TimeoutStopSec=60

      [Install]
      WantedBy=multi-user.target
  - path: /etc/sysctl.d/99-kissmirror-bench.conf
    permissions: "0644"
    content: |
      # Many connections and a 10 GbE link. Nothing here is a recommendation
      # for a production mirror: these are the settings that keep the machine,
      # rather than KissMirror, out of the measurement.
      net.core.somaxconn = 65535
      net.ipv4.tcp_max_syn_backlog = 65535
      net.core.netdev_max_backlog = 250000
      net.core.rmem_max = 16777216
      net.core.wmem_max = 16777216
      net.ipv4.tcp_rmem = 4096 87380 16777216
      net.ipv4.tcp_wmem = 4096 65536 16777216
      net.ipv4.tcp_fin_timeout = 15
      fs.file-max = 1000000
runcmd:
  - mkdir -p /etc/kissmirror /var/lib/kissmirror
  - chown kissmirror:kissmirror /var/lib/kissmirror
  - sysctl --system
  - systemctl daemon-reload
```

Create `bench/scaleway/cloud-init/client.yaml.tftpl`:

```
#cloud-config
# KissMirror benchmark client: the machine the load generator runs on. It
# generates the seed tree, serves it as the mirror's raw upstream during the
# seed phase, and then drives the measurement. cloud-init prepares the
# directory and the kernel settings; run.sh pushes bin/loadgen.
ssh_authorized_keys:
  - ${ssh_public_key}
package_update: true
packages:
  - curl
  - jq
  - sysstat
  - glances
  - ca-certificates
write_files:
  - path: /etc/sysctl.d/99-kissmirror-bench.conf
    permissions: "0644"
    content: |
      # The client opens one connection per simulated client and closes none
      # until the run ends; what it needs is ports and sockets.
      net.core.somaxconn = 65535
      net.ipv4.ip_local_port_range = 10240 65535
      net.ipv4.tcp_tw_reuse = 1
      net.core.rmem_max = 16777216
      net.core.wmem_max = 16777216
      net.ipv4.tcp_rmem = 4096 87380 16777216
      net.ipv4.tcp_wmem = 4096 65536 16777216
      fs.file-max = 1000000
  - path: /etc/security/limits.d/99-kissmirror-bench.conf
    permissions: "0644"
    content: |
      # The load generator runs as root over ssh; its descriptor limit is what
      # bounds the number of clients a run can ask for.
      root soft nofile 262144
      root hard nofile 262144
runcmd:
  - mkdir -p /root/bench
  - sysctl --system
```

Create `bench/scaleway/run.sh`:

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
# revalidation in the middle of a run would measure the upstream. builtin_repos
# stays on, so the default pypi repo is configured too — the bench instance is
# the instance users would run, not a stripped one.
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

Create `bench/scaleway/report.py`:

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


def main():
    run = sys.argv[1]
    env = load_env(run)
    seed = load_json(run, 'seed.json')
    all_legs = legs(run)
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

Create `bench/scaleway/README.md`:

```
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
`/root/bench/tree`; another measurement is one `run.sh bench` away, and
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

`RECORD=1` copies `results.md` to `bench/results/<version>-<date>.md`, which is
the per-release record of spec §13.1. The version and the date are the run's
own, read from its `run.env`, so an old run re-rendered later is filed under
the release it was measured on; an existing file is never overwritten — the
second record of the same release on the same day is `-2`, the third `-3` —
and the name is printed. `out/`, the Terraform state and any `*.tfvars` are
git-ignored.
```

Create `bench/scaleway/.terraform.lock.hcl`:

```
# This file is maintained automatically by "terraform init".
# Manual edits may be lost in future updates.

provider "registry.terraform.io/hashicorp/http" {
  version     = "3.6.2"
  constraints = "~> 3.4"
  hashes = [
    "h1:Nszr/m6TvK0WN0u2GPrPOAIcr4/KwKh/Y2YwvZMyWbA=",
    "zh:1de57c0f889a6a35e018e8f83b1a1fcaafccda31b1c300fbbb29d29c3a1ce038",
    "zh:502925fe2ebd90715922db22588727c4c688e56939a3e87568ad1ae32ace0da3",
    "zh:5dc16040d1f59e1fadef2247ab4026b661f0e6e06fee8f44fad6bcbce7c1cb73",
    "zh:699d2f4834b3a8b35ab3bfff07e3cf9e0b829b4a7afc0cc5441ee693f7be2495",
    "zh:7898ac80ea83cf234500bf9ec06eca339261381964889cc4a0c79ef7f75fe5d3",
    "zh:78d5eefdd9e494defcb3c68d282b8f96630502cac21d1ea161f53cfe9bb483b3",
    "zh:a305c06a862e6313ffee934ed77a530c4a85d165841f08b625ec272d59ad422c",
    "zh:a843dc181dec46190db292547405c74a989349999219211a1fe8381daa158e8f",
    "zh:cd8b6ff9622f3e200584da91ba28f6636318c526fb0110fec91a460c1fb81a9d",
    "zh:d1443f92590cf368f6b125c667be8f1d65e18f844b365d4226ec5765b92daac5",
    "zh:e9a70abe3333e9d038d99857a3275c8d448611b5fd351c15400d221ae4beaf1b",
    "zh:ea7fd748143074a7ab6a21c3e37f9e4823f352a7f9f4172803820b92ec989d7b",
    "zh:ef91118b14dc6acdd7f9693b2cb83c5a6e74623fb91b6f6b63c441b90d7734ee",
  ]
}

provider "registry.terraform.io/scaleway/scaleway" {
  version     = "2.83.1"
  constraints = "~> 2.40"
  hashes = [
    "h1:YMtbJoEO6N5QoR2igt0prMdBu5nunSM6BKMwRlDrntc=",
    "zh:040ee32aa0ff3b52e719324eda35c2a5526aac380a0e7d180703dc4fb2832351",
    "zh:1580d86108bfcdd6b9da656ca3dbd1d9092ec591bf8a401777bb167dadffefaa",
    "zh:18996cdab0da5a34449772fb63ea5c7a0ffc06a33b320d3f5c84f8f7d71f21f3",
    "zh:27beb66fed5fb0ada94c4825e11d2592d32d60f3f6da3db88720ff3ba386c593",
    "zh:2fe8498cfdfba3ef25046d2d01bf90aa01f1f67ea82e1e88d41185996c8ca8ad",
    "zh:40577b5867ee24446a3cf6dbd7c33d48f677e2c18c040c72d5a325833db07c20",
    "zh:64e8eeedd175242538327aa7c1349772ec991a389495332d97ab4d08e72e03ea",
    "zh:8e0ba12582488e2b7ef40659147b6e93ee4e16364f361a2e26928eacc1b8d7d9",
    "zh:a1674b7c7e4f622d9bad82741894219e6cd0b5f65b391014b356d992c8c4f2a3",
    "zh:b183fbfd27a19a11fdbdea31769e4ef1b0b855a299e73d9267f51a5868b87535",
    "zh:cceae591ffdaeb67d75654288849921028a89ecf6057cc5b9e19c0df07d2c0f6",
    "zh:eda47147a7530b1ed247481e506625a9af70df44189b656a96b81e3a913f3746",
    "zh:f069c6a7da675e3cc9d13f52ad9ac60bffac838af2e20a522113c24ca228c21e",
  ]
}
```

Create `bench/results/README.md`:

```
# Recorded benchmark figures

One file per measured release: `<version>-<date>.md`, for example
`v0.2.0-2026-10-14.md`. Spec §13.1: *"throughput is recorded per release, so
that a regression is noticed."* This directory is the record; a regression is
read by comparing two files of it.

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

Replace `Makefile`:

```makefile
GO ?= go
export CGO_ENABLED = 0
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS = -X github.com/jonhicks/kissmirror/internal/buildinfo.Version=$(VERSION)

.PHONY: build test vet fuzz tidy e2e e2e-quick e2e-live crash bench loadgen \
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
LIVE_TIMEOUT ?= 90m
CRASH_TIMEOUT ?= 15m

e2e: build
	$(GO) test -tags e2e -count=1 -v ./test/e2e/ -timeout $(E2E_TIMEOUT)

e2e-quick: build
	KISSMIRROR_E2E_TIER=quick $(GO) test -tags e2e -count=1 -v ./test/e2e/ -timeout $(E2E_QUICK_TIMEOUT)

# The live suite (spec §13.1, acceptance §13.2 item 1): the real binary with no
# configuration file against pypi.org, with pip, uv and poetry in the matrix's
# own images. Nightly in CI, never blocking; skipped without the network or
# docker unless KISSMIRROR_E2E_REQUIRE=1. It listens on the default :8080,
# because "no configuration file" is the thing being tested.
e2e-live: build
	$(GO) test -tags live -count=1 -v ./test/live/ -timeout $(LIVE_TIMEOUT)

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

Replace `.gitignore`:

```
# Go
/bin/
/dist/
*.test
*.out
coverage.*
# Local runtime data
/data/
/tmp/
*.sqlite
*.sqlite-wal
*.sqlite-shm
# Benchmark: Terraform state and provider plugins stay local, and a run's
# captures (binaries, /_metrics snapshots, sar and iostat logs) are not source.
# bench/scaleway/.terraform.lock.hcl is NOT ignored — it pins the provider
# versions, so two people benchmarking get the same ones — and neither is
# bench/results/, which is the recorded figure per release (§13.1).
bench/scaleway/.terraform/
bench/scaleway/.terraform.tfstate*
bench/scaleway/out/
bench/scaleway/__pycache__/
*.tfstate
*.tfstate.*
*.tfplan
# terraform.tfvars is the natural place for an allowed_cidrs override (the
# README suggests one) and is nobody else's business.
*.tfvars
# Editors / OS
.DS_Store
.idea/
.vscode/
# SDD scratch
/.superpowers/
.env
```

- [ ] **Step 4: Run the tests**

Run: `gofmt -l . ; go vet ./... && (cd bench/scaleway && terraform init -backend=false >/dev/null && terraform validate && terraform fmt -check) && make build && make bench`
Expected: `gofmt` prints nothing, `vet` is silent, PASS. `terraform validate` downloads the provider once; `make bench` prints the loopback table after about 40 s. The cloud benchmark is NOT applied by this task (the controller runs the first `run.sh all` with the user's go-ahead).

- [ ] **Step 5: Commit**

```bash
git add .gitignore Makefile bench/results bench/scaleway bench/scaleway/cloud-init
git commit -m "feat(bench): the Scaleway two-VM benchmark; make bench, bench-cloud, crash, e2e-live"
```

---

## Done criteria for Plan D

- `make vet`, `make test`, `make fuzz`, `make build`, `make e2e-quick`, `make crash` pass on macOS and Linux; `make e2e` and `make e2e-live` pass on a machine with Docker and network; `make bench` prints a table against a loopback instance.
- Spec §13.2 items 6–9 hold on the offline suites: after `kill -9` during downloads no partial object is served; after deleting `index.sqlite` the service is unaffected and the index comes back; the store stays under `max_size` and a nearly full disk degrades to pass-through; the dashboard, `/_status` and Prometheus agree on hits, misses and bytes after the scripted run.
- `bench/scaleway/run.sh all` deploys, seeds, measures HTTP and HTTPS and writes a report; the first figure is recorded in `bench/results/` (item 10: the HTTPS figure "measured and published").
- `contrib/systemd/kissmirror.service` runs the binary as its own user; `contrib/docker/Dockerfile` builds a scratch image whose `/data` volume is writable; `contrib/grafana/kissmirror.json` imports.

## What comes after

Step 1 is complete with this plan. The later steps of spec §14 (HA proxy, Docker/OCI, npm, apt, RPM, apk, Maven, reader authentication, the S3 tier, PostgreSQL and hosted repositories) each get their own spec, plan and execution. Items recorded for them: a `Store.Notices` call so that reconcile can report sidecars from a later version; a byte budget for the rendered-page LRU (256 entries and 256 MiB); the non-route 404 result question (§6.8); HTTP/2 over TLS; `Content-Encoding` in the sidecar; a parsed-page cache in the PyPI format.

## What later plans build on

| Plan | Uses from Plan D |
|---|---|
| E and after (HA proxy, more formats) | `workers.Deps`/`Start`/`Close` and the pass functions (a new format registers nothing: cleanup, reconcile and the figures are per repo through the index); `workers.Snapshotter` and `Snapshot.Flushed` (the only way to read figures that agree with `/_metrics`); `admin.Deps`/`Handler`/`Client` (an HA node's admin API is the same handler on its own loopback); `dashboard.StatusDoc` `v: 1` (add fields, never rename; bump `v` on a breaking change); `server.Options.{Dashboard,Status,Admin,AdminListen}` and the second listener; `server.ClientAddr`/`RequestLog` with `config.TrustsProxy`; `store.ErrNotDescribed`/`Notices`, `index.Page`/`Late.Fill(ctx) bool`, `cache.Engine.DeleteRowIfGone`; `test/crash`'s `instance` harness for any suite that must kill the process; `test/bench/loadgen` and `bench/scaleway/run.sh` (`RECORD=1`) for the per-release figure in `bench/results/`. |
| Amendments after the reviews (already in the code above) | The plan was executed task by task with a review after each, a whole-branch review at the end and one fix wave; the code blocks above are the repository after every fix. What the reviews changed: the admin API refuses a cross-site `Origin`/`Sec-Fetch-Site` on EVERY request, not only POSTs, and refuses any `Host` that is not loopback, `localhost` or the configured `admin_listen` (a DNS-rebinding page is same-origin to the browser and passed every guard; the final review's probe showed `GET /objects?walk=1` and `POST /invalidate` answering 200 with `Host: evil.example`); `/search?walk=1` filters inside the walk and stops at `limit` (it walked the whole store and filtered afterwards); a purge that fails part-way returns what it deleted and stops when the request's context is cancelled (the admin socket closes first at SIGTERM); the admin listener runs behind the recoverer and logs one line per request; `ClientAddr` reads `X-Forwarded-For` rightmost-untrusted and requires an IP (it took the leftmost element once the peer was trusted, so a client's own header still named the client); the not-loopback warning and its event are one exported sentence; `Stamps.Record`/`Restore` share one `merge`; cleanup rule 3 has an inode target (an inode-starved filesystem latched into pass-through with a cleanup every minute that freed nothing), warns once per pass per undeletable object and does not let a failed row re-enter the round; a transient `Aggregates()` error keeps the last snapshot; a failed reconcile does not mark the week done; an admin-triggered reconcile persists `ReconciledAt` (returned in UTC); `topAt` advances only on success; one "orphan repo" event the first time the aggregates pass sees an unconfigured repo (§11.3); a dirty late fill clears `objects_complete` before the walk so a rebuild interrupted by a stop is retried at the next start; `figuresOf` lives once, in `workers`; "stopped" is logged after the workers' close error, which is a warning naming what was lost; `admin ls` defaults to 1000 rows; the CSP carries `frame-ancestors 'none'`; dead fields (`pageData.Host`, `storeLine.DiskUsed`, unused `pageGuide` fields) removed; the Grafana dashboard covers `kissmirror_upstream_request_duration_seconds` and its coverage test derives the family list from the registry; `loadgen`'s probe refuses a manifest with no usable file; the crash suite's pre-kill `tmp/` check polls, its dead helpers are gone and `kill()` cancels its context; `run.sh` says the machines may still be running on any failure after `up`, never overwrites a `bench/results` record, names a re-rendered record after the run's own version and date, captures `status-after.json` before the last restart, runs `tf init` before `destroy`; `*.tfvars` is ignored; the ports are constants shared by the script and `variables.tf`. Two widenings the wave brought, both deliberate: a late-open rebuild now marks the index NOT ready for its duration (`admin ls` and cleanup answer 503 in a window where they previously trusted an index that wrongly called itself complete), and "stopped" is logged on any `serve` return after the workers started, a failed `Listen` included. Operational note from the `Host` guard: `admin_listen` must name the address callers use — with a wildcard bind (`0.0.0.0:8081`, warned about) a remote caller's `Host` is the interface address and is refused; the local CLI is unaffected (`URLFor` rewrites a wildcard to `127.0.0.1`). |
| Deferred minors (the reviews' polish list, none blocking) | `ErrNotDescribed` also covers a size mismatch (`index verify` reports it; only a fresh download repairs it); `RemoveOrphan`'s mtime guard is best-effort; `Late.Close` does not wait for a worker's `Fill` (the close order guarantees it); `Start` panics on a second registration; `ReconcileReport.Scanned` counts both scans; the reconcile upsert runs outside the key lock (a ghost row lives one pass); `Workers.Close` does not fence a caller-driven pass (the admin socket closes first); the recoverer's panic line uses `ClientAddr` on the admin socket too (the request line there uses `RemoteAddr`); `writeJSON` sets no `X-Content-Type-Options: nosniff` (the catch-all 404 echoes the path, JSON-escaped); the rebinding test does not exercise the configured host's case-insensitivity; `run.sh`'s `capture_status` names the admin port beside the three constants without saying so; `*.tfvars` sits in the `bench/scaleway` block of `.gitignore` though it is global; the rebuild after a restore that rounded timestamps skips undescribed pairs silently until reconcile (the engine refetches and re-stamps them; a `Walk` notice is the recorded follow-up); the `dispatched` log flag is raised before the format handler (every shipping format records); `IsLoopback` resolves a hostname `admin_listen` twice at start; the admin socket closes before the drain (deliberate); there is no way to run without an admin socket (§11.1: always on loopback); `humanBytes`, `allowGetHead` and the test harnesses' `binary`/`repoRoot` exist in more than one package; `promdelta` matches series by their exact text; the index-deleted crash leg does not force the rebuild to be in flight; the crash harness's cleanup backstop is SIGTERM only; the first Scaleway apply is where quota, the SBS volume id and the IOPS setting are confirmed; "the benchmark runs in CI on every release" (§13.1) has no CI configuration in the repository. |
