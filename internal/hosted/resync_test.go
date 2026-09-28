package hosted

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/store"
)

// The hosted resync restores the hosted rows and tombstones from the store
// (Plan Q final review I2): a row whose write failed comes back, a ghost row
// whose removal failed goes, a row keeps its last access and its hits, a
// tombstone row comes back or goes as records/ says, and the mark is
// cleared, in the database too.
func TestResyncRestoresTheHostedIndex(t *testing.T) {
	g := newRig(t)
	g.mustPublish("a", "a")
	g.mustPublish("b", "b")
	g.mustPublish("ghost", "ghost")
	g.mustPublish("gone", "gone")
	if err := g.svc.Delete(ctx, ci, g.repo, "gone", store.TombstoneDelete); err != nil {
		t.Fatal(err)
	}
	// What the failed writes left: a row that was never written, a row
	// that was never removed, a tombstone row that was never written and
	// one that was never removed.
	if err := g.ix.Delete("tools", store.HostedUpstream, "a"); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"objects/tools/_hosted/ghost", "meta/tools/_hosted/ghost.json"} {
		if err := os.Remove(filepath.Join(g.st.Root(), filepath.FromSlash(p))); err != nil {
			t.Fatal(err)
		}
	}
	if err := g.ix.DeleteTombstone("tools", "gone"); err != nil {
		t.Fatal(err)
	}
	if err := g.ix.PutTombstone(index.Tombstone{Repo: "tools", Key: "free", DeletedAt: g.clock.now(), SHA256: sum("free"), Reason: store.TombstoneDelete}); err != nil {
		t.Fatal(err)
	}
	used := g.clock.now().Add(time.Hour).Truncate(time.Second)
	if err := g.ix.ApplyAccess([]index.Access{{Repo: "tools", Upstream: store.HostedUpstream, Key: "b", At: used, Hits: 2}}); err != nil {
		t.Fatal(err)
	}
	if err := g.ix.MarkHostedStale(); err != nil {
		t.Fatal(err)
	}
	if _, err := g.svc.List("tools", "", 0); !errors.Is(err, ErrIndexNotReady) {
		t.Fatalf("a listing while stale: %v", err)
	}
	before := g.svc.Generation("tools", "")

	if cleared, err := g.svc.Resync(ctx); !cleared || err != nil {
		t.Fatalf("resync: cleared %v, %v", cleared, err)
	}
	if g.ix.HostedStale() {
		t.Fatal("still stale after the resync")
	}
	rows, err := g.svc.List("tools", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, r := range rows {
		keys = append(keys, r.Key)
		if r.Key == "b" && (!r.LastAccess.Equal(used) || r.Hits != 2) {
			t.Errorf("b: last access %v, hits %d; want %v, 2", r.LastAccess, r.Hits, used)
		}
		if r.Key == "a" && !r.LastAccess.IsZero() {
			t.Errorf("a: last access %v; a restored row is never used, as a published one", r.LastAccess)
		}
	}
	if len(keys) != 2 || keys[0] != "a" || keys[1] != "b" {
		t.Errorf("rows %v; want [a b]", keys)
	}
	if _, ok, _ := g.ix.GetTombstone("tools", "gone"); !ok {
		t.Error("the tombstone row of gone did not come back")
	}
	if _, ok, _ := g.ix.GetTombstone("tools", "free"); ok {
		t.Error("the tombstone row of a key with no record is still there")
	}
	if g.svc.Generation("tools", "") == before {
		t.Error("the pages' generation did not move")
	}
	// Not stale: nothing to do.
	if cleared, err := g.svc.Resync(ctx); cleared || err != nil {
		t.Errorf("a second resync: cleared %v, %v", cleared, err)
	}
}

// A hosted write that fails while the resync walks the store leaves the
// mark (Plan Q final review I2): the walk may have passed its object. The
// next resync clears it.
func TestResyncAcrossAFailedWriteLeavesTheMark(t *testing.T) {
	g := newRig(t)
	g.mustPublish("a", "a")
	if err := g.ix.MarkHostedStale(); err != nil {
		t.Fatal(err)
	}
	g.st.mu.Lock()
	g.st.walkHook = func() {
		if err := g.ix.MarkHostedStale(); err != nil {
			t.Error(err)
		}
	}
	g.st.mu.Unlock()
	if cleared, err := g.svc.Resync(ctx); cleared || err != nil || !g.ix.HostedStale() {
		t.Fatalf("a resync across a mark: cleared %v, %v, stale %v", cleared, err, g.ix.HostedStale())
	}
	g.st.mu.Lock()
	g.st.walkHook = nil
	g.st.mu.Unlock()
	if cleared, err := g.svc.Resync(ctx); !cleared || err != nil || g.ix.HostedStale() {
		t.Fatalf("the next resync: cleared %v, %v, stale %v", cleared, err, g.ix.HostedStale())
	}
}

