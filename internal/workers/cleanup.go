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
}

// RuleReport is what one rule of spec §10 deleted.
type RuleReport struct {
	Deleted int   `json:"deleted"`
	Bytes   int64 `json:"bytes"`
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
	rep := Report{Reason: reason}
	for _, rule := range []func(context.Context, *Report) error{
		w.cleanUnused, w.cleanOverSize, w.cleanLowDisk,
	} {
		if err := rule(ctx, &rep); err != nil {
			return rep, err
		}
	}
	if rep.Deleted > 0 {
		w.log.Info("cleanup deleted objects", "reason", reason,
			"objects", rep.Deleted, "bytes", rep.Bytes, "failed", rep.Failed)
		w.event("info", "cleanup (%s) deleted %d objects, %d bytes", reason, rep.Deleted, rep.Bytes)
	}
	return rep, nil
}

// cleanUnused is rule 1: for every repo whose unused_days is not zero,
// delete the objects nobody has read since. The value is already resolved
// per repo (its own, else cleanup.unused_days); zero keeps for ever.
func (w *Workers) cleanUnused(ctx context.Context, rep *Report) error {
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
					rep.add(RuleUnused, deleted, bytes)
					return err
				}
				if n, ok := w.delete(ctx, RuleUnused, row, rep); ok {
					deleted, bytes = deleted+1, bytes+n
				}
			}
			rep.add(RuleUnused, deleted, bytes)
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
func (w *Workers) cleanOverSize(ctx context.Context, rep *Report) error {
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
				rep.add(RuleSize, deleted, bytes)
				return err
			}
			if n, ok := w.delete(ctx, RuleSize, row, rep); ok {
				deleted, bytes = deleted+1, bytes+n
			}
		}
		rep.add(RuleSize, deleted, bytes)
		if deleted == 0 {
			return nil
		}
		total -= bytes
	}
	return nil
}

// cleanLowDisk is rule 3: while free space is under min_free, delete the
// least recently used objects until it is back above min_free plus one per
// cent of the filesystem — the same margin the disk watch clears its flag
// on, so that one pass ends the low-disk state instead of leaving it on the
// edge.
//
// The filesystem is asked again after every batch, because it is the truth
// and because something else may be filling or freeing it at the same time.
// A store whose figures do not move with the deletions — another node's
// share of a network filesystem, a test double — stops the loop as soon as
// it has deleted what was missing, rather than emptying itself.
func (w *Workers) cleanLowDisk(ctx context.Context, rep *Report) error {
	for {
		usage, err := w.deps.Store.DiskUsage(ctx)
		if err != nil {
			return fmt.Errorf("workers: cleanup: %w", err)
		}
		want := w.freeBytesWanted(usage) + usage.TotalBytes/100
		if usage.FreeBytes >= want {
			return nil
		}
		missing := int64(want - usage.FreeBytes)
		rows, err := w.deps.Index.LRU(cleanupBatch)
		if err != nil {
			return fmt.Errorf("workers: cleanup: %w", err)
		}
		if len(rows) == 0 {
			return nil
		}
		deleted, bytes := 0, int64(0)
		for _, row := range rows {
			if bytes >= missing {
				break
			}
			if err := ctx.Err(); err != nil {
				rep.add(RuleDisk, deleted, bytes)
				return err
			}
			if n, ok := w.delete(ctx, RuleDisk, row, rep); ok {
				deleted, bytes = deleted+1, bytes+n
			}
		}
		rep.add(RuleDisk, deleted, bytes)
		if deleted == 0 || bytes >= missing {
			return nil
		}
	}
}

// delete removes one object and its row through the engine, and counts it.
// A delete that fails is counted and skipped: a pass must make progress even
// when one object cannot go — a directory that vanished, a permission — and
// the row stays for the next pass to try again.
//
// The bytes counted are the row's, not the file's. A row whose object is
// already gone therefore counts bytes that were freed earlier; asking the
// store first would cost a stat and a sidecar read per deleted object to
// make a housekeeping counter a little more exact.
func (w *Workers) delete(ctx context.Context, rule string, row index.Row, rep *Report) (int64, bool) {
	id := store.ID{Repo: row.Repo, Upstream: row.Upstream, Key: row.Key}
	if err := w.deps.Engine.Delete(ctx, id); err != nil {
		rep.Failed++
		w.log.Warn("cleanup could not delete an object", "id", id.String(), "err", err)
		return 0, false
	}
	w.m.deletedObjects.Inc(row.Repo, rule)
	if row.Size > 0 {
		w.m.deletedBytes.Add(uint64(row.Size), row.Repo, rule)
	}
	return row.Size, true
}
