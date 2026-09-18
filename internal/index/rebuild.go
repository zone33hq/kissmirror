package index

import (
	"context"
	"fmt"
	"time"

	"github.com/jonhicks/kissmirror/internal/store"
)

// rebuildBatch is the number of rows per transaction. Tests lower it.
var rebuildBatch = 1000

// Rebuild walks the store and upserts one row per complete, described
// object, with last_access set to now so that nothing is evicted early
// (spec §9.3). Rows that are already there keep their hits. It marks the
// index ready, in the database, and returns the number of objects indexed.
//
// Rebuild never deletes. Serving continues during a rebuild, and a commit
// that upserts the same row at the same time is harmless. A delete or a
// purge during a rebuild is not: the walk may have read the sidecar just
// before it went, and the row it then writes describes an object that is
// gone. Such a ghost row lives until reconcile removes it (Plan D).
func (ix *Index) Rebuild(ctx context.Context, st store.Store, now time.Time) (int, error) {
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
	if err != nil {
		return n, fmt.Errorf("index: rebuild: %w", err)
	}
	// Completion is written only here, at the successful end.
	if err := setComplete(ix.w, 1); err != nil {
		return n, fmt.Errorf("index: rebuild: %w", err)
	}
	ix.ready.Store(true)
	return n, nil
}
