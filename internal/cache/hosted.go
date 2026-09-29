package cache

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/store"
)

// The primitives of hosted repos (hosted spec §6, Plan P ruling R15). The
// hosted package owns the upload pipeline; the engine keeps what must stay
// under its locks, and what formats must not reach: the package lock, the
// commit of a staged file, the delete of a hosted object, and serving one.

// ErrNotHosted is what the hosted primitives answer for an ID of a proxy
// repo's upstream: the engine's own fills commit and evict those, and nothing
// else may.
var ErrNotHosted = errors.New("cache: not a hosted object")

// packageKey names one package of one repo, the unit the package lock
// serialises.
type packageKey struct{ repo, pkg string }

// PackageLock waits for the lock of one package of a hosted repo (hosted spec
// §6.1; hosted.PackageOf names it: a raw file is its own package) and
// returns the function that releases it. It is held from the immutability
// check to the commit, so that two concurrent uploads of one name never both
// pass the check.
//
// The order is always the package lock first, then an object's lock
// (CommitStaged and DeleteHosted take that one inside): a commit holds the
// object lock only for its own rename, and taking them the other way round
// would let a commit that waits for a package deadlock against an upload of
// that package waiting for the object.
func (e *Engine) PackageLock(repo, pkg string) (unlock func()) {
	return e.pkgs.Lock(packageKey{repo, pkg})
}

// ServeStored answers a GET or a HEAD from the store, for an object that no
// upstream can bring: Range support, the sha256 as ETag, conditional requests,
// sendfile, and the access stamp that retention's keep_if_used_days reads
// (hosted spec §9.1). The result is Hit. ok is false when the object is not
// there, and nothing was written. The caller records the outcome.
func (e *Engine) ServeStored(w http.ResponseWriter, r *http.Request, id store.ID) (Outcome, bool) {
	return e.serveHeld(w, r, id, Hit, ownURL)
}

// ServeStoredTag is ServeStored for a manifest of a hosted oci repo asked
// for by tag (Plan S ruling S18): the tag moves, so the answer is no-cache,
// as a proxy repo's manifest by tag is, and keeps Docker-Content-Digest
// and its ETag, the digest, for a cache in front to revalidate it.
func (e *Engine) ServeStoredTag(w http.ResponseWriter, r *http.Request, id store.ID) (Outcome, bool) {
	return e.serveHeld(w, r, id, Hit, tagURL)
}

// CommitStaged stores a staged upload under a hosted ID and indexes it, under
// the object's lock: the commit of hosted spec §6.1, step 6. tmp comes from
// Store.TempFile and is owned by the call, closed and removed on failure like
// Store.Commit's. m must carry the record of who published it; the store
// refuses a hosted sidecar without one, and so does this, before anything is
// written.
//
// An existing object of that ID is replaced (raw's overwrite): whether that
// is allowed is the caller's check, made under the package lock.
func (e *Engine) CommitStaged(ctx context.Context, id store.ID, tmp *os.File, m *store.Meta) error {
	if !id.Hosted() {
		store.Discard(tmp)
		return fmt.Errorf("%w: %s", ErrNotHosted, id)
	}
	if m.Record == nil {
		store.Discard(tmp)
		return fmt.Errorf("cache: commit %s: a hosted object needs its record", id)
	}
	// A publish is not a use (hosted spec §9.1, Plan P final review M1):
	// the row's last access is the zero time, "never used", which only a
	// download's access stamp moves, and an overwrite keeps the one it had.
	defer e.keys.Lock(id)()
	if err := e.store.Commit(ctx, id, tmp, m); err != nil {
		return err
	}
	e.HostedIndexFailed("upsert", id, e.index.Upsert(index.RowFromMeta(m, time.Time{})))
	return nil
}

