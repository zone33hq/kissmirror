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