// While the hosted part of the index is stale, everything that reads the
// hosted rows or tombstones to decide answers ErrIndexNotReady (Plan Q
// final review I2): the same-file check and inheritance of a pypi upload,
// the pages, the listings, the unit operations and retention. The index
// stays ready for the rest.
func TestHostedChecksWaitForTheResync(t *testing.T) {
	g := pypiRig(t, func(r *config.Repo) { r.Retention = []config.RetentionRule{{KeepDays: 1}} })
	g.mustPublishPyPI("demo", "demo-1.0.tar.gz", "1.0")
	if err := g.ix.MarkHostedStale(); err != nil {
		t.Fatal(err)
	}
	if !g.ix.Ready() || g.svc.IndexReady() {
		t.Fatalf("ready %v, hosted ready %v; want true, false", g.ix.Ready(), g.svc.IndexReady())
	}
	u := g.pypiUpload("demo", "demo-1.0.0-py3-none-any.whl", "1.0.0", "a wheel")
	u.SameFile = func(string) bool { return false }
	if _, err := g.svc.Publish(ctx, u); !errors.Is(err, ErrIndexNotReady) {
		t.Errorf("publish: %v", err)
	}
	if _, err := g.svc.Rows(ctx, "tools", "demo"); !errors.Is(err, ErrIndexNotReady) {
		t.Errorf("rows: %v", err)
	}
	if _, err := g.svc.List("tools", "", 0); !errors.Is(err, ErrIndexNotReady) {
		t.Errorf("list: %v", err)
	}
	if err := g.svc.Yank(ctx, admin, g.repo, "demo==1.0", "broken"); !errors.Is(err, ErrIndexNotReady) {
		t.Errorf("yank: %v", err)
	}
	if err := g.svc.Hold(ctx, admin, g.repo, "demo==1.0", "legal"); !errors.Is(err, ErrIndexNotReady) {
		t.Errorf("hold: %v", err)
	}
	if _, err := g.svc.DeleteUnit(ctx, admin, g.repo, "demo==1.0"); !errors.Is(err, ErrIndexNotReady) {
		t.Errorf("delete unit: %v", err)
	}
	if _, err := g.svc.Run(ctx, system, g.repo, true); !errors.Is(err, ErrIndexNotReady) {
		t.Errorf("retention: %v", err)
	}
	if _, ok := g.held("files/demo/demo-1.0.tar.gz"); !ok {
		t.Error("the file went while the index was stale")
	}
}

// tombstoneFailingIndex fails every removal of a tombstone row.
type tombstoneFailingIndex struct{ *index.Index }

func (tombstoneFailingIndex) DeleteTombstone(repo, key string) error {
	return errors.New("index: disk I/O error")
}

// A tombstone row that could not be removed, by a publish over the
// tombstone or by `tombstone rm`, marks the hosted part stale like every
// other failed hosted write (Plan Q final review I2): the key is free, and
// the row left behind would refuse it until the resync removes it.
func TestAFailedTombstoneRemovalMarksTheHostedIndexStale(t *testing.T) {
	for _, viaPublish := range []bool{true, false} {
		g := newRig(t, func(r *config.Repo) { r.Overwrite = viaPublish })
		g.mustPublish("a", "a")
		if err := g.svc.Delete(ctx, ci, g.repo, "a", store.TombstoneDelete); err != nil {
			t.Fatal(err)
		}
		svc, err := New(Deps{Config: g.cfg, Store: g.st, Index: tombstoneFailingIndex{g.ix}, Engine: g.eng, Audit: g.audit, Now: g.clock.now})
		if err != nil {
			t.Fatal(err)
		}
		if viaPublish {
			_, err = svc.Publish(ctx, g.upload("a", "again"))
		} else {
			err = svc.RemoveTombstone(ctx, admin, g.repo, "a")
		}
		if err != nil {
			t.Fatalf("via publish %v: %v", viaPublish, err)
		}
		if !g.ix.HostedStale() {
			t.Errorf("via publish %v: not stale after a failed tombstone removal", viaPublish)
		}
		if cleared, err := g.svc.Resync(ctx); !cleared || err != nil {
			t.Fatalf("resync: %v, %v", cleared, err)
		}
		if _, ok, _ := g.ix.GetTombstone("tools", "a"); ok {
			t.Errorf("via publish %v: the resync left the tombstone row", viaPublish)
		}
	}
}

// An upload whose checks read the index is refused before its body is read
// while the index cannot answer them (Plan Q final review M8): audited and
// counted as refused, as it is under the lock, and not a byte staged.
func TestAnUploadThatNeedsTheIndexIsRefusedBeforeItsBody(t *testing.T) {
	for _, stale := range []bool{true, false} {
		g := pypiRig(t)
		ix := Index(g.ix)
		if stale {
			if err := g.ix.MarkHostedStale(); err != nil {
				t.Fatal(err)
			}
		} else {
			ix = notReady{g.ix}
		}
		svc, err := New(Deps{Config: g.cfg, Store: g.st, Index: ix, Engine: g.eng, Audit: g.audit, Now: g.clock.now})
		if err != nil {
			t.Fatal(err)
		}
		u := g.pypiUpload("demo", "demo-1.0.tar.gz", "1.0", "")
		u.Body, u.Length = failingReader{t}, 100
		if _, err := svc.Publish(ctx, u); !errors.Is(err, ErrIndexNotReady) {
			t.Fatalf("stale %v: %v", stale, err)
		}
		calls := g.audit.recorded()
		if len(calls) != 1 || calls[0].result != "refused" || calls[0].detail["reason"] != "index not ready" {
			t.Errorf("stale %v: audit %+v", stale, calls)
		}
		if n := svc.uploads.Value("tools", resultRefused); n != 1 {
			t.Errorf("stale %v: counted %d refused", stale, n)
		}
		if !g.tmpIsEmpty() {
			t.Errorf("stale %v: something was staged", stale)
		}
	}
}
