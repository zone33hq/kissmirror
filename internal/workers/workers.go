// Package workers is the housekeeping of a running instance (spec §9.2,
// §9.3, §10): the access stamps and the request counters into the index, the
// figures the dashboard reads, the disk watch, cleanup, reconcile and the
// index rebuild; and, since the auth step, the tokens' last uses, their
// expiry and the pruning of the audit log (auth.go).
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

	"github.com/zone33hq/kissmirror/internal/authz"
	"github.com/zone33hq/kissmirror/internal/cache"
	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/hosted"
	"github.com/zone33hq/kissmirror/internal/index"
	"github.com/zone33hq/kissmirror/internal/metrics"
	"github.com/zone33hq/kissmirror/internal/store"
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
	// uploadsEvery is how often the blob upload sessions of hosted oci
	// repos idle for an hour are ended (hosted spec §8.4, Plan S ruling S4).
	uploadsEvery = time.Minute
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
	// HostedStale reports whether a hosted index write failed since the
	// last hosted resync (Plan Q final review I2): the rebuild worker then
	// runs the resync, and what judges hosted objects by their rows waits.
	// Ready is not affected, and neither is anything proxy.
	HostedStale() bool
	// Fill rebuilds the index when it does not describe the store, one
	// rebuild at a time, and reports whether this call was the one that ran.
	// The guard is the index holder's, because it starts a rebuild of its
	// own before the workers exist (index.Late.Start).
	Fill(ctx context.Context) bool
	// ReconciledAt and SetReconciledAt persist the weekly reconcile's
	// schedule, so that an instance restarted every week still reconciles.
	ReconciledAt() (time.Time, error)
	SetReconciledAt(at time.Time) error
	// BuiltAt is when the last finished rebuild started, zero when unknown:
	// reconcile removes a hosted object without a sidecar and without a row
	// only when it is newer than that (Plan P final review I1).
	BuiltAt() (time.Time, error)

	ApplyAccess(batch []index.Access) error
	AddStats(hour int64, deltas map[string]index.Counters) error
	PruneStats(beforeHour int64) error
	Aggregates() ([]index.Aggregate, error)
	BlobFigures() (index.BlobFigures, error)
	Platforms(repo string) (map[string]int64, error)
	TopPackages(repo string, n int) ([]index.NameHits, error)
	HourlyStats(repo string, fromHour, toHour int64) (map[int64]index.Counters, error)
	Totals(repo string) (index.Counters, error)
	Unused(repo string, before time.Time, limit int) ([]index.Row, error)
	// ProxyLRU and ProxyTotalSize are what cleanup rules 2 and 3 evict by
	// and measure: proxy objects only, never a hosted one (hosted spec
	// §6.2, Plan P ruling R4). HostedTotals is the hosted bytes by repo.
	ProxyLRU(limit int) ([]index.Row, error)
	ProxyTotalSize() (int64, error)
	HostedTotals() (map[string]int64, error)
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
	_ Hosted = (*hosted.Service)(nil)
)

// Hosted is the hosted service as the workers use it: the retention pass the
// nightly cleanup runs over every hosted repo with rules (hosted spec §9.4),
// and the pointers reconcile reports when their target is gone (§11).
type Hosted interface {
	Run(ctx context.Context, c authz.Caller, repo *config.Repo, confirm bool) (hosted.RetentionReport, error)
	DanglingPointers(ctx context.Context, repo *config.Repo) ([]index.Pointer, error)
	// FinishDeleted finishes a delete a crash cut short: bytes gone, the
	// tombstone naming the same sha256 (review M2) and no older than the
	// publish (re-review N3). It reports whether it did, which is then no
	// data loss.
	FinishDeleted(ctx context.Context, id store.ID, rowSHA string, rowPublishedAt time.Time) (bool, error)
	// RemoveUnanswered removes a hosted object without a sidecar judged an
	// upload never answered, under its package lock, then its object's
	// (Plan P final review I2): a publish of the key never lands between
	// the look and the removal.
	RemoveUnanswered(ctx context.Context, o store.Orphan) (bool, error)
	// FinishDeletedWithoutRow finishes the delete of a hosted object that
	// has neither sidecar nor row when its tombstone names its bytes'
	// sha256 (Plan P final review I1), and reports whether it did.
	FinishDeletedWithoutRow(ctx context.Context, o store.Orphan) (bool, error)
	// Resync restores the hosted part of the index after a failed hosted
	// write, and reports whether it cleared the mark (Plan Q final review
	// I2): the rebuild worker runs it while HostedStale says so.
	Resync(ctx context.Context) (bool, error)
	// ExpireOCIUploads ends the blob upload sessions of hosted oci repos
	// idle for an hour, with their files in tmp/ (Plan S ruling S4).
	ExpireOCIUploads() int
	// OCIMarkedLayers is the hex of every config and layer the manifest
	// records of the hosted oci repos name, each with the first repo that
	// names it, and fails closed on what it cannot judge (Plan S final
	// review I1): reconcile keeps the bytes of a layer that lost both its
	// reference and its row while a stored manifest names it.
	OCIMarkedLayers(ctx context.Context, settle time.Duration) (map[string]string, error)
}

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

