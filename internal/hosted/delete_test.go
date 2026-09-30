package hosted

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/audit"
	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/index"
	"github.com/zone33hq/kissmirror/internal/store"
)

func TestDeleteLeavesATombstoneAndAnAuditRecord(t *testing.T) {
	g := newRig(t)
	g.mustPublish("dir/a.txt", "gone soon")
	g.clock.advance(time.Hour)
	if err := g.svc.Delete(ctx, ci, g.repo, "dir/a.txt", store.TombstoneDelete); err != nil {
		t.Fatal(err)
	}
	if _, held := g.held("dir/a.txt"); held {
		t.Error("the object is still there")
	}
	if _, ok, _ := g.ix.Get("tools", store.HostedUpstream, "dir/a.txt"); ok {
		t.Error("the row is still there")
	}
	doc, err := g.st.GetRecord(ctx, store.TombstoneKey("tools", "dir/a.txt"))
	if err != nil {
		t.Fatal(err)
	}
	tomb, err := store.DecodeTombstone(doc)
	if err != nil {
		t.Fatal(err)
	}
	if tomb.SHA256 != sum("gone soon") || tomb.Reason != store.TombstoneDelete || !tomb.DeletedAt.Equal(g.clock.now()) ||
		tomb.DeletedBy != (store.Publisher{Actor: "ci-bot", Token: "tok123", IP: "10.0.0.7"}) {
		t.Errorf("tombstone %+v", tomb)
	}
	if row, ok, _ := g.ix.GetTombstone("tools", "dir/a.txt"); !ok || row.SHA256 != sum("gone soon") {
		t.Errorf("index tombstone %+v %v", row, ok)
	}
	calls := g.audit.recorded()
	last := calls[len(calls)-1]
	if last.action != audit.ActionDelete || last.result != audit.ResultOK || last.detail["sha256"] != sum("gone soon") ||
		last.detail["reason"] != store.TombstoneDelete {
		t.Errorf("record %+v", last)
	}
	if ok, err := g.svc.Tombstoned(ctx, "tools", "dir/a.txt"); !ok || err != nil {
		t.Errorf("Tombstoned %v %v", ok, err)
	}
	// A second delete finds nothing.
	wantErr(t, g.svc.Delete(ctx, ci, g.repo, "dir/a.txt", store.TombstoneDelete), ErrNotFound)
}

// The audit record comes first, then the tombstone, then the object: at the
// audit nothing has changed, and a tombstone never stands without its record.
func TestDeleteOrder(t *testing.T) {
	g := newRig(t)
	g.mustPublish("a.txt", "a")
	var sawHeld, sawTomb bool
	g.audit.before = func(c auditCall) {
		if c.action == audit.ActionDelete {
			_, sawHeld = g.held("a.txt")
			sawTomb, _ = g.svc.Tombstoned(ctx, "tools", "a.txt")
		}
	}
	if err := g.svc.Delete(ctx, ci, g.repo, "a.txt", store.TombstoneDelete); err != nil {
		t.Fatal(err)
	}
	if !sawHeld || sawTomb {
		t.Errorf("at the audit: held %v, tombstone %v", sawHeld, sawTomb)
	}
}

func TestDeleteWithTheAuditLogDownChangesNothing(t *testing.T) {
	g := newRig(t)
	g.mustPublish("a.txt", "a")
	g.audit.failing(audit.ResultOK, true)
	err := g.svc.Delete(ctx, ci, g.repo, "a.txt", store.TombstoneDelete)
	wantErr(t, err, ErrUnaudited)
	if _, held := g.held("a.txt"); !held {
		t.Error("deleted without an audit record")
	}
	if ok, _ := g.svc.Tombstoned(ctx, "tools", "a.txt"); ok {
		t.Error("a tombstone without an audit record")
	}
}

