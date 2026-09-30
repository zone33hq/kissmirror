package workers

import (
	"errors"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/index"
	"github.com/zone33hq/kissmirror/internal/metrics"
	"github.com/zone33hq/kissmirror/internal/store"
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