// DeleteHosted removes a hosted object and its index row, under the object's
// lock. It is the last step of an audited delete or of retention (hosted spec
// §9), which write their audit record and the tombstone first; nothing else
// removes a hosted object. A missing object is not an error, as for
// Store.Delete.
func (e *Engine) DeleteHosted(ctx context.Context, id store.ID) error {
	if !id.Hosted() {
		return fmt.Errorf("%w: %s", ErrNotHosted, id)
	}
	defer e.keys.Lock(id)()
	if err := e.store.Delete(ctx, id); err != nil {
		return err
	}
	e.HostedIndexFailed("delete", id, e.index.Delete(id.Repo, id.Upstream, id.Key))
	return nil
}

// UpdateHosted rewrites the sidecar of a hosted object and its index row,
// under the object's lock: a hold, a release, and later a yank or a
// deprecation change the record, never the bytes (hosted spec §5.2, §9.5).
// edit gets the sidecar as the store holds it and changes it in place; an
// error from it changes nothing and is returned as it is. A missing object is
// store.ErrNotFound. An object that does not carry its sidecar's stamp gets
// its record changed all the same (Plan P re-review N4): a hold must not
// wait for `index restamp`, and the sidecar keeps the stamp it had, so the
// object stays undescribed and unserved until it is repaired.
//
// The row keeps its last access: the one written is the zero time, and the
// index keeps the later of the two, so that a hold, a release or a change
// of state is never counted as a use by keep_if_used_days (hosted spec
// §9.1, Plan P final review M1).
func (e *Engine) UpdateHosted(ctx context.Context, id store.ID, edit func(m *store.Meta) error) error {
	if !id.Hosted() {
		return fmt.Errorf("%w: %s", ErrNotHosted, id)
	}
	defer e.keys.Lock(id)()
	m, err := e.store.Stat(ctx, id)
	if err != nil && !(errors.Is(err, store.ErrNotDescribed) && m != nil) {
		return err
	}
	if err := edit(m); err != nil {
		return err
	}
	if m.Record == nil {
		return fmt.Errorf("cache: update %s: a hosted object needs its record", id)
	}
	if err := e.store.PutMeta(ctx, id, m); err != nil {
		return err
	}
	e.HostedIndexFailed("upsert", id, e.index.Upsert(index.RowFromMeta(m, time.Time{})))
	return nil
}

// hostedStaleMarker is an index that can be told that a write about a
// hosted object failed (*index.Late, *index.Index).
type hostedStaleMarker interface{ MarkHostedStale() error }

var _ hostedStaleMarker = (*index.Late)(nil) // the index of a running server

// HostedIndexFailed handles the outcome of an index write about a hosted
// object: a row, a row's removal, a tombstone, a tombstone's removal. The
// write follows the sidecar or the record, which is the truth, so the
// operation stands; but the checks that refuse a publish from the index
// (the identity of a file, the state of its release: Plan Q rulings Q28,
// Q31) would pass on what it failed to say, and a unit operation would act
// on a row that is not the store's. So a failure is logged and counted,
// and the hosted part of the index marked stale (Plan Q final review I2):
// the hosted checks refuse until the hosted resync restores it, while the
// proxy side (cleanup, the disk watch, search, the proxy listings) goes on
// as before. A nil err is nothing.
func (e *Engine) HostedIndexFailed(op string, id store.ID, err error) {
	if err == nil {
		return
	}
	e.indexed(op, id, err)
	if m, ok := e.index.(hostedStaleMarker); ok {
		if merr := m.MarkHostedStale(); merr != nil {
			e.log.Error("the index could not record that its hosted part needs a resync; the hosted checks refuse until the resync runs in this process, and a restart before it would not know to run it",
				"op", op, "id", id.String(), "err", merr)
		}
	}
}