// A tombstone written but the object not removed (a crash in between, or a
// store that fails) blocks reuse and loses nothing; the delete is audited
// as failed.
func TestDeleteThatFailsAfterItsTombstone(t *testing.T) {
	g := newRig(t)
	g.mustPublish("a", "file")
	// The tombstone record of "a" cannot be written: the store fails it.
	g.st.mu.Lock()
	g.st.putRecordErr = errors.New("disk on fire")
	g.st.mu.Unlock()
	err := g.svc.Delete(ctx, ci, g.repo, "a", store.TombstoneDelete)
	if err == nil {
		t.Fatal("the delete succeeded without its tombstone")
	}
	if _, held := g.held("a"); !held {
		t.Error("the object went without its tombstone")
	}
	calls := g.audit.recorded()
	if last := calls[len(calls)-1]; last.action != audit.ActionDelete || last.result != audit.ResultFailed || last.detail["error"] == nil {
		t.Errorf("record %+v", last)
	}
}

func TestDeleteRules(t *testing.T) {
	g := newRig(t)
	g.mustPublish("a.txt", "a")
	wantErr(t, g.svc.Delete(ctx, ci, g.repo, "nothing", store.TombstoneDelete), ErrNotFound)
	if err := g.svc.Delete(ctx, ci, g.repo, "a.txt", "overwrite"); err == nil {
		t.Error("a delete with the reason of an overwrite")
	}
	if err := g.svc.Delete(ctx, ci, g.repo, "../a", store.TombstoneDelete); !errors.Is(err, store.ErrInvalidKey) {
		t.Errorf("bad key: %v", err)
	}
	g.repo.ReadOnly = true
	before := len(g.audit.recorded())
	wantErr(t, g.svc.Delete(ctx, ci, g.repo, "a.txt", store.TombstoneDelete), ErrReadOnly)
	// A client's delete of a read-only repo is audited as refused (Plan P
	// final review, ruling R-T8 reversed).
	calls := g.audit.recorded()
	if len(calls) != before+1 || calls[before].action != audit.ActionDelete || calls[before].result != audit.ResultRefused ||
		calls[before].detail["reason"] != "read_only" {
		t.Errorf("records %+v", calls[before:])
	}
	// read_only freezes retention too (review I6), which skips it unaudited.
	wantErr(t, g.svc.Delete(ctx, ci, g.repo, "a.txt", store.TombstoneRetention), ErrReadOnly)
	if n := len(g.audit.recorded()); n != before+1 {
		t.Errorf("retention's skip of a read-only repo was audited: %+v", g.audit.recorded()[before:])
	}
	g.repo.ReadOnly = false
	// A retention delete's record is retention.delete.
	if err := g.svc.Delete(ctx, ci, g.repo, "a.txt", store.TombstoneRetention); err != nil {
		t.Fatal(err)
	}
	calls = g.audit.recorded()
	if last := calls[len(calls)-1]; last.action != audit.ActionRetentionDelete || last.detail["reason"] != store.TombstoneRetention {
		t.Errorf("record %+v", last)
	}
	proxy := &config.Repo{Name: "tools", Format: config.FormatRaw}
	if err := g.svc.Delete(ctx, ci, proxy, "a.txt", store.TombstoneDelete); err == nil {
		t.Error("a delete of a proxy repo")
	}
}

// Under overwrite: false a tombstone blocks the name for ever, even for the
// same bytes; under overwrite: true a publish reuses it and removes the
// tombstone (hosted spec §8.1, §9.3).
func TestTombstoneBlocksReuseUnlessOverwrite(t *testing.T) {
	g := newRig(t)
	g.mustPublish("rel/v1.tar.gz", "release")
	if err := g.svc.Delete(ctx, ci, g.repo, "rel/v1.tar.gz", store.TombstoneDelete); err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{"release", "another"} {
		_, err := g.publish("rel/v1.tar.gz", body)
		wantErr(t, err, ErrTombstone)
	}
	calls := g.audit.recorded()
	if last := calls[len(calls)-1]; last.result != audit.ResultRefused || last.detail["reason"] != "tombstone" {
		t.Errorf("record %+v", last)
	}

	// The record file is the truth: an index that lost the row changes
	// nothing.
	if err := g.ix.DeleteTombstone("tools", "rel/v1.tar.gz"); err != nil {
		t.Fatal(err)
	}
	_, err := g.publish("rel/v1.tar.gz", "another")
	wantErr(t, err, ErrTombstone)

	g.repo.Overwrite = true
	if _, err := g.publish("rel/v1.tar.gz", "another"); err != nil {
		t.Fatal(err)
	}
	if ok, _ := g.svc.Tombstoned(ctx, "tools", "rel/v1.tar.gz"); ok {
		t.Error("the tombstone is still there")
	}
	calls = g.audit.recorded()
	if last := calls[len(calls)-1]; last.action != audit.ActionPublish || last.detail["tombstone_removed"] != true {
		t.Errorf("record %+v", last)
	}
}

