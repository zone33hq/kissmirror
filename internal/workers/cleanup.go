package workers

import (
	"context"
	"errors"
	"fmt"

	"github.com/zone33hq/kissmirror/internal/index"
	"github.com/zone33hq/kissmirror/internal/store"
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
	// Retention is what the retention rules of the hosted repos deleted,
	// per repo, in a nightly or an admin pass (hosted spec §9.4); their
	// deletions are not in the totals above, which are the cache's.
	Retention []RetentionSummary `json:"retention,omitempty"`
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
// A nightly pass then applies the retention rules of the hosted repos
// (retention.go), which delete through the hosted service, audited, with
// their tombstones: that is the only way a pass removes a hosted object. A
// pass an admin asked for is cleanup only (review M4).
//
// No rule ever evicts a hosted object (hosted spec §6.2): hosted repos are
// skipped by rule 1, rules 2 and 3 read the proxy LRU alone and measure
// max_size against proxy bytes (Plan P ruling R4), and delete refuses a
// hosted row whatever query returned it.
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
	return w.runCleanup(ctx, reason)
}

// ErrCleanupBusy is TryCleanup's answer while a pass is running.
var ErrCleanupBusy = errors.New("workers: a cleanup pass is running")

// TryCleanup is RunCleanup for a caller that must not wait (review I5): an
// upload short of room asks for a pass for a full disk, and behind a nightly
// pass that deletes for minutes its client would wait for nothing. It
// answers ErrCleanupBusy at once while a pass runs; the upload then answers
// 507, and its retry comes after the pass.
func (w *Workers) TryCleanup(ctx context.Context, reason string) (Report, error) {
	select {
	case w.cleanupSem <- struct{}{}:
		defer func() { <-w.cleanupSem }()
	default:
		return Report{Reason: reason}, ErrCleanupBusy
	}
	return w.runCleanup(ctx, reason)
}

