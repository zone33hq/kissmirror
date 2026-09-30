package workers

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/index"
	"github.com/zone33hq/kissmirror/internal/metrics"
	"github.com/zone33hq/kissmirror/internal/store"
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

// ErrReconcileRunning is RunReconcile's answer while a pass runs.
var ErrReconcileRunning = errors.New("workers: a reconcile pass is running")

// ReconcileReport is what one reconcile pass did. The admin API marshals it
// as it stands (`kissmirror admin reconcile`).
type ReconcileReport struct {
	// Walked is the sidecars read, Added the rows written for objects the
	// index did not know.
	Walked int `json:"walked"`
	Added  int `json:"added"`
	// Scanned is the index rows examined, Removed the ones whose object is
	// gone.
	Scanned int `json:"scanned"`
	Removed int `json:"removed"`
	// Orphans is the files removed, Skipped the ones left alone because they
	// had changed since they were reported, Unreadable the sidecars that
	// could not be parsed and were removed with the rest.
	Orphans    int `json:"orphans"`
	Skipped    int `json:"skipped"`
	Unreadable int `json:"unreadable"`
	// Undescribed is the pairs whose object is on disk but does not carry the
	// sidecar's stamp. Nothing is done about them here — `index restamp` is
	// what repairs them — but the operator hears about them once per pass.
	Undescribed int `json:"undescribed"`
	// Errors counts the failures the pass walked past.
	Errors int `json:"errors"`

	// The data loss of hosted repos (hosted spec §11), reported and never
	// removed: Missing is the hosted objects whose sidecar is there and whose
	// bytes are not, each counted once whether its row, its sidecar or both
	// said so; HostedUnreadable the hosted sidecars that cannot be parsed;
	// Dangling the tags and dist-tags that point to nothing. MissingByRepo
	// breaks Missing down; `kissmirror admin reconcile --accept-missing
	// <repo>` removes what is left of them.
	Missing          int            `json:"missing"`
	HostedUnreadable int            `json:"hosted_unreadable"`
	Dangling         int            `json:"dangling"`
	MissingByRepo    map[string]int `json:"missing_by_repo,omitempty"`
	// FinishedDeletes is the hosted keys whose bytes were gone because a
	// delete had removed them, its tombstone naming the same sha256, and a
	// crash had cut it short: what was left of them went, and none is a
	// loss (review M2).
	FinishedDeletes int `json:"finished_deletes,omitempty"`
	// HostedNoSidecar is the hosted objects whose bytes are there and whose
	// sidecar is not, older than the grace period, with no tombstone that
	// names their bytes, and either an index row, which proves the upload
	// was answered (Plan P Task 9 review I1), or bytes older than the
	// index's build, which may be an original a rebuild could not index
	// (final review I1): kept and not served until the sidecar is restored
	// from a backup.
	HostedNoSidecar int `json:"hosted_no_sidecar"`

	// loss is the counts per repo the events are raised from.
	loss map[string]*repoLoss
	// layers is the hosted layers phase 2 found whose reference sidecar is
	// gone and whose bytes are in the shared tree, by digest (Plan S ruling
	// S105): phase 3 walks those bytes as a blob no sidecar references, and
	// must keep them. At most one entry per hosted row of the index.
	layers map[string]store.ID
	// marked is the layers the manifest records of the hosted oci repos
	// name, by digest, each with a repo that names it (Plan S final review
	// I1), read once per pass when phase 3 first meets a blob no sidecar
	// references and phase 2 did not find; markRead says it was, markFailed
	// that it could not be, and every such blob is then kept.
	marked               map[string]string
	markRead, markFailed bool
}

// repoLoss is what one pass found lost in one hosted repo.
type repoLoss struct {
	missing, unreadable, dangling, noSidecar int
}

// lost returns the loss of a repo, creating it.
func (r *ReconcileReport) lost(repo string) *repoLoss {
	if r.loss == nil {
		r.loss = map[string]*repoLoss{}
	}
	l := r.loss[repo]
	if l == nil {
		l = &repoLoss{}
		r.loss[repo] = l
	}
	return l
}

