package index

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/jonhicks/kissmirror/internal/metrics"
	"github.com/jonhicks/kissmirror/internal/store"
)

// RetryInterval is how long Late waits before trying to open the index again.
// It is a variable so that a test can shorten it; nothing else changes it.
var RetryInterval = 30 * time.Second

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
func (l *Late) Fill(ctx context.Context) {
	l.mu.Lock()
	ix, dirty := l.ix, l.dirty
	l.dirty = false
	l.mu.Unlock()
	if ix == nil || (ix.Ready() && !dirty) {
		return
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
