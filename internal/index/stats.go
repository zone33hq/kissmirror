package index

import (
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// Counters is what one repo counted during a period (spec §6.8, §9.1).
type Counters struct {
	ClientRequests, Hits, Misses, Stale, NotFound, Passthrough, Denied, Errors int64
	UpstreamRequests, UpstreamErrors                                           int64
	BytesFromCache, BytesFromUpstream, BytesFetched                            int64
}

// statColumns are the columns of the stats table, in the order of fields.
var statColumns = []string{
	"client_requests", "hits", "misses", "stale", "notfound", "passthrough", "denied", "errors",
	"upstream_requests", "upstream_errors", "bytes_from_cache", "bytes_from_upstream", "bytes_fetched",
}

// fields returns pointers to the counters, in the order of statColumns.
func (c *Counters) fields() []*int64 {
	return []*int64{
		&c.ClientRequests, &c.Hits, &c.Misses, &c.Stale, &c.NotFound, &c.Passthrough, &c.Denied, &c.Errors,
		&c.UpstreamRequests, &c.UpstreamErrors, &c.BytesFromCache, &c.BytesFromUpstream, &c.BytesFetched,
	}
}

// Add adds o to c.
func (c *Counters) Add(o Counters) {
	theirs := o.fields()
	for i, mine := range c.fields() {
		*mine += *theirs[i]
	}
}

// Sub subtracts o from c. The statistics worker uses it to turn two
// snapshots of the process's tallies, which only ever grow, into the delta
// of one period.
func (c *Counters) Sub(o Counters) {
	theirs := o.fields()
	for i, mine := range c.fields() {
		*mine -= *theirs[i]
	}
}

// ClampZero raises every negative counter to zero. A difference of two
// snapshots is negative only when the two were not taken of the same thing —
// a flush that landed between two reads — and a negative figure on a
// dashboard is worse than one that is a second stale.
func (c *Counters) ClampZero() {
	for _, p := range c.fields() {
		if *p < 0 {
			*p = 0
		}
	}
}

// IsZero reports whether nothing was counted.
func (c Counters) IsZero() bool { return c == Counters{} }

// scanDest returns the Scan destinations for the stat columns.
func (c *Counters) scanDest() []any {
	dest := make([]any, 0, len(statColumns))
	for _, p := range c.fields() {
		dest = append(dest, p)
	}
	return dest
}

// allTime is the hour of the all-time row.
const allTime = 0

// HourOf returns the Unix hour of t.
func HourOf(t time.Time) int64 { return t.Unix() / 3600 }

var (
	addStatsSQL = func() string {
		sets := make([]string, len(statColumns))
		for i, c := range statColumns {
			sets[i] = c + " = " + c + " + excluded." + c
		}
		return "INSERT INTO stats (repo, hour, " + strings.Join(statColumns, ", ") + ") VALUES (?, ?" +
			strings.Repeat(", ?", len(statColumns)) + ") ON CONFLICT (repo, hour) DO UPDATE SET " + strings.Join(sets, ", ")
	}()
	sumStatsSQL = func() string {
		sums := make([]string, len(statColumns))
		for i, c := range statColumns {
			sums[i] = "COALESCE(SUM(" + c + "), 0)"
		}
		return "SELECT " + strings.Join(sums, ", ") + " FROM stats WHERE repo = ? AND hour >= ? AND hour > 0"
	}()
)

// AddStats adds each repo's delta to the row of the hour and to the
// all-time row, in one transaction.
func (ix *Index) AddStats(hour int64, deltas map[string]Counters) error {
	if hour <= allTime {
		return fmt.Errorf("index: stats: hour %d is reserved", hour)
	}
	repos := make([]string, 0, len(deltas))
	for repo := range deltas {
		repos = append(repos, repo)
	}
	sort.Strings(repos)
	tx, err := ix.w.Begin()
	if err != nil {
		return fmt.Errorf("index: %w", err)
	}
	defer tx.Rollback()
	stmt, err := tx.Prepare(addStatsSQL)
	if err != nil {
		return fmt.Errorf("index: %w", err)
	}
	defer stmt.Close()
	for _, repo := range repos {
		delta := deltas[repo]
		for _, h := range []int64{hour, allTime} {
			args := []any{repo, h}
			for _, p := range delta.fields() {
				args = append(args, *p)
			}
			if _, err := stmt.Exec(args...); err != nil {
				return fmt.Errorf("index: stats of %s: %w", repo, err)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("index: %w", err)
	}
	return nil
}

// HourlyStats returns the rows of a repo from fromHour to toHour, both
// included. The all-time row is never part of the result.
func (ix *Index) HourlyStats(repo string, fromHour, toHour int64) (map[int64]Counters, error) {
	rows, err := ix.r.Query("SELECT hour, "+strings.Join(statColumns, ", ")+
		" FROM stats WHERE repo = ? AND hour >= ? AND hour <= ? AND hour > 0", repo, fromHour, toHour)
	if err != nil {
		return nil, fmt.Errorf("index: %w", err)
	}
	defer rows.Close()
	out := map[int64]Counters{}
	for rows.Next() {
		var hour int64
		var c Counters
		if err := rows.Scan(append([]any{&hour}, c.scanDest()...)...); err != nil {
			return nil, fmt.Errorf("index: %w", err)
		}
		out[hour] = c
	}
	return out, rows.Err()
}

// WindowStats returns the sum of the hourly rows of a repo from fromHour on.
func (ix *Index) WindowStats(repo string, fromHour int64) (Counters, error) {
	var c Counters
	if err := ix.r.QueryRow(sumStatsSQL, repo, fromHour).Scan(c.scanDest()...); err != nil {
		return Counters{}, fmt.Errorf("index: %w", err)
	}
	return c, nil
}

// Totals returns the all-time row of a repo.
func (ix *Index) Totals(repo string) (Counters, error) {
	var c Counters
	err := ix.r.QueryRow("SELECT "+strings.Join(statColumns, ", ")+" FROM stats WHERE repo = ? AND hour = 0", repo).
		Scan(c.scanDest()...)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return Counters{}, fmt.Errorf("index: %w", err)
	}
	return c, nil
}

// PruneStats deletes the hourly rows before the given hour. The all-time
// row stays.
func (ix *Index) PruneStats(beforeHour int64) error {
	if _, err := ix.w.Exec(`DELETE FROM stats WHERE hour > 0 AND hour < ?`, beforeHour); err != nil {
		return fmt.Errorf("index: prune stats: %w", err)
	}
	return nil
}
