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
	// hostedStaleName is the row of the schema table that says whether a
	// write about a hosted object failed since the last hosted resync
	// finished: 1 while it is owed, absent or 0 otherwise (Plan Q final
	// review I2). It survives a restart, so that the resync the process
	// owed is run by the next one.
	hostedStaleName = "hosted_stale"
	// runningName is the row of the schema table that says a serving
	// process has the index open: 1 from MarkRunning to MarkStopped (Plan S
	// lane E). A process killed between a hosted object's commit and its
	// row's write leaves it at 1, and the next one learns that the hosted
	// part of the index may lack a row or keep one too many.
	runningName = "running"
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

	// hostedStale says that a write about a hosted object failed, so that
	// the hosted part of the index no longer describes the store (Plan Q
	// final review I2): the hosted checks refuse while it is set, and the
	// hosted resync clears it. It is kept in the schema table too
	// (hostedStaleName), so that a restart resyncs. hostedMarks counts the
	// marks, under completion: a resync that a mark ran across does not
	// clear the flag, since its walk may have passed the object.
	completion  sync.Mutex
	hostedMarks uint64
	hostedStale atomic.Bool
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
	var complete, hostedStale int
	err = tx.QueryRow(`SELECT version FROM schema WHERE name = ?`, completeName).Scan(&complete)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	err = tx.QueryRow(`SELECT version FROM schema WHERE name = ?`, hostedStaleName).Scan(&hostedStale)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	// The rows of an unfinished rebuild are kept: upserts are idempotent, so
	// the next rebuild completes them. Only Ready is withheld.
	ix.ready.Store(objectsKept && complete == 1)
	ix.hostedStale.Store(hostedStale == 1)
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

// MarkHostedStale records that a write to the index about a hosted object
// failed (a row, a row's removal, a tombstone), so that the hosted part of
// the index no longer describes the store (Plan Q final review I2, which
// replaces ruling Q41's instance-wide mark). HostedStale is true at once,
// whatever the database answers, and the mark is kept in the database too,
// so that a restart resyncs as well. The hosted resync
// (hosted.Service.Resync, which the rebuild worker runs every minute while
// the mark stands) clears it; one under way when the write failed does
// not. Ready is not affected: cleanup, the disk watch, search and the proxy
// listings read the proxy rows, which the failed write did not touch.
//
// The error is the database's, when it could not record the mark: the
// mark holds in memory all the same, until a resync clears it or the
// process stops, and a restart before the resync does not know it is owed.
func (ix *Index) MarkHostedStale() error {
	ix.completion.Lock()
	defer ix.completion.Unlock()
	ix.hostedMarks++
	ix.hostedStale.Store(true)
	if err := setSchema(ix.w, hostedStaleName, 1); err != nil {
		return fmt.Errorf("index: %w", err)
	}
	return nil
}

// HostedStale reports whether a hosted write failed since the last hosted
// resync finished (MarkHostedStale): the checks that read the hosted rows
// and tombstones to refuse a publish or to act on a unit wait for it to be
// false (hosted spec §15, Plan Q final review I2).
func (ix *Index) HostedStale() bool { return ix.hostedStale.Load() }

// HostedStaleMarks is the number of MarkHostedStale calls so far, which a
// hosted resync reads before it walks the store and hands back to
// ClearHostedStale once it is done.
func (ix *Index) HostedStaleMarks() uint64 {
	ix.completion.Lock()
	defer ix.completion.Unlock()
	return ix.hostedMarks
}

// ClearHostedStale clears the hosted mark after a hosted resync that read
// HostedStaleMarks as marks before its walk, and reports whether it did: a
// mark made since (a write that failed while the resync ran, whose object
// its walk may have passed) keeps it, for the next resync. The mark is
// cleared in the database first; when that fails it stands in memory too,
// and the error is returned.
func (ix *Index) ClearHostedStale(marks uint64) (bool, error) {
	ix.completion.Lock()
	defer ix.completion.Unlock()
	if ix.hostedMarks != marks {
		return false, nil
	}
	if err := setSchema(ix.w, hostedStaleName, 0); err != nil {
		return false, fmt.Errorf("index: %w", err)
	}
	ix.hostedStale.Store(false)
	return true, nil
}

// MarkRunning records that a serving process has the index open, and
// reports whether the process before it had it open and never said it
// stopped (MarkStopped): it was killed, or its machine went down (Plan S
// lane E). A hosted object is committed, then its row is written, and a
// hosted delete removes the object, then its row: a kill in between leaves
// the index without the row of a published object, or with the row of one
// gone, which nothing marks stale. The caller marks the hosted part stale
// then, so that the hosted resync repairs it before anything reads it:
// without it, the blob collection of a hosted oci repo, which marks from
// the manifests' rows, would take the layers of a manifest whose row the
// kill lost. Tools that open the index of a stopped instance (the crash
// suite, index restamp) call neither.
func (ix *Index) MarkRunning() (killed bool, err error) {
	var running int
	err = ix.w.QueryRow(`SELECT version FROM schema WHERE name = ?`, runningName).Scan(&running)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, fmt.Errorf("index: %w", err)
	}
	if err := setSchema(ix.w, runningName, 1); err != nil {
		return running == 1, fmt.Errorf("index: %w", err)
	}
	return running == 1, nil
}

// MarkStopped records that the serving process that had the index open
// stops: the next one opens it clean (MarkRunning).
func (ix *Index) MarkStopped() error {
	if err := setSchema(ix.w, runningName, 0); err != nil {
		return fmt.Errorf("index: %w", err)
	}
	return nil
}

// setSchema writes one integer row of the schema table.
func setSchema(e interface {
	Exec(query string, args ...any) (sql.Result, error)
}, name string, version int64) error {
	_, err := e.Exec(`INSERT INTO schema (name, version) VALUES (?, ?)
		ON CONFLICT (name) DO UPDATE SET version = excluded.version`, name, version)
	return err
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
