// Package index is the disposable SQLite cache of the sidecars, plus the
// hourly statistics (spec §9). Serving a page or a file never uses it; only
// listing, search, statistics and cleanup do. It is never migrated: a table
// whose version differs is dropped and rebuilt.
package index

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// FileName is the name of the index inside the data directory.
const FileName = "index.sqlite"

const (
	// objectsVersion 2 is step 2's: the platform column of OCI spec §8 and
	// the index of blob references. A step-1 index is dropped and rebuilt
	// from the sidecars, which is what "never migrated" means here.
	//
	// objectsVersion 3 is hosted repositories' (hosted spec §5.3): the
	// version, published_at, state and hold columns of a hosted row, and
	// the least-recently-used index narrowed to proxy rows, which are the
	// only ones cleanup may evict. pointers and tombstones are the tables of
	// records/, each with its own version.
	//
	// objectsVersion 4 is hosted PyPI's (Plan Q ruling Q20): the
	// state_reason and summary columns, which a hosted page is rendered
	// from. An objects table of version 3 is dropped, and the rebuild fills
	// them from the sidecars.
	objectsVersion    = 4
	statsVersion      = 1
	pointersVersion   = 1
	tombstonesVersion = 1
	readers           = 4
	// completeName is the row of the schema table that says whether a
	// rebuild ever finished: 1 after Rebuild, 0 from the creation of the
	// objects table and from Reset. The table alone cannot say it, because
	// an interrupted rebuild leaves a table that exists and describes only
	// part of the store.
	completeName = "objects_complete"
	// reconciledName is the row of the schema table that holds the Unix time
	// of the last finished reconcile pass. The schema table is a name/integer
	// store and this is an integer about the store's own state, so it needs
	// no table of its own; it survives a restart, which is the point — an
	// instance restarted every week for updates would otherwise never
	// reconcile.
	reconciledName = "reconciled_at"
	// builtName is the row of the schema table that holds when the last
	// rebuild that finished started, in Unix nanoseconds (Plan P final
	// review I1). A hosted object without a sidecar and without a row is an
	// upload that was never answered only if it arrived after the index
	// knew the store: older bytes may be a published original whose row a
	// rebuild could not write, its sidecar being gone already. The row goes
	// with the index; a fresh index gets the time of its own first rebuild.
	builtName = "built_at"
	// walLimit caps the WAL file. SQLite never shrinks one without it, and
	// a long cursor whose callback writes can grow it without end.
	walLimit = 64 << 20
)

const createObjects = `
CREATE TABLE objects (
  repo        TEXT NOT NULL,
  upstream    TEXT NOT NULL,
  key         TEXT NOT NULL,
  kind        TEXT NOT NULL,
  name        TEXT NOT NULL DEFAULT '',
  size        INTEGER NOT NULL,
  sha256      TEXT NOT NULL,
  fetched_at  INTEGER NOT NULL,
  last_access INTEGER NOT NULL,
  hits        INTEGER NOT NULL DEFAULT 0,
  platform    TEXT NOT NULL DEFAULT '',
  version      TEXT NOT NULL DEFAULT '',
  published_at INTEGER NOT NULL DEFAULT 0, -- Unix nanoseconds
  state        TEXT NOT NULL DEFAULT '',
  hold         TEXT NOT NULL DEFAULT '',
  state_reason TEXT NOT NULL DEFAULT '',
  summary      TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (repo, upstream, key)
) WITHOUT ROWID;
CREATE INDEX objects_proxy_lru ON objects (last_access) WHERE upstream <> '_hosted';
CREATE INDEX objects_repo_lru ON objects (repo, last_access);
CREATE INDEX objects_name     ON objects (repo, name);
CREATE INDEX objects_blobs    ON objects (key) WHERE kind = 'blob';
`