// runCleanup is a pass, the caller holding cleanupSem.
func (w *Workers) runCleanup(ctx context.Context, reason string) (Report, error) {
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
	rules := []func(context.Context, *pass) error{w.cleanUnused, w.cleanOverSize, w.cleanLowDisk}
	if retains(reason) {
		rules = append(rules, w.runRetention)
	}
	for _, rule := range rules {
		if err := rule(ctx, p); err != nil {
			w.cleanupRecord(ctx, p.rep, err)
			return p.rep, err
		}
	}
	w.cleanupRecord(ctx, p.rep, nil)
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
// per repo (its own, else cleanup.unused_days); zero keeps for ever. A
// hosted repo is skipped whatever it says: configuration gives it zero, and
// its objects are originals (hosted spec §6.2).
func (w *Workers) cleanUnused(ctx context.Context, p *pass) error {
	for _, repo := range w.deps.Config.Repos {
		if repo.UnusedDays <= 0 || repo.Hosted() {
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
				if f, ok := w.delete(ctx, RuleUnused, row, p); ok {
					deleted, bytes = deleted+1, bytes+f.bytes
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
// committed. The store is its proxy objects (Plan P ruling R4): hosted
// bytes are neither counted against max_size nor evicted to meet it.
//
// The store is measured again after every batch rather than debited with
// what the batch deleted: deleting a reference to a layer that another
// reference still holds frees nothing (OCI spec §6.4), and a rule that
// subtracted the reference's size would stop with the store still over its
// limit. Within a batch the rule stops on the bytes actually freed, which the
// delete reports.
func (w *Workers) cleanOverSize(ctx context.Context, p *pass) error {
	max := int64(w.deps.Config.Cleanup.MaxSize)
	if max <= 0 {
		return nil
	}
	total, err := w.deps.Index.ProxyTotalSize()
	if err != nil {
		return fmt.Errorf("workers: cleanup: %w", err)
	}
	target := max / 10 * 9
	for total > target {
		rows, err := w.deps.Index.ProxyLRU(cleanupBatch)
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
			if f, ok := w.delete(ctx, RuleSize, row, p); ok {
				deleted, bytes = deleted+1, bytes+f.bytes
			}
		}
		p.rep.add(RuleSize, deleted, bytes)
		if deleted == 0 {
			return nil
		}
		if total, err = w.deps.Index.ProxyTotalSize(); err != nil {
			return fmt.Errorf("workers: cleanup: %w", err)
		}
	}
	return nil
}

// cleanLowDisk is rule 3: while the filesystem is under min_free, delete the
// least recently used proxy objects (hosted spec §6.2: never a hosted one)
// until it is back above min_free plus one per cent of the filesystem, the
// same margin the disk watch clears its flag on, so that one pass ends the
// low-disk state instead of leaving it on the edge.
//
// Inodes are a target of their own, beside the bytes, because the disk watch
// raises the flag on either (spec §10, CheckDisk): a cache of many small
// files runs out of inodes while the free space still looks healthy, and a
// rule that only ever freed bytes would leave such a filesystem latched into
// pass-through with a cleanup every minute that frees nothing. Every object
// deleted gives back two inodes, its own and its sidecar's; a reference to a
// layer that another reference still holds gives back one, its sidecar
// (OCI spec §6.4). The pass stops when both targets are met, whichever is
// reached last.
//
// The filesystem is asked again after every batch, because it is the truth
// and because something else may be filling or freeing it at the same time.
// A store whose figures do not move with the deletions — another node's
// share of a network filesystem, a test double — stops the loop as soon as
// it has deleted what was missing, rather than emptying itself: the progress
// compared against the targets is what this pass deleted, not what the
// filesystem now reports.
func (w *Workers) cleanLowDisk(ctx context.Context, p *pass) error {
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
		rows, err := w.deps.Index.ProxyLRU(cleanupBatch)
		if err != nil {
			return fmt.Errorf("workers: cleanup: %w", err)
		}
		if len(rows) == 0 {
			return nil
		}
		deleted, bytes, inodes := 0, int64(0), int64(0)
		enough := func() bool {
			return bytes >= missingBytes && inodes >= missingInodes
		}
		for _, row := range rows {
			if enough() {
				break
			}
			if err := ctx.Err(); err != nil {
				p.rep.add(RuleDisk, deleted, bytes)
				return err
			}
			if f, ok := w.delete(ctx, RuleDisk, row, p); ok {
				deleted, bytes, inodes = deleted+1, bytes+f.bytes, inodes+f.inodes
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
// The bytes counted are what the delete freed (freedBy): the row's size for
// an object, and for a blob reference the layer's size only when it was the
// last. A row whose object is already gone still counts bytes that were
// freed earlier; asking the store first would cost a stat and a sidecar read
// per deleted object to make a housekeeping counter a little more exact.
//
// A hosted row is refused before anything is touched, whatever query
// returned it: the queries of the three rules never return one, and this is
// the backstop that keeps a mistake there from deleting an original (hosted
// spec §6.2). It is logged once per pass, like a failed delete.
func (w *Workers) delete(ctx context.Context, rule string, row index.Row, p *pass) (freed, bool) {
	id := store.ID{Repo: row.Repo, Upstream: row.Upstream, Key: row.Key}
	if p.failed[id.String()] {
		return freed{}, false
	}
	if id.Hosted() {
		p.failed[id.String()] = true
		w.log.Error("cleanup was handed a hosted object and left it alone", "id", id.String(), "rule", rule)
		return freed{}, false
	}
	if err := w.deps.Engine.Delete(ctx, id); err != nil {
		p.rep.Failed++
		p.failed[id.String()] = true
		w.log.Warn("cleanup could not delete an object", "id", id.String(), "err", err)
		return freed{}, false
	}
	f := w.freedBy(ctx, row)
	w.m.deletedObjects.Inc(row.Repo, rule)
	if f.bytes > 0 {
		w.m.deletedBytes.Add(uint64(f.bytes), row.Repo, rule)
	}
	return f, true
}

// freed is what one delete gave back to the filesystem.
type freed struct {
	bytes, inodes int64
}

// freedBy is what deleting row gave back. An object gives its bytes and two
// inodes, its own and its sidecar's. A blob reference gives its sidecar's
// inode and nothing else, unless it was the layer's last reference: the store
// then removed the blob with it (OCI spec §6.4), which it tells by counting
// no reference left, and the layer's bytes and inode are freed too.
//
// The count is taken after the delete, so a purge that removes the layer's
// other reference in between makes both claim the bytes; that is a counter
// off by one layer in a race nobody schedules, and rule 2 measures the store
// again anyway. A count that fails claims nothing, which errs towards
// deleting a little more rather than stopping over a limit.
func (w *Workers) freedBy(ctx context.Context, row index.Row) freed {
	hex, ok := store.IsBlobKey(row.Key)
	if !ok || row.Kind != string(store.KindBlob) {
		return freed{bytes: row.Size, inodes: 2}
	}
	n, err := w.deps.Store.BlobReferences(ctx, hex)
	if err != nil {
		w.log.Warn("cleanup could not count the references of a layer", "blob", hex, "err", err)
		return freed{inodes: 1}
	}
	if n > 0 {
		return freed{inodes: 1}
	}
	return freed{bytes: row.Size, inodes: 2}
}