// noteMissing counts one hosted object whose bytes are gone.
func (r *ReconcileReport) noteMissing(repo string) {
	r.Missing++
	r.lost(repo).missing++
	if r.MissingByRepo == nil {
		r.MissingByRepo = map[string]int{}
	}
	r.MissingByRepo[repo]++
}

// RunReconcile walks the store and the index against each other (spec §9.3):
// it adds a row for every complete object the index does not know, deletes
// every row whose object is gone, and removes the orphan files older than
// store.OrphanGrace. Younger orphans are left alone — they can be a commit
// in progress, here or, on a shared store, on another node.
//
// The two rules OCI spec §6.4 adds are the store's orphans like any other,
// so this pass needs nothing of its own for them: a blob that no sidecar
// references is reported once it is older than the grace period and removed
// only if nothing referenced it in between (store.FS.RemoveOrphan), unless
// it is the bytes of a hosted layer whose row phase 2 found without its
// reference sidecar, which are kept and reported (Plan S ruling S105), and a
// reference whose blob is gone loses its row in phase 2, because the store
// answers "not cached" for it, and its sidecar in phase 3.
//
// A hosted repo's objects are originals (hosted spec §11): a row or a
// sidecar whose bytes are gone is data loss, counted, logged per key and
// raised as one event per repo per pass with the gauge
// kissmirror_hosted_missing_objects (Plan P ruling R10), and neither is
// removed. An unreadable hosted sidecar is reported and kept too. Only a
// hosted object without a sidecar, older than the grace period, without an
// index row, and newer than the index's build is removed: an upload that
// never committed (Plan P ruling R24 writes the row after the sidecar,
// final review I1). Otherwise its bytes may be an original: they go only
// as the end of a delete a crash cut short, its tombstone naming their
// sha256, and are otherwise kept and reported (Plan P Task 9 review I1). A
// fourth phase reports the tags and dist-tags whose target is gone.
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
	// One pass at a time (review M5): two would walk the same store, count
	// the same losses twice and race each other's removals. A second one
	// is refused at once rather than queued: its report would be the
	// first's.
	select {
	case w.reconcileSem <- struct{}{}:
		defer func() { <-w.reconcileSem }()
	default:
		return rep, ErrReconcileRunning
	}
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
	if err := w.reconcilePointers(ctx, &rep); err != nil {
		return rep, err
	}
	w.reportReconcile(rep)
	w.reportLoss(rep)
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
			if id.Hosted() {
				w.checkHostedRow(ctx, id, row, rep)
				continue
			}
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

// checkHostedRow is phase 2 for a hosted row: a row whose object is gone
// is data loss, which is counted and logged, and the row stays, so that the
// listing and the operator still see what was published (hosted spec §11).
// An object that is there but does not carry its sidecar's stamp is not
// lost: `index restamp` repairs it. Nor is one whose bytes are there and
// whose sidecar is not (Stat answers "not found" for it): the bytes are
// judged at their path, and phase 3 judges the object, which it walks as
// an object without a sidecar (Plan P Task 9 review I1).
func (w *Workers) checkHostedRow(ctx context.Context, id store.ID, row index.Row, rep *ReconcileReport) {
	_, err := w.deps.Store.Stat(ctx, id)
	switch {
	case err == nil, errors.Is(err, store.ErrNotDescribed):
	case errors.Is(err, store.ErrUnreadable):
		// The bytes may well be there: phase 3 reports the sidecar as
		// unreadable, and counting it missing here too would count it twice.
	case errors.Is(err, store.ErrNotFound):
		switch there, err := w.hasObject(ctx, id); {
		case err != nil:
			rep.Errors++
			w.log.Warn("reconcile could not look at the bytes of a hosted object", "id", id.String(), "err", err)
			return
		case there:
			// A hosted layer's bytes are in the shared tree, which phase
			// 3 walks as blobs, not as objects without a sidecar: it is
			// told to keep them (Plan S ruling S105).
			if hex, ok := store.IsBlobKey(id.Key); ok {
				if rep.layers == nil {
					rep.layers = map[string]store.ID{}
				}
				rep.layers[hex] = id
			}
			return
		}
		if w.finishedDelete(ctx, id, row.SHA256, row.PublishedAt, rep) {
			return
		}
		rep.noteMissing(id.Repo)
		w.log.Error("a hosted object is missing from the store: its bytes are gone, and only a backup has them",
			"repo", id.Repo, "key", id.Key)
	default:
		rep.Errors++
		w.log.Warn("reconcile could not look at a hosted object", "id", id.String(), "err", err)
	}
}