// createPointers is the tags (OCI) and dist-tags (npm) of hosted repos, as
// records/ holds them (hosted spec §5.1): kind is store.RecordTags or
// store.RecordDistTags, scope the image or the package, name the tag.
const createPointers = `
CREATE TABLE pointers (
  repo   TEXT NOT NULL,
  kind   TEXT NOT NULL,
  scope  TEXT NOT NULL,
  name   TEXT NOT NULL,
  target TEXT NOT NULL,
  set_at INTEGER NOT NULL, -- Unix nanoseconds
  set_by TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (repo, kind, scope, name)
) WITHOUT ROWID;
CREATE INDEX pointers_target ON pointers (repo, kind, target);
`

// createTombstones is the deleted keys of hosted repos (hosted spec §9.3).
const createTombstones = `
CREATE TABLE tombstones (
  repo       TEXT NOT NULL,
  key        TEXT NOT NULL,
  deleted_at INTEGER NOT NULL,
  deleted_by TEXT NOT NULL DEFAULT '',
  sha256     TEXT NOT NULL,
  reason     TEXT NOT NULL,
  PRIMARY KEY (repo, key)
) WITHOUT ROWID;
`

const createStats = `
CREATE TABLE stats (
  repo                TEXT NOT NULL,
  hour                INTEGER NOT NULL,
  client_requests     INTEGER NOT NULL DEFAULT 0,
  hits                INTEGER NOT NULL DEFAULT 0,
  misses              INTEGER NOT NULL DEFAULT 0,
  stale               INTEGER NOT NULL DEFAULT 0,
  notfound            INTEGER NOT NULL DEFAULT 0,
  passthrough         INTEGER NOT NULL DEFAULT 0,
  denied              INTEGER NOT NULL DEFAULT 0,
  errors              INTEGER NOT NULL DEFAULT 0,
  upstream_requests   INTEGER NOT NULL DEFAULT 0,
  upstream_errors     INTEGER NOT NULL DEFAULT 0,
  bytes_from_cache    INTEGER NOT NULL DEFAULT 0,
  bytes_from_upstream INTEGER NOT NULL DEFAULT 0,
  bytes_fetched       INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (repo, hour)
) WITHOUT ROWID;
`

// Index wraps one SQLite database through two handles: w, a single writer
// connection (SQLite has one writer anyway), and r, a pool of readers. WAL
// lets the readers run beside the writer without blocking either way.
type Index struct {
	w, r     *sql.DB
	ready    atomic.Bool
	replaced error

	// stale counts the writes the index was told failed (MarkStale), under
	// completion, which also covers a rebuild's writing of its completion:
	// a rebuild that ran across a failed write does not mark the index
	// ready, since its walk may have passed the object before its sidecar
	// was written (Plan Q ruling Q41).
	completion sync.Mutex
	stale      uint64
}

func dsn(path string) string {
	return "file:" + escapePath(path) +
		"?_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=busy_timeout(5000)" +
		fmt.Sprintf("&_pragma=journal_size_limit(%d)", walLimit)
}

// escapePath hides from the URI of the DSN the three characters it reads
// itself: '?' and '#' end the path, and '%' starts an escape. A data
// directory is a name the user chose, so it can hold any of them.
func escapePath(path string) string {
	return strings.NewReplacer("%", "%25", "?", "%3f", "#", "%23").Replace(path)
}

// Open opens or creates the index. A file that SQLite cannot read as a
// database is a lost cache, not a failure: it is removed and a new one is
// created, and Replaced tells the caller. Every other failure (a lock held by
// another program, a full disk, a permission problem) is returned, and the
// file is left alone: a good index must not be destroyed because the moment
// was bad.
func Open(path string) (*Index, error) {
	ix, err := open(path)
	if err == nil {
		return ix, nil
	}
	if !unusable(err) {
		return nil, fmt.Errorf("index: %w", err)
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		os.Remove(path + suffix)
	}
	ix, retryErr := open(path)
	if retryErr != nil {
		return nil, fmt.Errorf("index: %w (after removing an unusable file: %v)", retryErr, err)
	}
	ix.replaced = err
	return ix, nil
}

