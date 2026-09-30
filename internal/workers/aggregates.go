package workers

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"sort"
	"time"

	"github.com/zone33hq/kissmirror/internal/index"
	"github.com/zone33hq/kissmirror/internal/metrics"
	"github.com/zone33hq/kissmirror/internal/store"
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
	// HostedBytes is what the hosted repos hold together: originals, which
	// max_size does not bound and nothing else holds a copy of (hosted spec
	// §10). It is part of Bytes.
	HostedBytes int64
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
	// HostedBytes is the part of Bytes that was published to the repo
	// (hosted spec §10): all of it for a hosted repo, none for a proxy one.
	HostedBytes int64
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
	// The hosted bytes follow the rule of the figures above: read when the
	// index is ready and answered, else carried over, gauges untouched.
	hosted, hostedKnown := map[string]int64{}, false
	if ready {
		if totals, err := w.deps.Index.HostedTotals(); err != nil {
			errs = append(errs, err)
		} else {
			hosted, hostedKnown = totals, true
		}
	}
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
		switch n, ok := hosted[name]; {
		case ok:
			f.HostedBytes = n
			w.m.hostedBytes.Set(float64(n), name)
		case hostedKnown:
			// Nothing hosted in this repo: a hosted repo whose last object
			// went says zero, and a proxy repo gets no series.
			if r := w.deps.Config.Repo(name); r != nil && r.Hosted() {
				w.m.hostedBytes.Set(0, name)
			}
		default:
			f.HostedBytes = was.HostedBytes
		}
		snap.HostedBytes += f.HostedBytes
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
