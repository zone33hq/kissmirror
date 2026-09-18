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
// index ready and returns the number of objects indexed.
//
// Rebuild never deletes. Serving continues during a rebuild, and a commit
// that upserts the same row at the same time is harmless.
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
	ix.ready.Store(true)
	return n, nil
}
