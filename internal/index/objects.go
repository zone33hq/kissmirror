package index

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/zone33hq/kissmirror/internal/store"
)

// Row is one cached object as the index sees it. Times have second
// precision and are in UTC.
type Row struct {
	Repo, Upstream, Key string
	Kind, Name          string
	Size                int64
	SHA256              string
	FetchedAt           time.Time
	LastAccess          time.Time
	Hits                int64
	// Platform is the sidecar's: "<os>/<arch>[/<variant>]" for a manifest
	// whose index named it, empty otherwise (OCI spec §8).
	Platform string
	// The record of a hosted object (hosted spec §5.3), zero for every
	// other: its version, when it was published, its state (yanked,
	// deprecated) and the reason of its hold, empty when it has none.
	Version     string
	PublishedAt time.Time
	State       string
	Hold        string
	// StateReason is why the state was set, and Summary the record's
	// summary, compacted and HTML-escaped, "" when it has none: what a hosted pypi page shows
	// of a file besides its name and hash (Plan Q ruling Q20), so that a page
	// is rendered from the index without reading a sidecar.
	StateReason string
	Summary     string
}

// Hosted reports whether the row is a hosted repo's object, which cleanup
// never evicts (hosted spec §6.2).
func (r Row) Hosted() bool { return r.Upstream == store.HostedUpstream }

// RowFromMeta projects a sidecar onto a Row.
func RowFromMeta(m *store.Meta, lastAccess time.Time) Row {
	r := Row{
		Repo: m.Repo, Upstream: m.Upstream, Key: m.Key, Kind: string(m.Kind), Name: m.Name,
		Size: m.Size, SHA256: m.SHA256, FetchedAt: m.FetchedAt, LastAccess: lastAccess,
		Platform: m.Platform,
	}
	if rec := m.Record; rec != nil {
		r.Version, r.PublishedAt, r.State, r.StateReason = rec.Version, rec.PublishedAt.UTC(), rec.State, rec.StateReason
		if rec.Hold != nil {
			r.Hold = rec.Hold.Reason
		}
		if len(rec.Summary) > 0 {
			// As the sidecar holds it, compacted: a sidecar read back has
			// it indented and HTML-escaped (store.Meta.Encode), and the row
			// of a publish and the row of a rebuild are the same.
			var c, e bytes.Buffer
			if json.Compact(&c, rec.Summary) == nil {
				json.HTMLEscape(&e, c.Bytes())
				r.Summary = e.String()
			}
		}
	}
	return r
}

// Access is what serving an object adds to its row.
type Access struct {
	Repo, Upstream, Key string
	At                  time.Time
	Hits                int64
}

const rowColumns = "repo, upstream, key, kind, name, size, sha256, fetched_at, last_access, hits, platform, " +
	"version, published_at, state, hold, state_reason, summary"

// A refreshed object keeps its hits and the later of the two access times.
// A hosted object's record is the sidecar's, whole: a yank or a hold rewrites
// the sidecar and upserts the row again.
const upsertSQL = `
INSERT INTO objects (repo, upstream, key, kind, name, size, sha256, fetched_at, last_access, hits, platform,
  version, published_at, state, hold, state_reason, summary)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 0, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (repo, upstream, key) DO UPDATE SET
  kind = excluded.kind, name = excluded.name, size = excluded.size, sha256 = excluded.sha256,
  fetched_at = excluded.fetched_at, last_access = MAX(last_access, excluded.last_access),
  platform = excluded.platform, version = excluded.version, published_at = excluded.published_at,
  state = excluded.state, hold = excluded.hold, state_reason = excluded.state_reason, summary = excluded.summary`

// unixNanoOrZero stores a publish time as Unix nanoseconds, and the zero time
// as 0, so that a row without a record reads back with a zero PublishedAt.
// Nanoseconds, not the seconds of fetched_at: retention's keep_last ranks
// the units of a group by it (hosted spec §9.1), and a CI job publishes many
// files within one second.
func unixNanoOrZero(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixNano()
}

func scanRow(s interface{ Scan(...any) error }) (Row, error) {
	var r Row
	var fetched, accessed, published int64
	err := s.Scan(&r.Repo, &r.Upstream, &r.Key, &r.Kind, &r.Name, &r.Size, &r.SHA256, &fetched, &accessed, &r.Hits, &r.Platform,
		&r.Version, &published, &r.State, &r.Hold, &r.StateReason, &r.Summary)
	r.FetchedAt, r.LastAccess = time.Unix(fetched, 0).UTC(), time.Unix(accessed, 0).UTC()
	if published != 0 {
		r.PublishedAt = time.Unix(0, published).UTC()
	}
	return r, err
}