// removeOrphans removes the files that belong to no complete, described
// object and are older than the grace period. A file that was written again
// since it was reported is left alone: between the report and here a commit
// can have put a live object at that path.
//
// A hosted repo's sidecar without its bytes, or one that cannot be read, is
// reported and kept (hosted spec §11): the first is counted as missing
// unless phase 2 already counted it by its row. A hosted object without a
// sidecar is judged by hostedWithoutSidecar.
func (w *Workers) removeOrphans(ctx context.Context, rep *ReconcileReport) error {
	notices, err := w.deps.Store.Orphans(ctx, store.OrphanGrace, func(o store.Orphan) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		rep.Scanned++
		w.pace(ctx, rep.Scanned)
		switch {
		case o.Hosted && o.Reason == store.ReasonNoSidecar:
			w.hostedWithoutSidecar(ctx, o, rep)
		case o.Hosted:
			w.keepHostedOrphan(ctx, o, rep)
		case o.Reason == store.ReasonNoReference && rep.keepLayer(ctx, w, o):
		default:
			w.removeOrphan(ctx, o, rep)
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

// keepLayer keeps a blob no sidecar references when it is the bytes of a
// hosted layer whose row phase 2 found without its reference sidecar (Plan
// S ruling S105, re-review 1 I-new-1): a stored manifest may still name it,
// so it is reported for repair, as a hosted object without a sidecar is,
// and never removed here. A layer that lost its row too (an index rebuild,
// or the hosted resync after a kill, removes the row of a key whose sidecar
// is gone) is kept and reported the same when the manifest records of a
// hosted oci repo name it (Plan S final review I1); when they cannot be
// read, every such blob is kept for the pass, which fails closed. An
// unreferenced layer no manifest names is the blob collection's to judge.
func (r *ReconcileReport) keepLayer(ctx context.Context, w *Workers, o store.Orphan) bool {
	hex, ok := store.IsBlobKey("blobs/sha256/" + filepath.Base(o.Path))
	if !ok {
		return false
	}
	if id, ok := r.layers[hex]; ok {
		w.keepWithoutSidecar(store.Orphan{ID: id, Path: o.Path, Reason: o.Reason, ModTime: o.ModTime, Hosted: true}, hex, r)
		return true
	}
	w.readMarked(ctx, r)
	if r.markFailed {
		r.Skipped++
		return true
	}
	repo, ok := r.marked[hex]
	if !ok {
		return false
	}
	id := store.ID{Repo: repo, Upstream: store.HostedUpstream, Key: "blobs/sha256/" + hex}
	w.keepWithoutSidecar(store.Orphan{ID: id, Path: o.Path, Reason: o.Reason, ModTime: o.ModTime, Hosted: true}, "", r)
	return true
}

// readMarked reads, once per pass, the layers the manifest records of the
// hosted oci repos name (Plan S final review I1). Their files younger than
// the grace period are not judged: a commit in progress writes a manifest's
// bytes before its sidecar, and this reads without the collection's lock.
// A pass whose configuration has a hosted oci repo and no hosted service to
// read it with fails closed as a read that failed does.
func (w *Workers) readMarked(ctx context.Context, r *ReconcileReport) {
	if r.markRead {
		return
	}
	r.markRead = true
	if w.deps.Hosted == nil {
		for _, repo := range w.deps.Config.Repos {
			if repo.Hosted() && repo.Format == config.FormatOCI {
				r.markFailed = true
				r.Errors++
				w.log.Warn("reconcile has no hosted service to read the manifests of a hosted oci repo with; the blobs no sidecar references are kept",
					"repo", repo.Name)
				return
			}
		}
		return
	}
	marked, err := w.deps.Hosted.OCIMarkedLayers(ctx, store.OrphanGrace)
	if err != nil {
		r.markFailed = true
		r.Errors++
		w.log.Warn("reconcile could not read the layers the hosted manifests name; the blobs no sidecar references are kept", "err", err)
		w.event("warn", "reconcile kept the blobs no sidecar references: %v", err)
		return
	}
	r.marked = marked
}

// removeOrphan removes one orphan file, unless it changed since it was
// reported.
func (w *Workers) removeOrphan(ctx context.Context, o store.Orphan, rep *ReconcileReport) {
	switch err := w.deps.Store.RemoveOrphan(ctx, o); {
	case errors.Is(err, store.ErrOrphanChanged):
		rep.Skipped++
		return
	case err != nil:
		rep.Errors++
		w.log.Warn("reconcile could not remove an orphan", "reason", o.Reason, "err", err)
		return
	}
	rep.Orphans++
	if o.Reason == store.ReasonUnreadable {
		rep.Unreadable++
	}
}

// hostedWithoutSidecar judges a hosted object whose bytes are there and
// whose sidecar is not, older than the grace period (Plan P Task 9 review
// I1). With an index row it was published: a delete that removed the
// sidecar and stopped there is finished when its tombstone names the row's
// sha256 and is no older than the publish; anything else keeps the bytes
// and the row, reported, since present bytes are never removed whatever
// their sidecar says (hosted spec §14). Without a row, hostedWithoutRow
// judges it.
func (w *Workers) hostedWithoutSidecar(ctx context.Context, o store.Orphan, rep *ReconcileReport) {
	row, ok, err := w.deps.Index.Get(o.ID.Repo, o.ID.Upstream, o.ID.Key)
	switch {
	case err != nil:
		rep.Errors++
		w.log.Warn("reconcile could not look up the row of a hosted object without a sidecar; it is kept",
			"repo", o.ID.Repo, "key", o.ID.Key, "err", err)
		return
	case !ok:
		w.hostedWithoutRow(ctx, o, rep)
		return
	}
	if w.finishedDelete(ctx, o.ID, row.SHA256, row.PublishedAt, rep) {
		return
	}
	w.keepWithoutSidecar(o, row.SHA256, rep)
}

// hostedWithoutRow judges a hosted object that has neither sidecar nor index
// row (Plan P final review I1). A row is written after the sidecar (Plan P
// ruling R24), so bytes that arrived after the index was built, newer than
// Index.BuiltAt, are an upload that was never answered, and they go. Older
// bytes may be a published original whose sidecar was lost before a
// rebuild, which could then write no row for it: they go only as the end
// of a delete a crash cut short, its tombstone naming their sha256, and are
// otherwise kept and reported. A build time the index cannot give, or does
// not have, keeps them too.
func (w *Workers) hostedWithoutRow(ctx context.Context, o store.Orphan, rep *ReconcileReport) {
	// A row missing because its write failed is no evidence: nothing is
	// judged by it until the hosted resync has run (Plan Q final review
	// I2), and the next pass looks again.
	if w.deps.Index.HostedStale() {
		rep.Skipped++
		return
	}
	built, err := w.deps.Index.BuiltAt()
	if err != nil {
		rep.Errors++
		w.log.Warn("reconcile could not read when the index was built; a hosted object without a sidecar is kept",
			"repo", o.ID.Repo, "key", o.ID.Key, "err", err)
		return
	}
	if !built.IsZero() && o.ModTime.After(built) {
		w.removeUnanswered(ctx, o, rep)
		return
	}
	if w.deps.Hosted != nil {
		done, err := w.deps.Hosted.FinishDeletedWithoutRow(ctx, o)
		switch {
		case err != nil:
			rep.Errors++
			w.log.Warn("reconcile could not look at the tombstone of a hosted object without a sidecar; it is kept",
				"repo", o.ID.Repo, "key", o.ID.Key, "err", err)
			return
		case done:
			rep.FinishedDeletes++
			return
		}
	}
	w.keepWithoutSidecar(o, "", rep)
}

// keepWithoutSidecar counts and logs a hosted object whose sidecar is gone
// and whose bytes are kept (Plan P Task 9 review I1, final review I1): sha
// is its row's, "" when it has none.
func (w *Workers) keepWithoutSidecar(o store.Orphan, sha string, rep *ReconcileReport) {
	rep.HostedNoSidecar++
	rep.lost(o.ID.Repo).noSidecar++
	w.log.Error("a published hosted object has lost its sidecar: its bytes are kept, and it is not served; "+
		"restore its sidecar from a backup, then run kissmirror index restamp if the copy lost its times",
		"repo", o.ID.Repo, "key", o.ID.Key, "sha256", sha, "path", o.Path)
}

// removeUnanswered removes a hosted object without a sidecar and without a
// row, an upload that was never answered, through the hosted service, which
// takes the key's package lock and then its object's lock (Plan P final
// review I2): the store's own removal checks the file's time, but a publish
// of the key could otherwise land between that check and the removal.
// Without the hosted service nothing is removed: the file is counted as
// skipped, and the next pass looks again.
func (w *Workers) removeUnanswered(ctx context.Context, o store.Orphan, rep *ReconcileReport) {
	if w.deps.Hosted == nil {
		rep.Skipped++
		return
	}
	switch gone, err := w.deps.Hosted.RemoveUnanswered(ctx, o); {
	case errors.Is(err, store.ErrOrphanChanged):
		rep.Skipped++
	case err != nil:
		rep.Errors++
		w.log.Warn("reconcile could not remove an unanswered hosted upload", "repo", o.ID.Repo, "key", o.ID.Key, "err", err)
	case gone:
		rep.Orphans++
	default:
		rep.Skipped++
	}
}

// hasObject reports whether the bytes of a hosted object are at their path,
// whatever its sidecar says. A store that cannot look answers false, as
// Stat's "not found" did.
func (w *Workers) hasObject(ctx context.Context, id store.ID) (bool, error) {
	l, ok := w.deps.Store.(interface {
		HasObject(ctx context.Context, id store.ID) (bool, error)
	})
	if !ok {
		return false, nil
	}
	return l.HasObject(ctx, id)
}

// finishedDelete asks the hosted service whether a hosted key whose bytes
// are gone was deleted, its tombstone naming the same sha256, and has it
// finish that delete (review M2): true means it did, and there is no loss.
func (w *Workers) finishedDelete(ctx context.Context, id store.ID, sha string, published time.Time, rep *ReconcileReport) bool {
	if w.deps.Hosted == nil {
		return false
	}
	done, err := w.deps.Hosted.FinishDeleted(ctx, id, sha, published)
	if err != nil {
		rep.Errors++
		w.log.Warn("reconcile could not look at the tombstone of a hosted object", "id", id.String(), "err", err)
		return false
	}
	if done {
		rep.FinishedDeletes++
	}
	return done
}

// keepHostedOrphan counts a hosted sidecar that phase 3 must not remove.
// A failure to read the index is counted and the walk goes on (Plan P Task
// 9 review Minor 1): one row the index cannot give must not leave the rest
// of the store unexamined.
func (w *Workers) keepHostedOrphan(ctx context.Context, o store.Orphan, rep *ReconcileReport) {
	if o.Reason == store.ReasonUnreadable {
		rep.HostedUnreadable++
		rep.lost(o.ID.Repo).unreadable++
		w.log.Error("a hosted sidecar cannot be read; it is kept, and its object is not served",
			"repo", o.ID.Repo, "key", o.ID.Key, "path", o.Path)
		return
	}
	// The row of a lost object was counted in phase 2; a sidecar the index
	// has no row for (a rebuild indexes complete objects only) is counted
	// here.
	if _, ok, err := w.deps.Index.Get(o.ID.Repo, o.ID.Upstream, o.ID.Key); err != nil {
		rep.Errors++
		w.log.Warn("reconcile could not look up the row of a hosted sidecar without its object; it is kept",
			"repo", o.ID.Repo, "key", o.ID.Key, "err", err)
		return
	} else if ok {
		return
	}
	if w.finishedDelete(ctx, o.ID, "", time.Time{}, rep) {
		return
	}
	rep.noteMissing(o.ID.Repo)
	w.log.Error("a hosted object is missing from the store: its bytes are gone, and only a backup has them",
		"repo", o.ID.Repo, "key", o.ID.Key)
}

// reconcilePointers is phase 4: the tags and dist-tags of hosted repos whose
// target is gone, reported per pointer in the log and counted (hosted spec
// §11). The hosted service judges them, by format.
func (w *Workers) reconcilePointers(ctx context.Context, rep *ReconcileReport) error {
	if w.deps.Hosted == nil {
		return nil
	}
	for _, repo := range w.deps.Config.Repos {
		if !repo.Hosted() {
			continue
		}
		ps, err := w.deps.Hosted.DanglingPointers(ctx, repo)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			rep.Errors++
			w.log.Warn("reconcile could not judge the pointers of a hosted repo", "repo", repo.Name, "err", err)
			continue
		}
		for _, p := range ps {
			rep.Dangling++
			rep.lost(repo.Name).dangling++
			w.log.Error("a tag or dist-tag of a hosted repo points to nothing", "repo", repo.Name,
				"kind", p.Kind, "scope", p.Scope, "name", p.Name, "target", p.Target)
		}
	}
	return nil
}

// reportLoss sets kissmirror_hosted_missing_objects for every hosted repo,
// and raises one event per repo that lost something (Plan P ruling R10):
// never one per key, which would push everything else out of the ring of
// fifty.
func (w *Workers) reportLoss(rep ReconcileReport) {
	for _, repo := range w.deps.Config.Repos {
		if repo.Hosted() {
			w.m.hostedMissing.Set(float64(rep.MissingByRepo[repo.Name]), repo.Name)
		}
	}
	repos := make([]string, 0, len(rep.loss))
	for repo := range rep.loss {
		repos = append(repos, repo)
	}
	sort.Strings(repos)
	for _, repo := range repos {
		l := rep.loss[repo]
		// A hosted repo that has left the configuration still holds
		// originals: its figure is set too.
		w.m.hostedMissing.Set(float64(l.missing), repo)
		var parts []string
		if l.missing > 0 {
			parts = append(parts, fmt.Sprintf("%s missing from the store", count(l.missing, "hosted object is", "hosted objects are")))
		}
		if l.unreadable > 0 {
			parts = append(parts, count(l.unreadable, "hosted sidecar cannot be read", "hosted sidecars cannot be read"))
		}
		if l.dangling > 0 {
			parts = append(parts, fmt.Sprintf("%s to nothing", count(l.dangling, "tag or dist-tag points", "tags or dist-tags point")))
		}
		if l.noSidecar > 0 {
			parts = append(parts, fmt.Sprintf("%s, kept and not served", count(l.noSidecar, "published hosted object has lost its sidecar", "published hosted objects have lost their sidecar")))
		}
		// accept-missing removes what is gone; a sidecar-less original is
		// not gone, and only a restore of its sidecar brings it back. The
		// gauge counts the missing objects only, so it is not named for the
		// sidecar-less ones, which the log names (Plan P final review F3).
		see := "see the log and kissmirror_hosted_missing_objects"
		advice := fmt.Sprintf("restore from a backup, or accept the loss with kissmirror admin reconcile --accept-missing %s", repo)
		if l.missing+l.unreadable+l.dangling == 0 {
			see = "the log names their keys"
			advice = "restore their sidecars from a backup, then run kissmirror index restamp if the copy lost its times"
		} else if l.noSidecar > 0 {
			advice = fmt.Sprintf("restore from a backup (a lost sidecar too, then kissmirror index restamp if the copy lost its times), "+
				"or accept the loss of what is missing with kissmirror admin reconcile --accept-missing %s", repo)
		}
		w.deps.Events.Add(metrics.Event{Time: w.clock.Now(), Level: "warn", Repo: repo, Message: fmt.Sprintf(
			"%s: %s; %s, %s", repo, strings.Join(parts, "; "), see, advice)})
	}
}

// count is "1 thing is" or "3 things are".
func count(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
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
