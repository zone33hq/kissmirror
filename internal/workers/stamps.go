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
//
// One flush at a time (Plan S final review M1): the loop flushes every ten
// seconds, and a retention or cleanup pass flushes before it reads the
// index. A second Drain while a batch is being written would replace the
// batch Peek reads, and the first flush's Applied would then clear the
// second's, so that for a moment a stamp would be neither in the engine
// nor in the index (Plan S ruling S87). The lock is held around the index
// write, and nothing else is taken under it but the index's own.
func (w *Workers) FlushStamps() error {
	w.flushMu.Lock()
	defer w.flushMu.Unlock()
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
