package workers

import "fmt"

// FlushStamps writes the access stamps the engine batched in memory into the
// index, in one transaction (spec §9.2). The loop runs it every ten seconds,
// and Close once more.
//
// A batch whose write failed is put back into the engine's batch rather than
// dropped: last_access and hits are what cleanup evicts by, and a cache that
// forgets them throws away what is in daily use. Putting them back there
// rather than keeping them here also bounds the memory — the batch holds one
// entry per object, however many flushes failed in a row — and the next
// flush writes the stamps of both rounds, which is exactly right, because
// ApplyAccess adds hits and keeps the later access time.
func (w *Workers) FlushStamps() error {
	stamps := w.deps.Engine.Stamps()
	batch := stamps.Drain()
	if len(batch) == 0 {
		return nil
	}
	if err := w.deps.Index.ApplyAccess(batch); err != nil {
		stamps.Restore(batch)
		return fmt.Errorf("workers: access stamps: %w", err)
	}
	// The blob collection read the batch from the engine until now (Plan S
	// ruling S87); it reads it from the index from here on.
	stamps.Applied()
	return nil
}