// A tombstone record that cannot be read refuses the upload: a name is never
// freed by an error.
func TestUnreadableTombstoneRefusesTheUpload(t *testing.T) {
	g := newRig(t)
	g.unreadableRecord("a")
	_, err := g.publish("a", "a")
	if err == nil || errors.Is(err, ErrTombstone) {
		t.Fatalf("err %v, want the read's own error", err)
	}
	if _, held := g.held("a"); held {
		t.Error("published over a tombstone that could not be read")
	}
	if _, err := g.svc.Tombstoned(ctx, "tools", strings.Repeat("x", 300)); err == nil {
		t.Error("an invalid key has no tombstone to read")
	}
}

// unreadableRecord puts a file larger than any record where the tombstone
// record of key would be: one that is there and cannot be read.
func (g *rig) unreadableRecord(key string) {
	g.t.Helper()
	path := filepath.Join(g.st.Root(), "records", "tools", "tombstones", key+".json")
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		g.t.Fatal(err)
	}
	if err := os.WriteFile(path, bytes.Repeat([]byte(" "), store.MaxRecord+1), 0o600); err != nil {
		g.t.Fatal(err)
	}
}

func TestListReadsTheIndexWhenItIsReady(t *testing.T) {
	g := newRig(t)
	g.mustPublish("b.txt", "b")
	g.mustPublish("a/c.txt", "c")
	rows, err := g.svc.List("tools", "", 0)
	if err != nil || len(rows) != 2 || rows[0].Key != "a/c.txt" || rows[1].Key != "b.txt" {
		t.Fatalf("rows %+v %v", rows, err)
	}
	g.svc.d.Index = notReady{g.ix}
	if _, err := g.svc.List("tools", "", 0); !errors.Is(err, ErrIndexNotReady) {
		t.Errorf("err %v", err)
	}
	var _ Index = (*index.Late)(nil)
}

// A hold blocks a client's delete as it blocks retention (Plan P ruling
// R28): the delete level does not lift a legal hold. The refusal is audited
// and names the hold; the object and the name stay; after a release the
// delete goes through.
func TestAHoldBlocksEveryDelete(t *testing.T) {
	g := newRig(t)
	g.mustPublish("dir/app.tgz", "app")
	if err := g.svc.Hold(ctx, admin, g.repo, "dir/app.tgz", "legal 7"); err != nil {
		t.Fatal(err)
	}
	g.audit.reset()

	err := g.svc.Delete(ctx, ci, g.repo, "dir/app.tgz", store.TombstoneDelete)
	var he *HeldError
	if !errors.Is(err, ErrHeld) || !errors.As(err, &he) || he.Reason != "legal 7" || he.Key != "dir/app.tgz" {
		t.Fatalf("delete of a held object: %v", err)
	}
	if body, ok := g.held("dir/app.tgz"); !ok || body != "app" {
		t.Fatal("the held object went")
	}
	if ok, _ := g.svc.Tombstoned(ctx, "tools", "dir/app.tgz"); ok {
		t.Error("a refused delete wrote a tombstone")
	}
	calls := g.audit.recorded()
	if len(calls) != 1 || calls[0].action != audit.ActionDelete || calls[0].result != audit.ResultRefused ||
		calls[0].detail["reason"] != "held" || calls[0].detail["hold_reason"] != "legal 7" || calls[0].actor != "ci-bot" {
		t.Fatalf("audit %+v", calls)
	}

	if err := g.svc.Release(ctx, admin, g.repo, "dir/app.tgz"); err != nil {
		t.Fatal(err)
	}
	if err := g.svc.Delete(ctx, ci, g.repo, "dir/app.tgz", store.TombstoneDelete); err != nil {
		t.Fatalf("delete after the release: %v", err)
	}
}