// unusable reports whether err says that the file is not a database that
// SQLite can read: not a database at all, or a corrupt one.
func unusable(err error) bool {
	var se *sqlite.Error
	if !errors.As(err, &se) {
		return false
	}
	switch se.Code() & 0xff { // the primary result code
	case sqlite3.SQLITE_NOTADB, sqlite3.SQLITE_CORRUPT:
		return true
	}
	return false
}

// Replaced returns the error that made Open replace the file it found, or
// nil. The caller reports it: a replaced index has lost its statistics.
func (ix *Index) Replaced() error { return ix.replaced }

func open(path string) (*Index, error) {
	w, err := sql.Open("sqlite", dsn(path))
	if err != nil {
		return nil, err
	}
	w.SetMaxOpenConns(1)
	r, err := sql.Open("sqlite", dsn(path))
	if err != nil {
		w.Close()
		return nil, err
	}
	r.SetMaxOpenConns(readers)
	// Idle readers are kept: a connection that is closed and opened again
	// loses its pragmas, journal_size_limit among them.
	r.SetMaxIdleConns(readers)
	ix := &Index{w: w, r: r}
	if err := ix.init(); err != nil {
		ix.Close()
		return nil, err
	}
	return ix, nil
}

func (ix *Index) init() error {
	tx, err := ix.w.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS schema (name TEXT PRIMARY KEY, version INTEGER NOT NULL)`); err != nil {
		return err
	}
	// The three tables a rebuild fills. A table that was just created
	// describes nothing yet, and any one of them makes the whole index
	// incomplete: an empty pointers table beside a complete flag would read
	// as "no tags", an empty tombstones table as "every name is free".
	objectsKept := true
	for _, t := range []struct {
		name    string
		version int
		ddl     string
	}{
		{"objects", objectsVersion, createObjects},
		{"pointers", pointersVersion, createPointers},
		{"tombstones", tombstonesVersion, createTombstones},
	} {
		kept, err := ensureTable(tx, t.name, t.version, t.ddl)
		if err != nil {
			return err
		}
		objectsKept = objectsKept && kept
	}
	if !objectsKept {
		if err := setComplete(tx, 0); err != nil {
			return err
		}
	}
	if _, err := ensureTable(tx, "stats", statsVersion, createStats); err != nil {
		return err
	}
	var complete int
	err = tx.QueryRow(`SELECT version FROM schema WHERE name = ?`, completeName).Scan(&complete)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	// The rows of an unfinished rebuild are kept: upserts are idempotent, so
	// the next rebuild completes them. Only Ready is withheld.
	ix.ready.Store(objectsKept && complete == 1)
	return nil
}

// setComplete records whether the objects table describes the whole store.
func setComplete(e interface {
	Exec(query string, args ...any) (sql.Result, error)
}, version int) error {
	_, err := e.Exec(`INSERT INTO schema (name, version) VALUES (?, ?)
		ON CONFLICT (name) DO UPDATE SET version = excluded.version`, completeName, version)
	return err
}

// ReconciledAt returns when the last reconcile pass finished, or the zero
// time when none ever did here. It is read once per process and then kept in
// memory by the worker.
//
// The answer is in UTC, like every other time this package hands back, which
// is also what makes the zero time round-trip: a stored time.Time{}.Unix()
// reads back as a time whose IsZero is true, so the "never reconciled"
// sentinel survives a write of it.
func (ix *Index) ReconciledAt() (time.Time, error) {
	var at int64
	err := ix.r.QueryRow(`SELECT version FROM schema WHERE name = ?`, reconciledName).Scan(&at)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("index: %w", err)
	}
	return time.Unix(at, 0).UTC(), nil
}

// markIncomplete records that the objects table no longer describes the whole
// store, keeping every row: the rows are still right, there are only too few
// of them. It is what a rebuild that must be retried after an interruption
// leaves behind (Late.fill).
func (ix *Index) markIncomplete() error {
	if err := setComplete(ix.w, 0); err != nil {
		return fmt.Errorf("index: %w", err)
	}
	ix.ready.Store(false)
	return nil
}

// ErrStale is a rebuild that a failed write ran across (MarkStale): it is
// not complete, and the next one is (the rebuild worker's next pass).
var ErrStale = errors.New("index: a write failed while the index was rebuilt")

// MarkStale records that a write to the index failed, so that it no longer
// describes the store (Plan Q ruling Q41): Ready is false at once, whatever
// the database answers, and the objects table is marked incomplete in the
// database too, so that a restart rebuilds it as well. The next rebuild
// (Late.Fill, which the rebuild worker calls every minute) restores it; one
// under way when the write failed does not. The error is the database's,
// when it could not record the mark: Ready is false all the same until the
// process stops.
//
// The hosted checks that read the index to refuse a publish (the identity
// of a file, the state of its release, Plan Q rulings Q28, Q31) fail closed
// on it: they wait for Ready.
func (ix *Index) MarkStale() error {
	ix.completion.Lock()
	defer ix.completion.Unlock()
	ix.stale++
	ix.ready.Store(false)
	if err := setComplete(ix.w, 0); err != nil {
		return fmt.Errorf("index: %w", err)
	}
	return nil
}

// SetReconciledAt records when a reconcile pass finished.
func (ix *Index) SetReconciledAt(at time.Time) error {
	_, err := ix.w.Exec(`INSERT INTO schema (name, version) VALUES (?, ?)
		ON CONFLICT (name) DO UPDATE SET version = excluded.version`, reconciledName, at.Unix())
	if err != nil {
		return fmt.Errorf("index: %w", err)
	}
	return nil
}

// BuiltAt returns when the last finished rebuild started (the time Rebuild
// was given), or the zero time when no rebuild of this version ever
// finished here: reconcile then keeps every hosted object without a sidecar
// and without a row, since it cannot tell an unanswered upload from an
// original the index never knew (Plan P final review I1).
func (ix *Index) BuiltAt() (time.Time, error) {
	var at int64
	err := ix.r.QueryRow(`SELECT version FROM schema WHERE name = ?`, builtName).Scan(&at)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("index: %w", err)
	}
	return time.Unix(0, at).UTC(), nil
}

// setBuiltAt records when a rebuild that finished started.
func setBuiltAt(e interface {
	Exec(query string, args ...any) (sql.Result, error)
}, at time.Time) error {
	_, err := e.Exec(`INSERT INTO schema (name, version) VALUES (?, ?)
		ON CONFLICT (name) DO UPDATE SET version = excluded.version`, builtName, at.UnixNano())
	return err
}

// ensureTable keeps the table when it exists at the wanted version, and
// otherwise drops and recreates it. name is one of our own constants.
func ensureTable(tx *sql.Tx, name string, version int, ddl string) (kept bool, err error) {
	var have, exists int
	err = tx.QueryRow(`SELECT version FROM schema WHERE name = ?`, name).Scan(&have)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	err = tx.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, name).Scan(&exists)
	if err != nil {
		return false, err
	}
	if have == version && exists == 1 {
		return true, nil
	}
	if _, err := tx.Exec(`DROP TABLE IF EXISTS ` + name); err != nil {
		return false, err
	}
	if _, err := tx.Exec(ddl); err != nil {
		return false, err
	}
	_, err = tx.Exec(`INSERT INTO schema (name, version) VALUES (?, ?)
		ON CONFLICT (name) DO UPDATE SET version = excluded.version`, name, version)
	return false, err
}

// Ready reports whether the objects table describes the store: the table
// was kept at this version, and a rebuild has finished at least once. Both
// halves are read from the database, so an interrupted rebuild is still
// unfinished after a restart. Cleanup and the store figures wait for it;
// serving never does.
func (ix *Index) Ready() bool { return ix.ready.Load() }

// Close closes both handles.
func (ix *Index) Close() error {
	return errors.Join(ix.r.Close(), ix.w.Close())
}
