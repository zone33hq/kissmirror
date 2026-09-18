package index

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/jonhicks/kissmirror/internal/store"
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
}

// RowFromMeta projects a sidecar onto a Row.
func RowFromMeta(m *store.Meta, lastAccess time.Time) Row {
	return Row{
		Repo: m.Repo, Upstream: m.Upstream, Key: m.Key, Kind: string(m.Kind), Name: m.Name,
		Size: m.Size, SHA256: m.SHA256, FetchedAt: m.FetchedAt, LastAccess: lastAccess,
	}
}

// Access is what serving an object adds to its row.
type Access struct {
	Repo, Upstream, Key string
	At                  time.Time
	Hits                int64
}

const rowColumns = "repo, upstream, key, kind, name, size, sha256, fetched_at, last_access, hits"

// A refreshed object keeps its hits and the later of the two access times.
const upsertSQL = `
INSERT INTO objects (repo, upstream, key, kind, name, size, sha256, fetched_at, last_access, hits)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 0)
ON CONFLICT (repo, upstream, key) DO UPDATE SET
  kind = excluded.kind, name = excluded.name, size = excluded.size, sha256 = excluded.sha256,
  fetched_at = excluded.fetched_at, last_access = MAX(last_access, excluded.last_access)`

func scanRow(s interface{ Scan(...any) error }) (Row, error) {
	var r Row
	var fetched, accessed int64
	err := s.Scan(&r.Repo, &r.Upstream, &r.Key, &r.Kind, &r.Name, &r.Size, &r.SHA256, &fetched, &accessed, &r.Hits)
	r.FetchedAt, r.LastAccess = time.Unix(fetched, 0).UTC(), time.Unix(accessed, 0).UTC()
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
			r.FetchedAt.Unix(), r.LastAccess.Unix())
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

// Reset empties the objects table and marks the index not ready, before an
// explicit rebuild. The statistics are kept.
func (ix *Index) Reset() error {
	if _, err := ix.w.Exec(`DELETE FROM objects`); err != nil {
		return fmt.Errorf("index: reset: %w", err)
	}
	if err := setComplete(ix.w, 0); err != nil {
		return fmt.Errorf("index: reset: %w", err)
	}
	ix.ready.Store(false)
	return nil
}