// The tombstones of "a" and "a.json/b" would be a file and a directory of
// one name (review I3); the sidecars of the two keys are too, so the two
// objects never live at once, and the conflict is a tombstone outliving its
// object. In both orders: a key whose tombstone could never be written is
// not published, refused before any ok record, and a directory of
// tombstones is no tombstone of the key it names.
func TestTombstoneRecordConflictBothOrders(t *testing.T) {
	// "a" deleted first: its tombstone is the file a.json.
	g := newRig(t)
	g.mustPublish("a", "one")
	if err := g.svc.Delete(ctx, ci, g.repo, "a", store.TombstoneDelete); err != nil {
		t.Fatal(err)
	}
	g.audit.reset()
	_, err := g.publish("a.json/b", "two")
	wantErr(t, err, ErrTombstoneConflict)
	wantErr(t, err, store.ErrConflict)
	if _, stored := g.held("a.json/b"); stored {
		t.Error("a key whose tombstone could never be written was published")
	}
	if calls := g.audit.recorded(); len(calls) != 1 || calls[0].result != audit.ResultRefused || calls[0].detail["reason"] != "tombstone conflict" {
		t.Errorf("audit %+v", calls)
	}

	// "a.json/b" deleted first: its tombstone is under the directory a.json.
	g = newRig(t, func(r *config.Repo) { r.Overwrite = true })
	g.mustPublish("a.json/b", "two")
	if err := g.svc.Delete(ctx, ci, g.repo, "a.json/b", store.TombstoneDelete); err != nil {
		t.Fatal(err)
	}
	if tb, err := g.svc.Tombstoned(ctx, "tools", "a"); tb || err != nil {
		t.Errorf("a directory of tombstones read as the tombstone of a: %v %v", tb, err)
	}
	if err := g.svc.RemoveTombstone(ctx, admin, g.repo, "a"); !errors.Is(err, ErrNotFound) {
		t.Errorf("tombstone rm of a directory: %v", err)
	}
	g.audit.reset()
	_, err = g.publish("a", "one")
	wantErr(t, err, ErrTombstoneConflict)
	if _, stored := g.held("a"); stored {
		t.Error("a key whose tombstone could never be written was published")
	}
	if tb, _ := g.svc.Tombstoned(ctx, "tools", "a.json/b"); !tb {
		t.Error("the other key's tombstone is gone")
	}
	for _, c := range g.audit.recorded() {
		if c.result == audit.ResultOK {
			t.Errorf("an ok record for a refused change: %+v", c)
		}
	}
}

// A delete whose tombstone could not be written does not start: refused
// before its ok record, the object kept (review I3). The collision is made
// by hand here; in service it takes a publish racing a delete of the other
// key.
func TestADeleteThatCouldLeaveNoTombstoneIsRefused(t *testing.T) {
	g := newRig(t)
	g.mustPublish("a.json/b", "two")
	tb := store.Tombstone{Repo: "tools", Key: "a", DeletedAt: g.clock.now(), DeletedBy: store.Publisher{Actor: "x"}, SHA256: sum("one"), Reason: store.TombstoneDelete}
	doc, err := tb.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if err := g.st.PutRecord(ctx, tb.RecordKey(), doc); err != nil {
		t.Fatal(err)
	}
	g.audit.reset()
	err = g.svc.Delete(ctx, ci, g.repo, "a.json/b", store.TombstoneDelete)
	wantErr(t, err, ErrTombstoneConflict)
	if _, still := g.held("a.json/b"); !still {
		t.Error("a delete that could leave no tombstone removed the object")
	}
	if calls := g.audit.recorded(); len(calls) != 1 || calls[0].action != audit.ActionDelete || calls[0].result != audit.ResultRefused {
		t.Errorf("audit %+v", calls)
	}
}