// ReindexHosted writes the index row of one hosted object as the store
// has it, under the object's lock, which every other write of the row
// takes: what the hosted resync does for each object it finds and each
// row it reads (Plan Q final review I2). A described object gets its row,
// with its last access kept (the zero time written, the later of the two
// kept, hosted spec §9.1); a key whose sidecar is gone loses its row, the
// ghost of a delete whose row removal failed. A key whose sidecar stands
// but whose object is lost, undescribed or unreadable keeps the row it
// has: reconcile and accept-missing judge those (hosted spec §11). A
// sidecar or an object the store cannot read at all (a file it may not
// open) keeps its row too, and the error wraps store.ErrUnexamined, which
// the resync counts and passes over (Plan R ruling R18). A failed index
// write is returned, not marked: the resync that called it does not clear
// the mark.
func (e *Engine) ReindexHosted(ctx context.Context, id store.ID) error {
	if !id.Hosted() {
		return fmt.Errorf("%w: %s", ErrNotHosted, id)
	}
	r, ok := e.store.(sidecarReader)
	if !ok {
		return nil
	}
	defer e.keys.Lock(id)()
	switch _, err := r.Sidecar(ctx, id); {
	case errors.Is(err, store.ErrUnreadable):
		return nil
	case errors.Is(err, store.ErrNotFound):
		return e.index.Delete(id.Repo, id.Upstream, id.Key)
	case err != nil:
		return fmt.Errorf("%w: %w", store.ErrUnexamined, err)
	}
	m, err := e.store.Stat(ctx, id)
	switch {
	case err == nil:
		return e.index.Upsert(index.RowFromMeta(m, time.Time{}))
	case errors.Is(err, store.ErrNotFound), errors.Is(err, store.ErrNotDescribed):
		return nil
	}
	return fmt.Errorf("%w: %w", store.ErrUnexamined, err)
}

// DeleteHostedIfGone removes the sidecar and the index row of a hosted
// object whose bytes are gone, and reports whether it did: what `kissmirror
// admin reconcile --accept-missing` accepts as lost (hosted spec §11). The
// look and the removal happen under the object's lock, so that a commit in
// progress is never taken for a loss (a hosted commit renames its object
// before its sidecar, Plan P ruling R24, and an overwrite's old sidecar
// stands over the new bytes until the new one lands). Bytes that are there
// are left alone, described or not, and whatever their sidecar says: the
// look is at the object's path (Plan P re-review N2), since Stat answers
// "not found" for bytes whose sidecar it cannot read.
func (e *Engine) DeleteHostedIfGone(ctx context.Context, id store.ID) (bool, error) {
	if !id.Hosted() {
		return false, fmt.Errorf("%w: %s", ErrNotHosted, id)
	}
	defer e.keys.Lock(id)()
	there, err := e.objectThere(ctx, id)
	if err != nil || there {
		return false, err
	}
	if err := e.store.Delete(ctx, id); err != nil {
		return false, err
	}
	// The object is gone whatever the index says: a row that could not be
	// removed is the hosted resync's to remove (Plan Q final review I2).
	e.HostedIndexFailed("delete", id, e.index.Delete(id.Repo, id.Upstream, id.Key))
	return true, nil
}

// DeleteHostedWithoutSidecar removes the bytes and the index row of a hosted
// object whose sidecar is gone, and reports whether it did: the last step of
// an audited delete that a crash cut short after the sidecar went (a hosted
// delete removes the sidecar first, Plan P ruling R24). Only
// hosted.Service.FinishDeleted calls it, under the key's package lock, once
// the key's tombstone has named its row's sha256 (Plan P Task 9 review I1):
// present bytes are otherwise never removed, whatever their sidecar says.
// The sidecar is looked at again under the object's lock: one that is there,
// readable or not, keeps everything. A store that cannot read a sidecar
// alone keeps everything too.
func (e *Engine) DeleteHostedWithoutSidecar(ctx context.Context, id store.ID) (bool, error) {
	if !id.Hosted() {
		return false, fmt.Errorf("%w: %s", ErrNotHosted, id)
	}
	defer e.keys.Lock(id)()
	r, ok := e.store.(sidecarReader)
	if !ok {
		return false, nil
	}
	switch _, err := r.Sidecar(ctx, id); {
	case err == nil, errors.Is(err, store.ErrUnreadable):
		return false, nil
	case errors.Is(err, store.ErrNotFound):
	default:
		return false, err
	}
	if err := e.store.Delete(ctx, id); err != nil {
		return false, err
	}
	// The object is gone whatever the index says: a row that could not be
	// removed is the hosted resync's to remove (Plan Q final review I2).
	e.HostedIndexFailed("delete", id, e.index.Delete(id.Repo, id.Upstream, id.Key))
	return true, nil
}

