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
	// abandoned is set by Abandon: Close then leaves the running mark, so
	// the next start resyncs the hosted part (Plan S ruling S107).
	abandoned bool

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

func (l *Late) BlobFigures() (BlobFigures, error) {
	if ix := l.get(); ix != nil {
		return ix.BlobFigures()
	}
	return BlobFigures{}, nil
}

func (l *Late) Platforms(repo string) (map[string]int64, error) {
	if ix := l.get(); ix != nil {
		return ix.Platforms(repo)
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

func (l *Late) ProxyLRU(limit int) ([]Row, error) {
	if ix := l.get(); ix != nil {
		return ix.ProxyLRU(limit)
	}
	return nil, nil
}

func (l *Late) ProxyTotalSize() (int64, error) {
	if ix := l.get(); ix != nil {
		return ix.ProxyTotalSize()
	}
	return 0, nil
}

func (l *Late) HostedTotals() (map[string]int64, error) {
	if ix := l.get(); ix != nil {
		return ix.HostedTotals()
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

// BuiltAt is Index.BuiltAt, the zero time without an index: reconcile, which
// needs a ready index anyway, then keeps what it cannot judge.
func (l *Late) BuiltAt() (time.Time, error) {
	if ix := l.get(); ix != nil {
		return ix.BuiltAt()
	}
	return time.Time{}, nil
}

// MarkHostedStale is Index.MarkHostedStale of the index that is open (Plan
// Q final review I2). Without one, there is nothing to mark: the writes go
// nowhere, and the late open marks the hosted part stale itself (open).
func (l *Late) MarkHostedStale() error {
	if ix := l.get(); ix != nil {
		return ix.MarkHostedStale()
	}
	return nil
}

// HostedStale is Index.HostedStale of the index that is open; false without
// one, which is not Ready anyway.
func (l *Late) HostedStale() bool {
	ix := l.get()
	return ix != nil && ix.HostedStale()
}

// HostedStaleMarks is Index.HostedStaleMarks of the index that is open, 0
// without one.
func (l *Late) HostedStaleMarks() uint64 {
	if ix := l.get(); ix != nil {
		return ix.HostedStaleMarks()
	}
	return 0
}

// ClearHostedStale is Index.ClearHostedStale of the index that is open.
// Without one there is no mark to clear, and nothing was resynced.
func (l *Late) ClearHostedStale(marks uint64) (bool, error) {
	if ix := l.get(); ix != nil {
		return ix.ClearHostedStale(marks)
	}
	return false, nil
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
	// A process killed with the index open may have left a hosted object
	// without its row, or a row without its object (MarkRunning): the
	// hosted resync repairs both, the rows it keeps with their last access.
	if killed, err := ix.MarkRunning(); err != nil {
		l.log.Warn("the index could not record that it is open; a kill will not be noticed at the next start", "err", err)
	} else if killed && !late {
		l.log.Info("the process before did not stop cleanly: the hosted part of the index is resynced")
		if err := ix.MarkHostedStale(); err != nil {
			l.log.Warn("the index could not record that its hosted part needs a resync; the resync runs in this process all the same", "err", err)
		}
	}
	if late {
		// The removals of hosted rows and tombstones went nowhere too, and
		// a rebuild never deletes: the hosted resync removes them (Plan Q
		// final review I2).
		if err := ix.MarkHostedStale(); err != nil {
			l.log.Warn("the index could not record that its hosted part needs a resync; the resync runs in this process all the same", "err", err)
		}
	}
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

// Abandon tells Close not to record a clean stop: the server's shutdown did
// not drain every handler (its grace ran out, or it stopped serving on an
// error), and net/http does not stop the handlers it cut. One of them may
// commit a hosted object once the index is closed, when its row write goes
// nowhere and HostedIndexFailed marks nothing, so the next start must
// resync the hosted part as after a kill (Plan S ruling S107, re-review 1
// M-new-2).
func (l *Late) Abandon() {
	l.mu.Lock()
	l.abandoned = true
	l.mu.Unlock()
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
	ix, abandoned := l.ix, l.abandoned
	l.ix = nil
	l.mu.Unlock()
	if ix == nil {
		return
	}
	switch {
	case abandoned:
		l.log.Warn("the stop is not recorded as clean: requests were cut while they ran; the next start resyncs the hosted part")
	default:
		if err := ix.MarkStopped(); err != nil {
			l.log.Warn("the index could not record that the process stopped; the next start resyncs its hosted part", "err", err)
		}
	}
	ix.Close()
}

func (l *Late) event(level, message string) {
	if l.events != nil {
		l.events.Add(metrics.Event{Level: level, Message: message})
	}
}
