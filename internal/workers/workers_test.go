package workers

import (
	"context"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/index"
	"github.com/zone33hq/kissmirror/internal/metrics"
	"github.com/zone33hq/kissmirror/internal/store"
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
	// minute later, which is what a failed rebuild relies on. Fill sets the
	// index ready inside the guard and releases it on return, so Ready can be
	// seen a moment before the guard is free: wait for the guard, not only
	// for Ready (Plan S ruling S104).
	eventually(t, "the guard to be released", func() bool { return w.RunRebuild(ctx) })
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