// RemoveHostedOrphan removes a hosted object that has no sidecar and that
// reconcile reported (o, from Store.Orphans), and reports whether it did:
// an upload that was never answered, or the bytes of a delete a crash cut
// short (Plan P final review I2). Only hosted.Service calls it, under the
// key's package lock; the object's lock is taken here, and under it the
// sidecar is looked at again: one that is there, readable or not, keeps
// the bytes, since a commit has described them in the meantime. The store
// refuses a file whose modification time is no longer o's
// (store.ErrOrphanChanged): new bytes at the old path. A store that cannot
// read a sidecar alone keeps everything.
func (e *Engine) RemoveHostedOrphan(ctx context.Context, o store.Orphan) (bool, error) {
	if !o.Hosted || !o.ID.Hosted() || o.Reason != store.ReasonNoSidecar {
		return false, fmt.Errorf("%w: %s", ErrNotHosted, o.Path)
	}
	defer e.keys.Lock(o.ID)()
	r, ok := e.store.(sidecarReader)
	if !ok {
		return false, nil
	}
	switch _, err := r.Sidecar(ctx, o.ID); {
	case err == nil, errors.Is(err, store.ErrUnreadable):
		return false, nil
	case errors.Is(err, store.ErrNotFound):
	default:
		return false, err
	}
	if err := e.store.RemoveOrphan(ctx, o); err != nil {
		return false, err
	}
	return true, nil
}

// sidecarReader is a store that can read a sidecar whether its object is
// there or not: *store.FS.
type sidecarReader interface {
	Sidecar(ctx context.Context, id store.ID) (*store.Meta, error)
}

// objectLooker is a store that can say whether an object's bytes are there
// without its sidecar: *store.FS.
type objectLooker interface {
	HasObject(ctx context.Context, id store.ID) (bool, error)
}

// objectThere reports whether the bytes of a hosted object are there. A
// store that cannot look at them alone is asked through Stat, and whatever
// it answers but plain absence counts as there: an unreadable sidecar as
// much as an undescribed object.
func (e *Engine) objectThere(ctx context.Context, id store.ID) (bool, error) {
	if l, ok := e.store.(objectLooker); ok {
		return l.HasObject(ctx, id)
	}
	switch _, err := e.store.Stat(ctx, id); {
	case err == nil, errors.Is(err, store.ErrNotDescribed), errors.Is(err, store.ErrUnreadable):
		return true, nil
	case errors.Is(err, store.ErrNotFound):
		return false, nil
	default:
		return false, err
	}
}

// LinkHosted writes the reference of a hosted OCI repo to a blob the store
// already holds and indexes it, under the object's lock (Plan S, hosted spec
// §8.4): a cross-repo mount, which copies no byte. m must carry the record
// of who mounted it and the blob's size; the store refuses bytes of another
// size (store.ErrNotFound), and a key that is not the blob's digest
// (store.ErrConflict). Whether the mount is allowed is the caller's check,
// made under the package lock; like a publish, it is not a use.
func (e *Engine) LinkHosted(ctx context.Context, id store.ID, m *store.Meta) error {
	if !id.Hosted() {
		return fmt.Errorf("%w: %s", ErrNotHosted, id)
	}
	if m.Record == nil {
		return fmt.Errorf("cache: link %s: a hosted object needs its record", id)
	}
	defer e.keys.Lock(id)()
	if err := e.store.LinkBlob(ctx, id, m); err != nil {
		return err
	}
	e.HostedIndexFailed("upsert", id, e.index.Upsert(index.RowFromMeta(m, time.Time{})))
	return nil
}