// A client's delete of an object that does not match its sidecar removes the
// pair, and its record says so: the sha256 it names is the sidecar's, not
// that of the bytes removed (Plan P re-review N4b). A described one's record
// does not carry the flag.
func TestDeleteOfAnUndescribedObjectSaysSo(t *testing.T) {
	g := newRig(t)
	g.mustPublish("d/f", "one")
	g.mustPublish("d/g", "two")
	old := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := os.Chtimes(g.objectPath("d/f"), old, old); err != nil {
		t.Fatal(err)
	}
	g.audit.reset()
	for _, key := range []string{"d/f", "d/g"} {
		if err := g.svc.Delete(ctx, ci, g.repo, key, store.TombstoneDelete); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Lstat(g.objectPath("d/f")); !os.IsNotExist(err) {
		t.Errorf("the undescribed object is still there: %v", err)
	}
	calls := g.audit.recorded()
	if len(calls) != 2 || calls[0].action != audit.ActionDelete || calls[0].detail["undescribed"] != true || calls[0].detail["sha256"] != sum("one") {
		t.Errorf("the delete of the undescribed object: %+v", calls)
	}
	if len(calls) == 2 {
		if _, ok := calls[1].detail["undescribed"]; ok {
			t.Errorf("the delete of a described object: %+v", calls[1])
		}
	}
}

// A delete of a key whose sidecar cannot be read is an *UnreadableError,
// like a PUT, a hold and a release of it, not ErrNotFound: something was
// published there. A client's is audited as refused; retention's is not,
// and skips the unit. Nothing is removed and no tombstone is written (Plan
// P final review M3).
func TestDeleteOfAnUnreadableSidecarIsUnreadable(t *testing.T) {
	g := newRig(t)
	g.mustPublish("d/f", "bytes")
	if err := os.WriteFile(g.sidecarPath("d/f"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	before := len(g.audit.recorded())
	err := g.svc.Delete(ctx, ci, g.repo, "d/f", store.TombstoneDelete)
	var ue *UnreadableError
	if !errors.As(err, &ue) || ue.Key != "d/f" || errors.Is(err, ErrNotFound) {
		t.Fatalf("delete: %v", err)
	}
	calls := g.audit.recorded()
	if len(calls) != before+1 || calls[before].action != audit.ActionDelete || calls[before].result != audit.ResultRefused ||
		calls[before].detail["reason"] != "unreadable" {
		t.Errorf("records %+v", calls[before:])
	}
	if err := g.svc.Delete(ctx, ci, g.repo, "d/f", store.TombstoneRetention); !errors.As(err, &ue) {
		t.Errorf("retention's delete: %v", err)
	}
	if n := len(g.audit.recorded()); n != before+1 {
		t.Errorf("retention's refusal was audited: %+v", g.audit.recorded()[before:])
	}
	for _, p := range []string{g.objectPath("d/f"), g.sidecarPath("d/f")} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("%s went: %v", p, err)
		}
	}
	if ok, _ := g.svc.Tombstoned(ctx, "tools", "d/f"); ok {
		t.Error("a refused delete left a tombstone")
	}
}

// A unit is deleted whole (Plan Q ruling Q33): every file of a release,
// each audited as a delete before it goes and tombstoned, under one lock;
// a hold on any file keeps them all, a read_only repo refuses, both
// audited; a unit not there is ErrNotFound.
func TestDeleteUnit(t *testing.T) {
	g := pypiRig(t)
	g.mustPublishPyPI("demo", "demo-1.0.tar.gz", "1.0")
	g.mustPublishPyPI("demo", "demo-1.0.0-py3-none-any.whl", "1.0.0")
	g.mustPublishPyPI("demo", "demo-2.0.tar.gz", "2.0")
	if err := g.svc.Hold(ctx, admin, g.repo, "demo==2", "legal"); err != nil {
		t.Fatal(err)
	}
	g.audit.reset()

	n, err := g.svc.DeleteUnit(ctx, admin, g.repo, "demo==1.0")
	if err != nil || n != 2 {
		t.Fatalf("delete demo==1: %d %v", n, err)
	}
	for _, key := range []string{"files/demo/demo-1.0.tar.gz", "files/demo/demo-1.0.0-py3-none-any.whl"} {
		if _, ok := g.held(key); ok {
			t.Errorf("%s is still there", key)
		}
		if ok, err := g.svc.Tombstoned(ctx, "tools", key); !ok || err != nil {
			t.Errorf("%s has no tombstone: %v", key, err)
		}
	}
	calls := g.audit.recorded()
	if len(calls) != 2 || calls[0].action != audit.ActionDelete || calls[0].result != audit.ResultOK || calls[1].action != audit.ActionDelete ||
		calls[0].detail["reason"] != store.TombstoneDelete {
		t.Fatalf("audit %+v", calls)
	}

	g.audit.reset()
	n, err = g.svc.DeleteUnit(ctx, admin, g.repo, "demo==2")
	wantErr(t, err, ErrHeld)
	if _, ok := g.held("files/demo/demo-2.0.tar.gz"); !ok || n != 0 {
		t.Fatal("a held release was deleted")
	}
	if calls := g.audit.recorded(); len(calls) != 1 || calls[0].result != audit.ResultRefused || calls[0].key != "demo==2.0" || calls[0].detail["reason"] != "held" {
		t.Fatalf("audit %+v", calls)
	}
	_, err = g.svc.DeleteUnit(ctx, admin, g.repo, "demo==3")
	wantErr(t, err, ErrNotFound)

	frozen := pypiRig(t, func(r *config.Repo) { r.ReadOnly = true })
	_, err = frozen.svc.DeleteUnit(ctx, admin, frozen.repo, "demo==1")
	wantErr(t, err, ErrReadOnly)
	if calls := frozen.audit.recorded(); len(calls) != 1 || calls[0].result != audit.ResultRefused || calls[0].detail["reason"] != "read_only" {
		t.Fatalf("audit %+v", calls)
	}
}

// A unit delete whose request is cancelled after its first file's record
// still deletes and audits every file of the unit (Plan Q final review I1):
// once every object is checked, the unit goes whole, as a yank or a hold
// does, and is never left half deleted by a client that went away.
func TestAUnitDeleteIsNotCutShortByACancelledRequest(t *testing.T) {
	keys := []string{"files/demo/demo-1.0.tar.gz", "files/demo/demo-1.0-py3-none-any.whl", "files/demo/demo-1.0-py2-none-any.whl"}
	for _, retention := range []bool{false, true} {
		g := pypiRig(t)
		g.mustPublishPyPI("demo", "demo-1.0.tar.gz", "1.0")
		g.mustPublishPyPI("demo", "demo-1.0-py3-none-any.whl", "1.0")
		g.mustPublishPyPI("demo", "demo-1.0-py2-none-any.whl", "1.0")
		g.audit.reset()
		cctx, cancel := context.WithCancel(ctx)
		defer cancel()
		action := audit.ActionDelete
		if retention {
			action = audit.ActionRetentionDelete
		}
		g.audit.mu.Lock()
		g.audit.honorCtx = true
		g.audit.before = func(c auditCall) {
			if c.action == action && c.result == audit.ResultOK {
				cancel()
			}
		}
		g.audit.mu.Unlock()
		var n int
		var err error
		if retention {
			src, serr := g.svc.source(g.repo)
			if serr != nil {
				t.Fatal(serr)
			}
			u, uerr := src.Unit(ctx, g.repo, "demo==1.0")
			if uerr != nil {
				t.Fatal(uerr)
			}
			n, err = g.svc.deleteUnit(cctx, system, g.repo, u)
		} else {
			n, err = g.svc.DeleteUnit(cctx, admin, g.repo, "demo==1.0")
		}
		if err != nil || n != len(keys) {
			t.Fatalf("retention %v: deleted %d, %v; want %d", retention, n, err, len(keys))
		}
		for _, key := range keys {
			if _, ok := g.held(key); ok {
				t.Errorf("retention %v: %s is still there", retention, key)
			}
		}
		if calls := g.audit.recorded(); len(calls) != len(keys) {
			t.Errorf("retention %v: %d records, want one per file: %+v", retention, len(calls), calls)
		}
	}
}

// An npm delete of a key whose sidecar record names Package "" or another
// valid package is refused with ErrInternal, deletes nothing, and changes no
// dist-tag of any package (Plan R review I1): the record's package must
// match the key's, checked before any lock.
func TestAnNPMDeleteRefusesABadRecordPackage(t *testing.T) {
	for _, testName := range []string{"Delete", "DeleteUnit"} {
		for _, badPkg := range []string{"", "@corp/b"} {
			t.Run(testName+"/"+badPkg, func(t *testing.T) {
				g := npmRig(t)
				// Create two npm packages with versions and dist-tags
				g.mustPublishNPM("@corp/a", "1.0.0", "latest", "next")
				g.mustPublishNPM("@corp/b", "1.0.0", "latest")
				g.audit.reset()

				// Verify initial state: both packages have their dist-tags
				aTags := g.tags("@corp/a")
				bTags := g.tags("@corp/b")
				if aTags["latest"] != "1.0.0" || aTags["next"] != "1.0.0" || bTags["latest"] != "1.0.0" {
					t.Fatalf("initial tags: @corp/a %v, @corp/b %v", aTags, bTags)
				}
				aGen := g.svc.Generation("tools", "@corp/a")
				bGen := g.svc.Generation("tools", "@corp/b")

				// Corrupt the sidecar of @corp/a@1.0.0 to have Package badPkg
				key := NPMKey("@corp/a", "1.0.0")
				sidecardPath := g.sidecarPath(key)
				data, err := os.ReadFile(sidecardPath)
				if err != nil {
					t.Fatal(err)
				}
				var m store.Meta
				if err := json.Unmarshal(data, &m); err != nil {
					t.Fatal(err)
				}
				m.Record.Package = badPkg // Corrupt it
				corruptData, _ := json.MarshalIndent(&m, "", "  ")
				corruptData = append(corruptData, '\n')
				if err := os.WriteFile(sidecardPath, corruptData, 0o644); err != nil {
					t.Fatal(err)
				}

				// Test Delete (or DeleteUnit) fails
				if testName == "Delete" {
					err = g.svc.Delete(ctx, ci, g.repo, key, store.TombstoneDelete)
				} else {
					_, err = g.svc.DeleteUnit(ctx, ci, g.repo, "@corp/a@1.0.0")
				}
				wantErr(t, err, ErrInternal)
				if !strings.Contains(err.Error(), "does not match") {
					t.Errorf("delete error: %v", err)
				}

				// Verify nothing changed: the object and sidecar are still there
				if _, ok := g.held(key); !ok {
					t.Error("the object was deleted")
				}
				if _, err := os.Stat(sidecardPath); err != nil {
					t.Errorf("sidecar gone: %v", err)
				}

				// Verify no tombstone was written
				if ok, err := g.svc.Tombstoned(ctx, "tools", key); ok || err != nil {
					t.Errorf("tombstone written: %v %v", ok, err)
				}

				// Verify dist-tags of both packages are unchanged (records and index)
				aTags = g.tags("@corp/a")
				bTags = g.tags("@corp/b")
				if aTags["latest"] != "1.0.0" || aTags["next"] != "1.0.0" || bTags["latest"] != "1.0.0" {
					t.Errorf("tags changed: @corp/a %v, @corp/b %v", aTags, bTags)
				}
				if g.svc.Generation("tools", "@corp/a") != aGen {
					t.Error("@corp/a generation moved")
				}
				if g.svc.Generation("tools", "@corp/b") != bGen {
					t.Error("@corp/b generation moved")
				}
			})
		}
	}
}
