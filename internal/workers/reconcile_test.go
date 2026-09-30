package workers

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/index"
	"github.com/zone33hq/kissmirror/internal/store"
)

// stray writes a file straight into one of the store's trees, the way a
// crash or a restore leaves one behind, with the given age.
func (g *rig) stray(tree, rel, body string, age time.Duration) string {
	g.t.Helper()
	path := filepath.Join(g.dir, tree, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		g.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		g.t.Fatal(err)
	}
	when := time.Now().Add(-age)
	if err := os.Chtimes(path, when, when); err != nil {
		g.t.Fatal(err)
	}
	return path
}

func TestReconcileAddsMissingRowsAndDeletesRowsWhoseObjectIsGone(t *testing.T) {
	g := newRig(t)
	kept := g.put("tools", "up", "kept.txt", 100)
	gone := g.put("tools", "up", "gone.txt", 100)
	g.index(base)
	// An object committed while the index was not there, and a row whose
	// object a purge removed during a rebuild.
	missing := g.put("tools", "up", "missing.txt", 100)
	if err := g.fs.Delete(ctx, gone); err != nil {
		t.Fatal(err)
	}
	w := g.start()

	rep, err := w.RunReconcile(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Added != 1 || rep.Removed != 1 {
		t.Fatalf("report = %+v, want one row added and one removed", rep)
	}
	if _, ok := g.row(missing); !ok {
		t.Error("the object the index did not know is still missing from it")
	}
	if _, ok := g.row(gone); ok {
		t.Error("the row of an object that is gone is still there")
	}
	if _, ok := g.row(kept); !ok {
		t.Error("the row of a healthy object was removed")
	}
	if row, _ := g.row(missing); !row.LastAccess.Equal(base) {
		t.Errorf("last access of a row added by reconcile = %s, want now (%s)", row.LastAccess, base)
	}
	if g.eventsAbout("reconcile added 1 rows") != 1 {
		t.Errorf("one event per pass, not one per file: %+v", g.events.Recent())
	}
}

func TestReconcileRemovesOnlyOldOrphans(t *testing.T) {
	g := newRig(t)
	g.put("tools", "up", "kept.txt", 100)
	g.index(base)
	oldObject := g.stray("objects", "tools/up/old-orphan.bin", "bytes", 2*time.Hour)
	youngObject := g.stray("objects", "tools/up/young-orphan.bin", "bytes", time.Minute)
	badSidecar := g.stray("meta", "tools/up/broken.json", "{not json", 2*time.Hour)
	w := g.start()

	rep, err := w.RunReconcile(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Orphans != 2 || rep.Unreadable != 1 {
		t.Fatalf("report = %+v, want two orphans removed, one of them unreadable", rep)
	}
	for _, path := range []string{oldObject, badSidecar} {
		if _, err := os.Lstat(path); err == nil {
			t.Errorf("%s is older than the grace period and is still there", path)
		}
	}
	if _, err := os.Lstat(youngObject); err != nil {
		t.Errorf("a young orphan can be a commit in progress and must be left alone: %v", err)
	}
	if g.eventsAbout("unreadable sidecars") == 0 {
		t.Errorf("an unreadable sidecar must be announced: %+v", g.events.Recent())
	}
}

// paths returns the object and the sidecar of an id, the way the store lays
// them out.
func (g *rig) paths(id store.ID) (object, sidecar string) {
	g.t.Helper()
	return g.fs.ObjectPath(id),
		filepath.Join(g.fs.MetaRoot(), id.Repo, id.Upstream, filepath.FromSlash(id.Key)) + ".json"
}

// TestReconcileLeavesAStoreWhoseObjectsLostTheirStamp is the failure this
// pass must never have: a data directory restored by a backup tool that
// rounds modification times to the second. Every object is then present and
// undescribed. Reading that as "sidecars without objects" and "objects
// without sidecars" would delete the whole cache in one pass — the exact
// store `kissmirror index restamp` exists to repair.
func TestReconcileLeavesAStoreWhoseObjectsLostTheirStamp(t *testing.T) {
	g := newRig(t)
	id := g.put("tools", "up", "restored.tar.gz", 100)
	g.index(base)
	object, sidecar := g.paths(id)
	// What tar's default format leaves behind: the nanoseconds are gone, and
	// both files are old enough that the grace period does not protect them.
	old := time.Now().Add(-2 * time.Hour).Truncate(time.Second)
	for _, path := range []string{object, sidecar} {
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
	w := g.start()

	rep, err := w.RunReconcile(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Orphans != 0 || rep.Removed != 0 {
		t.Fatalf("report = %+v: a restamped store must lose nothing", rep)
	}
	if rep.Undescribed != 1 {
		t.Errorf("Undescribed = %d, want 1", rep.Undescribed)
	}
	for _, path := range []string{object, sidecar} {
		if _, err := os.Lstat(path); err != nil {
			t.Errorf("%s was deleted: %v", path, err)
		}
	}
	if _, ok := g.row(id); !ok {
		t.Error("the row of an object that is on disk was removed")
	}
	if n := g.eventsAbout("run kissmirror index restamp"); n != 1 {
		t.Errorf("%d events naming the repair, want exactly one per pass: %+v", n, g.events.Recent())
	}
}

// changedOrphans reports an orphan whose file has been written again since,
// which is what happens when a commit lands on that path while reconcile is
// pacing its way through the list.
type changedOrphans struct {
	store.Store
	path string
}

func (s changedOrphans) Orphans(ctx context.Context, olderThan time.Duration, fn func(store.Orphan) error) (store.Notices, error) {
	return store.Notices{}, fn(store.Orphan{Path: s.path, Reason: store.ReasonNoSidecar, ModTime: time.Unix(1, 0)})
}

func TestReconcileLeavesAnOrphanThatChangedSinceItWasReported(t *testing.T) {
	g := newRig(t)
	g.index(base)
	path := g.stray("objects", "tools/up/reborn.bin", "a live object now", 2*time.Hour)
	g.deps.Store = changedOrphans{Store: g.st, path: path}
	w := g.start()

	rep, err := w.RunReconcile(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Skipped != 1 || rep.Orphans != 0 {
		t.Fatalf("report = %+v, want the orphan left alone", rep)
	}
	if _, err := os.Lstat(path); err != nil {
		t.Errorf("the file was removed although it had changed: %v", err)
	}
}

// unreadableStore is a store whose orphan walk cannot examine everything,
// which is what a directory the process may not read looks like.
type unreadableStore struct {
	store.Store
}

func (s unreadableStore) Orphans(ctx context.Context, olderThan time.Duration, fn func(store.Orphan) error) (store.Notices, error) {
	return store.Notices{}, errors.New("store: orphans: 3 entries could not be examined")
}

func TestReconcileAnnouncesAStoreItCannotRead(t *testing.T) {
	g := newRig(t)
	g.index(base)
	g.deps.Store = unreadableStore{Store: g.st}
	w := g.start()

	rep, err := w.RunReconcile(ctx)
	if err != nil {
		t.Fatalf("a store that cannot be examined everywhere must not stop the pass: %v", err)
	}
	if rep.Errors != 1 {
		t.Fatalf("report = %+v", rep)
	}
	if g.eventsAbout("could not examine part of the store") == 0 {
		t.Errorf("the operator must hear about it: %+v", g.events.Recent())
	}
}

func TestReconcilePacesItsWalks(t *testing.T) {
	g := newRig(t)
	defer func(n int) { paceEvery = n }(paceEvery)
	paceEvery = 2
	for _, key := range []string{"a", "b", "c", "d", "e"} {
		g.put("tools", "up", key+".txt", 10)
	}
	g.index(base)
	w := g.start()

	if _, err := w.RunReconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if g.clock.pauses() == 0 {
		t.Error("a weekly walk of a large store must pause for the machine it runs on")
	}
}

func TestReconcileWaitsForTheIndex(t *testing.T) {
	g := newRig(t)
	g.put("tools", "up", "a.txt", 100)
	w := g.start()
	if _, err := w.RunReconcile(ctx); !errors.Is(err, ErrIndexNotReady) {
		t.Fatalf("RunReconcile = %v, want ErrIndexNotReady: a rebuild is what fills an empty index", err)
	}
}

func TestReconcilePagesTheIndexInsteadOfHoldingACursor(t *testing.T) {
	g := newRig(t)
	defer func(n int) { reconcileBatch = n }(reconcileBatch)
	reconcileBatch = 2
	var ids []store.ID
	for _, key := range []string{"a", "b", "c", "d", "e"} {
		ids = append(ids, g.put("tools", "up", key+".txt", 10))
	}
	g.index(base)
	for _, id := range ids[:3] {
		if err := g.fs.Delete(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	w := g.start()

	rep, err := w.RunReconcile(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Removed != 3 || rep.Scanned < 5 {
		t.Fatalf("report = %+v: every page must be visited", rep)
	}
	if g.rows() != 2 {
		t.Errorf("the index holds %d rows, want 2", g.rows())
	}
}

// failingPage is an index whose paging fails, which is how a pass breaks in
// the middle: a busy SQLite, a store half-unreadable.
type failingPage struct {
	Index
	fail atomic.Bool
}

func (f *failingPage) Page(after index.Row, limit int) ([]index.Row, error) {
	if f.fail.Load() {
		return nil, errors.New("test: the index is busy")
	}
	return f.Index.Page(after, limit)
}

// The date is recorded by the pass, not by the loop: a reconcile an operator
// asked for through the admin API is the same walk, so it defers the weekly
// one instead of leaving the store walked twice in an hour.
func TestAReconcileTriggeredByHandRecordsTheDate(t *testing.T) {
	g := newRig(t)
	g.index(base)
	w := g.start()

	if _, err := w.RunReconcile(ctx); err != nil {
		t.Fatal(err)
	}
	at, err := g.ix.ReconciledAt()
	if err != nil {
		t.Fatal(err)
	}
	if want := g.clock.Now(); !at.Equal(want) {
		t.Fatalf("ReconciledAt = %s, want %s", at, want)
	}

	// The loop now finds the week not up, however long the process has been
	// running.
	g.clock.advance(firstReconcileDelay)
	w.reconcilePass(ctx)
	if again, _ := g.ix.ReconciledAt(); !again.Equal(at) {
		t.Errorf("ReconciledAt = %s, want the pass by hand to have deferred the weekly one (%s)", again, at)
	}
}

// A pass that failed half way must not mark the week done: the store would go
// unreconciled for another seven days over one busy minute.
func TestAFailedReconcileDoesNotMarkTheWeekDone(t *testing.T) {
	g := newRig(t)
	g.put("tools", "up", "a.txt", 100)
	g.index(base)
	failing := &failingPage{Index: g.ix}
	g.deps.Index = failing
	w := g.start()

	failing.fail.Store(true)
	g.clock.advance(firstReconcileDelay)
	w.reconcilePass(ctx)
	if at, err := g.ix.ReconciledAt(); err != nil || !at.IsZero() {
		t.Fatalf("ReconciledAt = %s, %v: a pass that failed recorded nothing", at, err)
	}

	// The next tick tries again, and this one finishes.
	failing.fail.Store(false)
	w.reconcilePass(ctx)
	if at, _ := g.ix.ReconciledAt(); !at.Equal(g.clock.Now()) {
		t.Errorf("ReconciledAt = %s, want %s: the retry must record the pass", at, g.clock.Now())
	}
}

// putBlob commits a blob reference through the store, the way a fill does
// (OCI spec §6.1), and returns its id and the digest.
func (g *rig) putBlob(repo, upstream, body string) (store.ID, string) {
	g.t.Helper()
	sum := sha256.Sum256([]byte(body))
	digest := hex.EncodeToString(sum[:])
	id := store.ID{Repo: repo, Upstream: upstream, Key: "blobs/sha256/" + digest}
	tmp, err := g.fs.TempFile()
	if err != nil {
		g.t.Fatal(err)
	}
	if _, err := tmp.WriteString(body); err != nil {
		g.t.Fatal(err)
	}
	m := &store.Meta{
		Kind: store.KindBlob, Name: "library/nginx", URL: "https://upstream.invalid/v2/library/nginx/blobs/sha256:" + digest,
		Size: int64(len(body)), SHA256: digest, ContentType: "application/octet-stream",
		FetchedAt: g.clock.Now(), CheckedAt: g.clock.Now(),
	}
	if err := g.fs.Commit(ctx, id, tmp, m); err != nil {
		g.t.Fatal(err)
	}
	return id, digest
}

// The first rule of OCI spec §6.4: a blob that no sidecar references is
// removed once it is older than an hour. A younger one can be a commit
// between its blob and its reference, here or on a shared store.
func TestReconcileRemovesAnOrphanBlobOnlyAfterTheGrace(t *testing.T) {
	g := newRig(t)
	g.index(base)
	sum := func(body string) string {
		s := sha256.Sum256([]byte(body))
		return hex.EncodeToString(s[:])
	}
	old := g.stray("blobs", "sha256/"+sum("an old orphan"), "an old orphan", 2*time.Hour)
	young := g.stray("blobs", "sha256/"+sum("a commit in progress"), "a commit in progress", time.Minute)
	w := g.start()

	rep, err := w.RunReconcile(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Orphans != 1 {
		t.Fatalf("report = %+v, want the one old blob removed", rep)
	}
	if _, err := os.Lstat(old); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("an orphan blob older than an hour is still there: %v", err)
	}
	if _, err := os.Lstat(young); err != nil {
		t.Errorf("a young orphan blob can be a commit in progress and must stay: %v", err)
	}
}

// The second rule of OCI spec §6.4: a reference whose blob is gone is removed
// with its row, so that the next request fills it again and the dedup figures
// stop counting bytes that are not there.
func TestReconcileRemovesAReferenceWhoseBlobIsGone(t *testing.T) {
	g := newRig(t)
	kept, _ := g.putBlob("tools", "up", "a layer that is still there")
	dangling, digest := g.putBlob("tools", "mirror", "a layer whose blob went")
	g.index(base)
	if err := os.Remove(g.fs.BlobPath(digest)); err != nil {
		t.Fatal(err)
	}
	_, sidecar := g.paths(dangling)
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(sidecar, old, old); err != nil {
		t.Fatal(err)
	}
	w := g.start()

	rep, err := w.RunReconcile(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Removed != 1 || rep.Orphans != 1 {
		t.Fatalf("report = %+v, want the row and the sidecar of the reference removed", rep)
	}
	if _, ok := g.row(dangling); ok {
		t.Error("the row of a reference without its blob is still there")
	}
	if _, err := os.Lstat(sidecar); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the reference sidecar is still there: %v", err)
	}
	if _, ok := g.row(kept); !ok || !g.has(kept) {
		t.Error("a healthy reference was touched")
	}
}

// A blob whose bytes were damaged (another size than its references say) is
// not a restamp case: it is not cached, its references go in one pass, and
// the blob follows them in the same pass, since it is then referenced by
// nothing.
func TestReconcileClearsADamagedBlobAndItsReferences(t *testing.T) {
	g := newRig(t)
	first, digest := g.putBlob("tools", "up", "a layer that will be truncated")
	second, _ := g.putBlob("tools", "mirror", "a layer that will be truncated")
	g.index(base)
	blob := g.fs.BlobPath(digest)
	if err := os.Truncate(blob, 4); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * time.Hour)
	for _, id := range []store.ID{first, second} {
		_, sidecar := g.paths(id)
		if err := os.Chtimes(sidecar, old, old); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chtimes(blob, old, old); err != nil {
		t.Fatal(err)
	}
	w := g.start()

	rep, err := w.RunReconcile(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Removed != 2 || rep.Orphans != 3 || rep.Undescribed != 0 {
		t.Fatalf("report = %+v, want two rows and three files (two references, one blob) removed", rep)
	}
	if _, err := os.Lstat(blob); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the damaged blob is still there: %v", err)
	}
	if g.rows() != 0 {
		t.Errorf("%d rows are left", g.rows())
	}
}

// One reconcile pass at a time (review M5): while one runs, another is
// refused at once with ErrReconcileRunning, and the weekly tick skips.
func TestReconcileOnePassAtATime(t *testing.T) {
	g := newRig(t)
	g.index(base)
	w := g.start()
	w.reconcileSem <- struct{}{} // a pass is running
	done := make(chan error, 1)
	go func() {
		_, err := w.RunReconcile(ctx)
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, ErrReconcileRunning) {
			t.Errorf("a second pass: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the second pass waited for the first")
	}
	<-w.reconcileSem
	if _, err := w.RunReconcile(ctx); err != nil {
		t.Fatal(err)
	}
}