// Deps are what the workers run on. Everything but Logger, Clock and the
// three of the auth step is required; Clock defaults to the system clock.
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

	// TokenUses, Tokens and Audit are the auth step's (auth.go): the auth
	// store, authz and the audit log. Each one missing turns its worker off.
	TokenUses TokenUses
	Tokens    TokenExpiry
	Audit     AuditLog

	// Hosted is the hosted service: nil turns retention and reconcile's
	// pointer phase off, which an instance with no hosted repo never misses.
	Hosted Hosted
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
	// flushMu serialises FlushStamps (Plan S final review M1): the loop's
	// flush and a retention or cleanup pass's may otherwise overlap.
	flushMu sync.Mutex
	// reconcileSem is held by the reconcile pass that runs: the weekly one
	// or one an admin asked for, never both (review M5).
	reconcileSem chan struct{}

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
		prune     time.Time
	}

	// hostedWarned says that the disk watch has raised the early warning of
	// a disk filling with hosted objects, and not yet its end (diskwatch.go).
	hostedWarned atomic.Bool

	// expiry is the day each expiring token last raised its event, so that
	// the hourly pass raises one a day (auth.go).
	expiry struct {
		mu     sync.Mutex
		raised map[string]string
	}
}

type workerMetrics struct {
	storeBytes, storeObjects, storePackages *metrics.Gauge
	// hostedBytes is what each hosted repo holds (Plan P ruling R4):
	// originals, counted apart from the cache that max_size bounds.
	hostedBytes *metrics.Gauge
	// hostedMissing is the hosted objects the last reconcile found without
	// their bytes (hosted spec §11, Plan P ruling R10).
	hostedMissing                *metrics.Gauge
	storeMax, diskFree           *metrics.Gauge
	dedupSaved                   *metrics.Gauge
	deletedObjects, deletedBytes *metrics.Counter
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
	w := &Workers{deps: d, log: d.Logger, clock: d.Clock, cleanupSem: make(chan struct{}, 1),
		reconcileSem: make(chan struct{}, 1)}
	w.registerMetrics()
	w.registerAuthMetrics()
	now := w.clock.Now()
	w.snap.Store(&Snapshot{At: now})
	w.started, w.due.cleanup, w.due.prune = now, now, now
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
	// A hosted resync owed at start (a failed write before the restart, or
	// a kill: index.MarkRunning) runs at once rather than a minute later:
	// until it has, the hosted listings, uploads that check identities and
	// the blob collection wait for it.
	w.every(rebuildEvery, w.deps.Hosted != nil && w.deps.Index.HostedStale(), func(ctx context.Context) { w.RunRebuild(ctx) })
	if w.deps.Hosted != nil {
		w.every(uploadsEvery, false, func(context.Context) { w.deps.Hosted.ExpireOCIUploads() })
	}
	w.startAuth()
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

// Close stops every loop, waits for them, and flushes the access stamps, the
// request counters and the tokens' last uses one last time (spec §9.2, auth
// spec §4.3). The flushes happen after the loops have stopped, so that
// nothing is counted twice.
func (w *Workers) Close() error {
	w.cancel()
	w.wg.Wait()
	var uses error
	if w.deps.TokenUses != nil {
		uses = w.deps.TokenUses.FlushTokenUses(context.Background())
	}
	return errors.Join(w.FlushStamps(), w.FlushStats(), uses)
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
		hostedBytes: r.Gauge("kissmirror_hosted_bytes",
			"Bytes published to a hosted repo and held in the store, by repo: originals, which no cleanup rule evicts.", "repo"),
		hostedMissing: r.Gauge("kissmirror_hosted_missing_objects",
			"Objects of a hosted repo whose bytes the last reconcile found gone, by repo: data loss, until kissmirror admin reconcile --accept-missing.", "repo"),
		storeMax: r.Gauge("kissmirror_store_max_bytes", "The configured size limit of the store; zero when there is none."),
		diskFree: r.Gauge("kissmirror_disk_free_bytes", "Free bytes on the filesystem that holds the data directory."),
		// OCI spec §9: what the blobs/ tree saves, store-wide. It has no
		// label, because a blob belongs to no single repo.
		dedupSaved: r.Gauge("kissmirror_blob_dedup_saved_bytes",
			"Bytes the shared blob tree saves: the sum over blobs of (references - 1) * size."),
		deletedObjects: r.Counter("kissmirror_cleanup_deleted_objects_total",
			"Objects deleted by cleanup, by the rule that deleted them.", "repo", "reason"),
		deletedBytes: r.Counter("kissmirror_cleanup_deleted_bytes_total",
			"Bytes deleted by cleanup, by the rule that deleted them.", "repo", "reason"),
	}
	for _, repo := range w.deps.Config.Repos {
		w.m.storeBytes.Set(0, repo.Name)
		w.m.storeObjects.Set(0, repo.Name)
		w.m.storePackages.Set(0, repo.Name)
		if repo.Hosted() {
			w.m.hostedBytes.Set(0, repo.Name)
			w.m.hostedMissing.Set(0, repo.Name)
		}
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
	if errors.Is(err, ErrIndexNotReady) || errors.Is(err, ErrReconcileRunning) || ctx.Err() != nil {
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
