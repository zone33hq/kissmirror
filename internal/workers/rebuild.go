package workers

import "context"

// RunRebuild fills the index from the store when it does not describe it
// (spec §9.3), one rebuild at a time. It reports whether this call was the
// one that ran; a call made while a rebuild is under way returns false at
// once rather than queueing a second walk of the store.
//
// The guard is the index holder's and not this worker's, which is the whole
// point: `serve` starts without the index when it cannot be opened, retries
// and fills it as soon as it opens (spec §11.1), all before the first tick
// here. A guard that only knew about this worker's own re-entry would let
// that background fill and this pass walk meta/ at the same time — on exactly
// the stores whose rebuild takes longer than a minute.
//
// A rebuild that failed leaves the index not ready and raises its own event
// there; nothing more is said here, because the loop calls again a minute
// later and an event a minute would empty the ring of everything else.
//
// Once the index is ready, the same pass runs the hosted resync when a
// hosted write failed since the last one (Plan Q final review I2): the
// mark is in the database, so the first pass after a restart runs the
// resync the stopped process owed. A resync that failed is reported, and
// the next pass tries again.
func (w *Workers) RunRebuild(ctx context.Context) bool {
	ran := w.deps.Index.Fill(ctx)
	if w.deps.Hosted != nil && w.deps.Index.Ready() && w.deps.Index.HostedStale() {
		if _, err := w.deps.Hosted.Resync(ctx); err != nil && ctx.Err() == nil {
			w.report("hosted resync", err)
		}
	}
	return ran
}
