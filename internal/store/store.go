package store

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"
)

var (
	// ErrNotFound means the object is not cached: absent, incomplete, not
	// described by its sidecar, or not carrying its sidecar's stamp.
	ErrNotFound = errors.New("store: not found")
	// ErrNotDescribed is the half of ErrNotFound where the object is on disk
	// but does not carry its sidecar's size and modification time (the stamp
	// of spec §4.5): a backup that rounded timestamps, a copy made without
	// -a, or a crash between the sidecar rename and the object rename.
	//
	// It wraps ErrNotFound, so nothing that asks "is this cached?" changes:
	// the object is not served and is fetched again. What it buys is the one
	// caller that must not treat it as "the object is gone" — reconcile,
	// which would otherwise delete a whole restorable store. `kissmirror
	// index restamp` is what repairs it.
	ErrNotDescribed = fmt.Errorf("%w: the object does not carry its sidecar's stamp", ErrNotFound)
	// ErrUnreadable is the half of ErrNotFound where a sidecar is there but
	// cannot be decoded, or names another object. It wraps ErrNotFound, so
	// that a proxy object with such a sidecar is simply fetched again; what
	// it buys is the hosted upload, which must not take the key of an
	// original it cannot read for a free one (Plan P re-review N1).
	ErrUnreadable = fmt.Errorf("%w: the sidecar cannot be read", ErrNotFound)
	// ErrConflict means the object cannot be stored because its path is
	// both a file and a directory (spec §4.3). The caller serves it
	// without caching.
	ErrConflict = errors.New("store: the path is both a file and a directory")
	// ErrLocked means another process owns the data directory.
	ErrLocked = errors.New("store: the data directory is in use by another process")
	// ErrOrphanChanged means the file an Orphan named was written again
	// between the report and the removal, so it is no longer the orphan that
	// was reported and must be left alone.
	ErrOrphanChanged = errors.New("store: the orphan changed since it was reported")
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
//
// ModTime is what the file carried when it was reported. Reconcile paces
// itself, so minutes can pass between the report and the removal, and in
// those minutes a commit can write a live sidecar at exactly that path;
// RemoveOrphan refuses then, rather than delete somebody's object.
type Orphan struct {
	Path    string
	Reason  string
	ModTime time.Time
	// Hosted says that the file belongs to a hosted repo's _hosted slot
	// (hosted spec §11): a sidecar without its object there is data loss to
	// report, never garbage to remove, and only an object without a sidecar
	// (an upload that crashed before its answer) may go.
	Hosted bool
	// ID is the hosted object the file belongs to, set with Hosted: reconcile
	// names it in the log line of a data loss, and asks the index whether it
	// has already counted it. It is the zero ID for every other file.
	ID ID
}

// Usage is what the storage of the data directory has left. Inodes matter
// as much as bytes: a cache of many small files can run out of them while
// the free space still looks healthy. A filesystem that has no fixed inode
// count reports zero for both inode fields.
type Usage struct {
	FreeBytes, TotalBytes   uint64
	FreeInodes, TotalInodes uint64
}

// Notices is what a walk of the store saw and deliberately did nothing
// about. It is the walk's report to an operator, not a list of work.
type Notices struct {
	// Undescribed counts the pairs whose sidecar and object are both there
	// but whose object does not carry the sidecar's stamp (ErrNotDescribed).
	// Neither file is an orphan — the pair is left alone, exactly like a
	// sidecar written by a newer version — and `kissmirror index restamp`
	// repairs the whole store in one pass.
	Undescribed int
}

// Reasons of an Orphan.
const (
	ReasonUnreadable = "unreadable sidecar"
	ReasonNoObject   = "sidecar without a described object"
	ReasonNoSidecar  = "object without a sidecar"
	// ReasonNoReference is a blob of the shared tree that no sidecar
	// references (OCI spec §6.4): a crash between the blob's commit and its
	// reference's, or a reference write that failed.
	ReasonNoReference = "blob without a reference"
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
	// Stat returns the sidecar of a cached object, or ErrNotFound. With
	// ErrNotDescribed it also returns the sidecar the object does not match.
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
	// error. For a blob reference it also removes the blob when that was its
	// last reference (OCI spec §6.4); BlobReferences tells a caller that
	// needs to know which happened.
	Delete(ctx context.Context, id ID) error
	// LinkBlob writes a blob reference for bytes the store already holds, so
	// that a request "refills the reference without downloading" (OCI spec
	// §11). It returns ErrNotFound when the blob is absent or of another
	// size, and the caller then fills as for any miss. A zero m.Size is
	// "unknown": the size is then the one another reference records, or,
	// with no reference, the blob is hashed before it is linked.
	LinkBlob(ctx context.Context, id ID, m *Meta) error
	// HasBlob reports whether the shared tree holds a file for the blob of
	// that digest, referenced or not. It is a look, not a check: LinkBlob
	// still decides whether the file is the blob. The engine asks it before
	// it asks a registry to confirm a digest, so that a blob held nowhere
	// costs no request (auth spec §16, amendment C1).
	HasBlob(ctx context.Context, hex string) (bool, error)
	// BlobReferences counts the reference sidecars of a blob across every
	// repo and upstream. Zero after a Delete of a reference means that the
	// blob went with it, which is how cleanup counts only the bytes it freed.
	BlobReferences(ctx context.Context, hex string) (int, error)
	// Walk calls fn for every complete, described object.
	Walk(ctx context.Context, fn func(*Meta) error) error
	// Orphans calls fn for every orphan older than olderThan, and returns
	// what it saw and left alone.
	Orphans(ctx context.Context, olderThan time.Duration, fn func(Orphan) error) (Notices, error)
	// RemoveOrphan removes what Orphans reported, by the Path of that same
	// store. It returns ErrOrphanChanged when the file was written again
	// since the report.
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