// queryRows runs a query that selects rowColumns.
func (ix *Index) queryRows(query string, args ...any) ([]Row, error) {
	rows, err := ix.r.Query(query, args...)
	if err != nil {
		return nil, fmt.Errorf("index: %w", err)
	}
	defer rows.Close()
	var out []Row
	for rows.Next() {
		r, err := scanRow(rows)
		if err != nil {
			return nil, fmt.Errorf("index: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Upsert records an object right after its commit.
func (ix *Index) Upsert(row Row) error { return ix.upsertAll([]Row{row}) }

// upsertAll writes the rows in one transaction.
func (ix *Index) upsertAll(rows []Row) error {
	tx, err := ix.w.Begin()
	if err != nil {
		return fmt.Errorf("index: %w", err)
	}
	defer tx.Rollback()
	stmt, err := tx.Prepare(upsertSQL)
	if err != nil {
		return fmt.Errorf("index: %w", err)
	}
	defer stmt.Close()
	for _, r := range rows {
		_, err := stmt.Exec(r.Repo, r.Upstream, r.Key, r.Kind, r.Name, r.Size, r.SHA256,
			r.FetchedAt.Unix(), r.LastAccess.Unix(), r.Platform,
			r.Version, unixNanoOrZero(r.PublishedAt), r.State, r.Hold, r.StateReason, r.Summary)
		if err != nil {
			return fmt.Errorf("index: upsert %s/%s/%s: %w", r.Repo, r.Upstream, r.Key, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("index: %w", err)
	}
	return nil
}

// Delete forgets an object. A missing row is not an error.
func (ix *Index) Delete(repo, upstream, key string) error {
	_, err := ix.w.Exec(`DELETE FROM objects WHERE repo = ? AND upstream = ? AND key = ?`, repo, upstream, key)
	if err != nil {
		return fmt.Errorf("index: delete %s/%s/%s: %w", repo, upstream, key, err)
	}
	return nil
}

// Get returns one row.
func (ix *Index) Get(repo, upstream, key string) (Row, bool, error) {
	r, err := scanRow(ix.r.QueryRow(`SELECT `+rowColumns+` FROM objects WHERE repo = ? AND upstream = ? AND key = ?`,
		repo, upstream, key))
	if errors.Is(err, sql.ErrNoRows) {
		return Row{}, false, nil
	}
	if err != nil {
		return Row{}, false, fmt.Errorf("index: %w", err)
	}
	return r, true, nil
}

// ApplyAccess adds a batch of access stamps in one transaction. Stamps of
// objects the index does not know are skipped.
func (ix *Index) ApplyAccess(batch []Access) error {
	if len(batch) == 0 {
		return nil
	}
	tx, err := ix.w.Begin()
	if err != nil {
		return fmt.Errorf("index: %w", err)
	}
	defer tx.Rollback()
	stmt, err := tx.Prepare(`UPDATE objects SET last_access = MAX(last_access, ?), hits = hits + ?
		WHERE repo = ? AND upstream = ? AND key = ?`)
	if err != nil {
		return fmt.Errorf("index: %w", err)
	}
	defer stmt.Close()
	for _, a := range batch {
		if _, err := stmt.Exec(a.At.Unix(), a.Hits, a.Repo, a.Upstream, a.Key); err != nil {
			return fmt.Errorf("index: access %s/%s/%s: %w", a.Repo, a.Upstream, a.Key, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("index: %w", err)
	}
	return nil
}

// Each calls fn for every row, ordered by repo, upstream and key. The
// callback must be quick and must not write in bulk: the cursor holds a
// read transaction open, so every write made under it stays in the WAL,
// which cannot be checkpointed until the cursor is closed. A long scan that
// writes must page by key instead — read a page, close the cursor, write,
// then read the next page from the last key. That is a requirement on the
// reconcile worker of Plan D.
func (ix *Index) Each(ctx context.Context, fn func(Row) error) error {
	rows, err := ix.r.QueryContext(ctx, `SELECT `+rowColumns+` FROM objects ORDER BY repo, upstream, key`)
	if err != nil {
		return fmt.Errorf("index: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		r, err := scanRow(rows)
		if err != nil {
			return fmt.Errorf("index: %w", err)
		}
		if err := fn(r); err != nil {
			return err
		}
	}
	return rows.Err()
}

// Reset empties the objects, pointers and tombstones tables and marks the
// index not ready, before an explicit rebuild. The statistics are kept.
//
// The flag is cleared before the rows go, and both happen in one
// transaction: the other order leaves, for the instant between the two
// statements and for ever if the process dies there, a table that is empty
// and a flag that says it describes the whole store — an index that calls
// itself complete and knows nothing. This way round the worst case is rows
// that are still there under a flag that says "rebuild me", which is what a
// rebuild fixes anyway (upserts are idempotent).
func (ix *Index) Reset() error {
	// In memory too, before anything is deleted: nothing may read this index
	// as complete once Reset has begun.
	ix.ready.Store(false)
	tx, err := ix.w.Begin()
	if err != nil {
		return fmt.Errorf("index: reset: %w", err)
	}
	defer tx.Rollback()
	if err := setComplete(tx, 0); err != nil {
		return fmt.Errorf("index: reset: %w", err)
	}
	for _, table := range []string{"objects", "pointers", "tombstones"} {
		if _, err := tx.Exec(`DELETE FROM ` + table); err != nil {
			return fmt.Errorf("index: reset: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("index: reset: %w", err)
	}
	return nil
}
