package workers

import (
	"fmt"

	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/metrics"
)

// FlushStats adds what each repo counted since the last flush to the row of
// the hour it is flushed in, and to the all-time row (spec §9.2). The loop
// runs it every minute, and Close once more.
//
// The tallies are the one set of counters behind the metrics endpoint, the
// hourly rows and the dashboard, and they only grow; what is stored here is
// the difference between two snapshots. A flush that failed does not move
// the mark, so the next one writes the whole period and nothing is lost.
//
// A period that straddles an hour boundary is counted in the hour of the
// flush. With a flush every minute that misplaces at most a minute of
// traffic, and the alternative — asking each counter when it moved — costs a
// timestamp on the path of every request.
func (w *Workers) FlushStats() error {
	hour := index.HourOf(w.clock.Now())
	current := w.deps.Tallies.Snapshot()

	w.stats.mu.Lock()
	defer w.stats.mu.Unlock()
	deltas := make(map[string]index.Counters, len(current))
	for repo, counts := range current {
		d := index.Counters(counts)
		d.Sub(index.Counters(w.stats.last[repo]))
		if !d.IsZero() {
			deltas[repo] = d
		}
	}
	if len(deltas) == 0 {
		return nil
	}
	if err := w.deps.Index.AddStats(hour, deltas); err != nil {
		return fmt.Errorf("workers: statistics: %w", err)
	}
	w.stats.last = current
	return nil
}

// PruneStats deletes the hourly rows older than ninety days (spec §9.2); the
// all-time rows stay. The nightly cleanup run calls it, because it is the
// one worker that already runs once a day.
func (w *Workers) PruneStats() error {
	before := index.HourOf(w.clock.Now().Add(-statsRetention))
	if err := w.deps.Index.PruneStats(before); err != nil {
		return fmt.Errorf("workers: prune statistics: %w", err)
	}
	return nil
}

// The two count types are the same fields in the same order, which is what
// the conversions above rely on.
var _ = index.Counters(metrics.Counts{})
