package index

import (
	"context"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/jonhicks/kissmirror/internal/store"
)

// rebuildBatch is the number of rows per transaction. Tests lower it.
var rebuildBatch = 1000

// builds counts the rebuilds that finished, of every index of the process.
var builds atomic.Uint64

// Builds is the number of rebuilds of an index that finished in this
// process, of this index or any other: a rebuild adds the rows of objects
// that were written without one (an index that opened late, one that was
// replaced), and what was rendered from the rows before it must be
// rendered again (Plan Q ruling Q35). The hosted pages' generations add
// it. It only grows.
func (ix *Index) Builds() uint64 { return builds.Load() }

// Rebuild walks the store and upserts one row per complete, described
// object, with last_access set to now so that nothing is evicted early
// (spec §9.3). Rows that are already there keep their hits. Then it reads
// records/ into the pointers and tombstones tables (hosted spec §11), when
// the store keeps records (store.Records, which *store.FS is). It marks the
// index ready, in the database, and returns the number of objects indexed.
//
// now is also recorded as the build time (BuiltAt): a caller passes the time
// the rebuild starts, so that every object older than it that has a sidecar
// has a row once it finishes (Plan P final review I1).
//
// Rebuild never deletes. Serving continues during a rebuild, and a commit
// that upserts the same row at the same time is harmless. A delete or a
// purge during a rebuild is not: the walk may have read the sidecar just
// before it went, and the row it then writes describes an object that is
// gone. Such a ghost row lives until reconcile removes it (Plan D).
//
// A write that failed while it ran (MarkStale) makes it ErrStale, and the
// index is left not ready: the walk may have passed that object before its
// sidecar was written.
func (ix *Index) Rebuild(ctx context.Context, st store.Store, now time.Time) (int, error) {
	ix.completion.Lock()
	stale := ix.stale
	ix.completion.Unlock()
	batch := make([]Row, 0, rebuildBatch)
	n := 0
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		if err := ix.upsertAll(batch); err != nil {
			return err
		}
		n += len(batch)
		batch = batch[:0]
		return nil
	}
	err := st.Walk(ctx, func(m *store.Meta) error {
		batch = append(batch, RowFromMeta(m, now))
		if len(batch) >= rebuildBatch {
			return flush()
		}
		return nil
	})
	if err == nil {
		err = ctx.Err()
	}
	if err == nil {
		err = flush()
	}
	if rs, ok := st.(store.Records); ok && err == nil {
		err = ix.rebuildRecords(ctx, rs)
	}
	if err != nil {
		return n, fmt.Errorf("index: rebuild: %w", err)
	}
	// Completion is written only here, at the successful end, the build
	// time first: a complete flag beside an older build time would let
	// reconcile take an original for an unanswered upload.
	ix.completion.Lock()
	defer ix.completion.Unlock()
	if ix.stale != stale {
		return n, fmt.Errorf("index: rebuild: %w", ErrStale)
	}
	if err := setBuiltAt(ix.w, now); err != nil {
		return n, fmt.Errorf("index: rebuild: %w", err)
	}
	if err := setComplete(ix.w, 1); err != nil {
		return n, fmt.Errorf("index: rebuild: %w", err)
	}
	ix.ready.Store(true)
	builds.Add(1)
	return n, nil
}

// rebuildRecords reads every record into the pointers and tombstones
// tables, rebuildBatch at a time. A record whose document does not decode,
// or does not describe the key it is filed under, is skipped, as Walk skips
// a sidecar it cannot read: the file stays for reconcile to report, and the
// index describes what can be trusted.
func (ix *Index) rebuildRecords(ctx context.Context, rs store.Records) error {
	var pointers []Pointer
	var tombstones []Tombstone
	flush := func() error {
		if len(pointers)+len(tombstones) == 0 {
			return nil
		}
		tx, err := ix.w.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		for _, p := range pointers {
			if err := putPointer(tx, p); err != nil {
				return err
			}
		}
		for _, t := range tombstones {
			if err := putTombstone(tx, t); err != nil {
				return err
			}
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		pointers, tombstones = pointers[:0], tombstones[:0]
		return nil
	}
	err := rs.WalkRecords(ctx, func(key string, doc []byte) error {
		_, kind, _, err := store.ParseRecordKey(key)
		if err != nil {
			return nil
		}
		switch kind {
		case store.RecordTombstones:
			t, err := store.DecodeTombstone(doc)
			if err != nil || t.RecordKey() != key {
				return nil
			}
			tombstones = append(tombstones, TombstoneFromRecord(t))
		default:
			p, err := store.DecodePointer(doc)
			if err != nil || p.RecordKey() != key {
				return nil
			}
			pointers = append(pointers, PointerFromRecord(p))
		}
		if len(pointers)+len(tombstones) >= rebuildBatch {
			return flush()
		}
		return nil
	})
	if err == nil {
		err = ctx.Err()
	}
	if err == nil {
		err = flush()
	}
	return err
}
