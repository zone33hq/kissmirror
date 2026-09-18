package store

import (
	"context"
	"errors"
	"io"
	"os"
	"time"
)

var (
	// ErrNotFound means the object is not cached: absent, incomplete, not
	// described by its sidecar, or not carrying its sidecar's stamp.
	ErrNotFound = errors.New("store: not found")
	// ErrConflict means the object cannot be stored because its path is
	// both a file and a directory (spec §4.3). The caller serves it
	// without caching.
	ErrConflict = errors.New("store: the path is both a file and a directory")
	// ErrLocked means another process owns the data directory.
	ErrLocked = errors.New("store: the data directory is in use by another process")
)

// OrphanGrace is how old an orphan must be before reconcile removes it
// (spec §9.3): a younger one can be a commit in progress.
const OrphanGrace = time.Hour

// Object is the bytes of a cached object. For the filesystem backend its
// dynamic type is *os.File, which lets http.ServeContent use sendfile; do
// not wrap it.
type Object interface {
	io.ReadSeekCloser
}

// Orphan is a file of the store that does not belong to a complete,
// described object. Path is opaque to callers: it is the backend's own name
// for the file, and only RemoveOrphan of the same store understands it.
type Orphan struct {
	Path   string
	Reason string
}

// Usage is what the storage of the data directory has left. Inodes matter
// as much as bytes: a cache of many small files can run out of them while
// the free space still looks healthy. A filesystem that has no fixed inode
// count reports zero for both inode fields.
type Usage struct {
	FreeBytes, TotalBytes   uint64
	FreeInodes, TotalInodes uint64
}

// Reasons of an Orphan.
const (
	ReasonUnreadable = "unreadable sidecar"
	ReasonNoObject   = "sidecar without a described object"
	ReasonNoSidecar  = "object without a sidecar"
)

// Store is where cached objects live. Downloads in progress always live on
// local disk, whatever the backend: TempFile returns a local file, and
// Commit takes ownership of it.
//
// The store orders its renames into the trees against the pruning of empty
// directories, and nothing else: two operations on the same ID are the
// caller's business, and the caller serializes them.
type Store interface {
	// Open returns the object and its sidecar, or ErrNotFound.
	Open(ctx context.Context, id ID) (Object, *Meta, error)
	// Stat returns the sidecar of a cached object, or ErrNotFound.
	Stat(ctx context.Context, id ID) (*Meta, error)
	// TempFile creates a local file for a download in progress. The caller
	// then calls Commit or Discard.
	TempFile() (*os.File, error)
	// Commit stores the finished temporary file under id and describes it
	// with m. It closes tmp, and removes it on failure. It fills the
	// identifier fields of m and may adjust m.FetchedAt to what the backend
	// kept. It returns ErrConflict for a path that cannot be stored.
	Commit(ctx context.Context, id ID, tmp *os.File, m *Meta) error
	// PutMeta rewrites the sidecar of a cached object, to bump CheckedAt.
	// The caller must not change FetchedAt.
	PutMeta(ctx context.Context, id ID, m *Meta) error
	// Delete removes an object and its sidecar. A missing object is not an
	// error.
	Delete(ctx context.Context, id ID) error
	// Walk calls fn for every complete, described object.
	Walk(ctx context.Context, fn func(*Meta) error) error
	// Orphans calls fn for every orphan older than olderThan.
	Orphans(ctx context.Context, olderThan time.Duration, fn func(Orphan) error) error
	// RemoveOrphan removes what Orphans reported, by the Path of that same
	// store.
	RemoveOrphan(ctx context.Context, o Orphan) error
	// DiskUsage returns what the underlying storage has left.
	DiskUsage(ctx context.Context) (Usage, error)
	Close() error
}

// Discard closes and removes a temporary file that will not be committed.
func Discard(tmp *os.File) {
	tmp.Close()
	os.Remove(tmp.Name())
}
