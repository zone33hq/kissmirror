package hosted

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/zone33hq/kissmirror/internal/audit"
	"github.com/zone33hq/kissmirror/internal/authz"
	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/index"
	"github.com/zone33hq/kissmirror/internal/store"
)

// tags returns the dist-tags of a package as the index has them, name to
// version, and checks that each record says the same.
func (g *rig) tags(pkg string) map[string]string {
	g.t.Helper()
	ps, err := g.svc.Pointers(ctx, "tools", pkg)
	if err != nil {
		g.t.Fatal(err)
	}
	out := map[string]string{}
	for _, p := range ps {
		out[p.Name] = p.Target
		doc, err := g.st.GetRecord(ctx, store.PointerKey("tools", store.RecordDistTags, pkg, p.Name))
		if err != nil {
			g.t.Fatalf("the record of %s %s: %v", pkg, p.Name, err)
		}
		if rec, err := store.DecodePointer(doc); err != nil || rec.Target != p.Target {
			g.t.Fatalf("the record of %s %s: %+v %v", pkg, p.Name, rec, err)
		}
	}
	return out
}

// tagCalls are the tag records audited, as "action tag old>new result".
func (g *rig) tagCalls() []string {
	var out []string
	for _, c := range g.audit.recorded() {
		if c.action == audit.ActionTagSet || c.action == audit.ActionTagDelete {
			old, _ := c.detail["old"].(string)
			nw, _ := c.detail["new"].(string)
			out = append(out, c.action+" "+c.key+" "+c.detail["tag"].(string)+" "+old+">"+nw+" "+c.result)
		}
	}
	return out
}

func wantTags(t *testing.T, got map[string]string, want map[string]string) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("tags %v, want %v", got, want)
	}
}

func wantCalls(t *testing.T, got []string, want ...string) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("tag records:\n got %q\nwant %q", got, want)
	}
}

// A publish sets its tag to its version, and latest too when the package
// has none (Plan R ruling R9): a first publish with --tag beta still
// installs. Each is audited tag.set with the old and the new version.
func TestPublishSetsItsTags(t *testing.T) {
	g := npmRig(t)
	g.mustPublishNPM("@corp/lib", "1.0.0-beta.1", "beta")
	wantTags(t, g.tags("@corp/lib"), map[string]string{"beta": "1.0.0-beta.1", "latest": "1.0.0-beta.1"})
	g.mustPublishNPM("@corp/lib", "1.0.0", "latest")
	g.mustPublishNPM("@corp/lib", "1.1.0-rc.1", "next", "next")
	wantTags(t, g.tags("@corp/lib"), map[string]string{"beta": "1.0.0-beta.1", "latest": "1.0.0", "next": "1.1.0-rc.1"})
	wantCalls(t, g.tagCalls(),
		"tag.set @corp/lib beta >1.0.0-beta.1 ok",
		"tag.set @corp/lib latest >1.0.0-beta.1 ok",
		"tag.set @corp/lib latest 1.0.0-beta.1>1.0.0 ok",
		"tag.set @corp/lib next >1.1.0-rc.1 ok")
	// A publish with no tag of its own sets latest only when there is none.
	g.mustPublishNPM("@corp/lib", "0.9.0")
	wantTags(t, g.tags("@corp/lib"), map[string]string{"beta": "1.0.0-beta.1", "latest": "1.0.0", "next": "1.1.0-rc.1"})
	g.mustPublishNPM("demo", "0.1.0")
	wantTags(t, g.tags("demo"), map[string]string{"latest": "0.1.0"})

	// The tags are checked before a byte is read.
	for _, bad := range []string{"", "a/b", "x y", "..", "é", strings.Repeat("t", 215)} {
		u := g.npmUpload("demo", "0.2.0", "")
		u.Body, u.Length, u.Tags = failingReader{t}, 10, []string{bad}
		wantErr(t, func() error { _, err := g.svc.Publish(ctx, u); return err }(), ErrInvalid)
	}
	// A format without tags takes none: the format's mistake.
	raw := newRig(t)
	u := raw.upload("a.txt", "a")
	u.Tags = []string{"latest"}
	wantErr(t, func() error { _, err := raw.svc.Publish(ctx, u); return err }(), ErrInternal)
	if _, ok := raw.held("a.txt"); ok {
		t.Error("the raw file was published")
	}
}

// actionFailing fails the records of one action, as a full audit log would
// at that moment.
type actionFailing struct {
	*fakeAuditor
	action string
}

func (a actionFailing) Audit(ctx context.Context, c authz.Caller, action, repo, key, result string, detail map[string]any) error {
	if action == a.action && result == audit.ResultOK {
		return authz.ErrAuditUnavailable
	}
	return a.fakeAuditor.Audit(ctx, c, action, repo, key, result, detail)
}

// A tag's record is written before anything is committed (Plan R ruling
// R9): when it cannot be, the version is not published, and publish.failed
// follows the publish record.
func TestAPublishWhoseTagCannotBeAuditedIsNotMade(t *testing.T) {
	g := npmRig(t)
	svc, err := New(Deps{Config: g.cfg, Store: g.st, Index: g.ix, Engine: g.eng, Audit: actionFailing{g.audit, audit.ActionTagSet}, Now: g.clock.now})
	if err != nil {
		t.Fatal(err)
	}
	u := g.npmUpload("demo", "1.0.0", "t")
	u.Tags = []string{"latest"}
	_, err = svc.Publish(ctx, u)
	wantErr(t, err, ErrUnaudited)
	if _, ok := g.held(u.Key); ok {
		t.Fatal("the version was published")
	}
	if _, err := g.st.GetRecord(ctx, store.PointerKey("tools", store.RecordDistTags, "demo", "latest")); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("the tag's record: %v", err)
	}
	calls := g.audit.recorded()
	if len(calls) != 2 || calls[0].action != audit.ActionPublish || calls[1].action != audit.ActionPublishFailed {
		t.Fatalf("audit %+v", calls)
	}
}

// A tag that cannot be written after its version was committed leaves the
// version published (Plan R ruling R9): Publish returns its sidecar with
// ErrPointerNotSet, and the failure is recorded.
func TestAPublishWhoseTagCannotBeWrittenIsStillPublished(t *testing.T) {
	g := npmRig(t)
	g.st.mu.Lock()
	g.st.putRecordErr = errors.New("records: read-only file system")
	g.st.mu.Unlock()
	m, err := g.svc.Publish(ctx, g.npmUpload("demo", "1.0.0", "t"))
	wantErr(t, err, ErrPointerNotSet)
	if m == nil || m.Record.Version != "1.0.0" {
		t.Fatalf("sidecar %+v", m)
	}
	if _, ok := g.held("demo/-/demo-1.0.0.tgz"); !ok {
		t.Fatal("the version is not there")
	}
	wantCalls(t, g.tagCalls(), "tag.set demo latest >1.0.0 ok", "tag.set demo latest >1.0.0 failed")
}

// dist-tag add and rm (Plan R ruling R9): a tag points to a live version,
// moves, and goes, each change audited with the old and the new version;
// latest is only moved; a tag already there changes nothing.
func TestSetAndDeletePointer(t *testing.T) {
	g := npmRig(t)
	g.mustPublishNPM("demo", "1.0.0")
	g.mustPublishNPM("demo", "2.0.0")
	g.mustPublishNPM("demo", "3.0.0")
	if err := g.svc.Delete(ctx, admin, g.repo, NPMKey("demo", "3.0.0"), store.TombstoneDelete); err != nil {
		t.Fatal(err)
	}
	g.audit.reset()
	before := g.svc.Generation("tools", "demo")
	if err := g.svc.SetPointer(ctx, ci, g.repo, "demo", "stable", "1.0.0"); err != nil {
		t.Fatal(err)
	}
	if g.svc.Generation("tools", "demo") == before {
		t.Error("the package's generation did not move")
	}
	if err := g.svc.SetPointer(ctx, ci, g.repo, "demo", "latest", "2.0.0"); err != nil {
		t.Fatal(err)
	}
	if err := g.svc.SetPointer(ctx, ci, g.repo, "demo", "stable", "1.0.0"); err != nil {
		t.Fatal(err)
	}
	wantTags(t, g.tags("demo"), map[string]string{"latest": "2.0.0", "stable": "1.0.0"})
	if err := g.svc.DeletePointer(ctx, ci, g.repo, "demo", "stable"); err != nil {
		t.Fatal(err)
	}
	wantTags(t, g.tags("demo"), map[string]string{"latest": "2.0.0"})
	wantCalls(t, g.tagCalls(), "tag.set demo stable >1.0.0 ok", "tag.set demo latest 1.0.0>2.0.0 ok", "tag.delete demo stable 1.0.0> ok")
	for _, c := range g.audit.recorded() {
		if c.actor != "ci-bot" {
			t.Errorf("record by %q", c.actor)
		}
	}
	doc, _ := g.st.GetRecord(ctx, store.PointerKey("tools", store.RecordDistTags, "demo", "latest"))
	if p, err := store.DecodePointer(doc); err != nil || p.SetBy != (store.Publisher{Actor: "ci-bot", Token: "tok123", IP: "10.0.0.7"}) || !p.SetAt.Equal(g.clock.now()) {
		t.Errorf("the pointer's record %+v %v", p, err)
	}

	g.audit.reset()
	wantErr(t, g.svc.DeletePointer(ctx, ci, g.repo, "demo", "latest"), ErrLatest)
	wantErr(t, g.svc.DeletePointer(ctx, ci, g.repo, "demo", "latest"), ErrInvalid)
	wantErr(t, g.svc.SetPointer(ctx, ci, g.repo, "demo", "stable", "9.9.9"), ErrNotFound)
	wantErr(t, g.svc.SetPointer(ctx, ci, g.repo, "demo", "stable", "3.0.0"), ErrNotFound)
	for _, bad := range [][3]string{{"demo", "", "1.0.0"}, {"demo", "a/b", "1.0.0"}, {"demo", "..", "1.0.0"}, {"demo", "x y", "1.0.0"},
		{"demo", strings.Repeat("t", 215), "1.0.0"}, {"a/b", "t", "1.0.0"}, {"demo", "t", ""}, {"demo", "t", "1.0.0/x"}, {"demo", "t", "1.0.0 x"}} {
		wantErr(t, g.svc.SetPointer(ctx, ci, g.repo, bad[0], bad[1], bad[2]), ErrInvalid)
	}
	var refused int
	for _, c := range g.audit.recorded() {
		if c.result == audit.ResultRefused {
			refused++
		}
	}
	if want := 2 + 2 + 9; refused != want || len(g.audit.recorded()) != want {
		t.Errorf("%d refusals audited of %d records, want %d", refused, len(g.audit.recorded()), want)
	}
	// A tag that is not there is not found, and nothing is audited.
	g.audit.reset()
	wantErr(t, g.svc.DeletePointer(ctx, ci, g.repo, "demo", "nope"), ErrNotFound)
	if calls := g.audit.recorded(); len(calls) != 0 {
		t.Errorf("audit %+v", calls)
	}
	wantTags(t, g.tags("demo"), map[string]string{"latest": "2.0.0"})

	raw := newRig(t)
	raw.mustPublish("a.txt", "a")
	wantErr(t, raw.svc.SetPointer(ctx, ci, raw.repo, "a.txt", "latest", "1"), ErrInvalid)
	wantErr(t, raw.svc.DeletePointer(ctx, ci, raw.repo, "a.txt", "latest"), ErrInvalid)
	if _, err := raw.svc.Pointers(ctx, "tools", "a.txt"); !errors.Is(err, ErrInvalid) {
		t.Errorf("raw pointers: %v", err)
	}

	g.repo.ReadOnly = true
	g.audit.reset()
	wantErr(t, g.svc.SetPointer(ctx, ci, g.repo, "demo", "stable", "1.0.0"), ErrReadOnly)
	wantErr(t, g.svc.DeletePointer(ctx, ci, g.repo, "demo", "next"), ErrReadOnly)
	calls := g.audit.recorded()
	if len(calls) != 2 || calls[0].detail["reason"] != "read_only" || calls[1].action != audit.ActionTagDelete {
		t.Fatalf("audit %+v", calls)
	}
}

// Every pointer change is fail closed (Plan R ruling R9): when its record
// cannot be written, the tag does not change.
func TestPointerChangesAreAuditedFailClosed(t *testing.T) {
	g := npmRig(t)
	g.mustPublishNPM("demo", "1.0.0")
	g.mustPublishNPM("demo", "2.0.0", "next")
	g.audit.failing(audit.ResultOK, true)
	wantErr(t, g.svc.SetPointer(ctx, ci, g.repo, "demo", "latest", "2.0.0"), ErrUnaudited)
	wantErr(t, g.svc.DeletePointer(ctx, ci, g.repo, "demo", "next"), ErrUnaudited)
	g.audit.failing(audit.ResultOK, false)
	wantTags(t, g.tags("demo"), map[string]string{"latest": "1.0.0", "next": "2.0.0"})
}

// A pointer is changed under its package's lock (Plan R ruling R9), the lock
// every version of the package is written under: a tag never lands on a
// version being deleted.
func TestPointerChangesTakeThePackageLock(t *testing.T) {
	g := npmRig(t)
	g.mustPublishNPM("@corp/lib", "1.0.0")
	for _, c := range []struct {
		name string
		op   func() error
	}{
		{"set", func() error { return g.svc.SetPointer(ctx, ci, g.repo, "@corp/lib", "next", "1.0.0") }},
		{"delete", func() error { return g.svc.DeletePointer(ctx, ci, g.repo, "@corp/lib", "next") }},
	} {
		name, op := c.name, c.op
		unlock := g.eng.PackageLock("tools", "@corp/lib")
		done := make(chan error, 1)
		go func() { done <- op() }()
		if !blocked(done) {
			unlock()
			t.Fatalf("%s did not wait for the package lock", name)
		}
		unlock()
		if err := <-done; err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
}

// Pointers reads the index, and waits for it as every hosted read does
// (Plan Q final review I2): not while it is built, nor while its hosted part
// is stale.
func TestPointersWaitForTheIndex(t *testing.T) {
	g := npmRig(t)
	g.mustPublishNPM("demo", "1.0.0")
	if err := g.ix.MarkHostedStale(); err != nil {
		t.Fatal(err)
	}
	if _, err := g.svc.Pointers(ctx, "tools", "demo"); !errors.Is(err, ErrIndexNotReady) {
		t.Errorf("stale: %v", err)
	}
	// A tag's change reads the package's tags from the index (Plan R ruling
	// R37), and waits for it too.
	if err := g.svc.SetPointer(ctx, ci, g.repo, "demo", "beta", "1.0.0"); !errors.Is(err, ErrIndexNotReady) {
		t.Errorf("set while stale: %v", err)
	}
	g.svc.d.Index = notReady{g.ix}
	if _, err := g.svc.Pointers(ctx, "tools", "demo"); !errors.Is(err, ErrIndexNotReady) {
		t.Errorf("not ready: %v", err)
	}
	for _, pkg := range []string{"", "a/b", "@corp"} {
		if _, err := g.svc.Pointers(ctx, "tools", pkg); !errors.Is(err, ErrInvalid) {
			t.Errorf("%q: %v", pkg, err)
		}
	}
}

// pointerFailingIndex fails every write of a pointer row.
type pointerFailingIndex struct{ *index.Index }

func (pointerFailingIndex) PutPointer(index.Pointer) error {
	return errors.New("index: disk I/O error")
}

// A pointer row that could not be written marks the hosted part stale like
// every other failed hosted write (Plan Q final review I2): the record is
// the truth, and the resync writes the row from it.
func TestAFailedPointerRowMarksTheHostedIndexStale(t *testing.T) {
	g := npmRig(t)
	g.mustPublishNPM("demo", "1.0.0")
	g.mustPublishNPM("demo", "2.0.0")
	svc, err := New(Deps{Config: g.cfg, Store: g.st, Index: pointerFailingIndex{g.ix}, Engine: g.eng, Audit: g.audit, Now: g.clock.now})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.SetPointer(ctx, ci, g.repo, "demo", "next", "2.0.0"); err != nil {
		t.Fatal(err)
	}
	if !g.ix.HostedStale() {
		t.Fatal("not stale after a failed pointer write")
	}
	if cleared, err := g.svc.Resync(ctx); !cleared || err != nil {
		t.Fatalf("resync: %v %v", cleared, err)
	}
	wantTags(t, g.tags("demo"), map[string]string{"latest": "1.0.0", "next": "2.0.0"})
}

// When versions go, their tags go with them, and latest moves (Plan R ruling
// R9): to the highest release left, or with none left to the highest
// pre-release, and away with the last version. Each change is audited
// before the versions go.
func TestDeletingAVersionMovesItsTags(t *testing.T) {
	g := npmRig(t)
	for _, v := range []string{"1.0.0", "1.1.0", "1.2.0-rc.1", "0.9.0-beta.1"} {
		g.mustPublishNPM("demo", v)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(g.svc.SetPointer(ctx, ci, g.repo, "demo", "latest", "1.1.0"))
	must(g.svc.SetPointer(ctx, ci, g.repo, "demo", "stable", "1.1.0"))
	must(g.svc.SetPointer(ctx, ci, g.repo, "demo", "next", "1.2.0-rc.1"))
	g.audit.reset()

	// A version that latest is not on: only its own tags go.
	if n, err := g.svc.DeleteUnit(ctx, admin, g.repo, "demo@1.2.0-rc.1"); n != 1 || err != nil {
		t.Fatalf("delete 1.2.0-rc.1: %d %v", n, err)
	}
	wantTags(t, g.tags("demo"), map[string]string{"latest": "1.1.0", "stable": "1.1.0"})
	// latest's version: latest moves to the highest release left, not to a
	// higher pre-release; its other tags go. By the tarball's key too.
	g.mustPublishNPM("demo", "1.5.0-rc.1")
	g.audit.reset()
	must(g.svc.Delete(ctx, admin, g.repo, NPMKey("demo", "1.1.0"), store.TombstoneDelete))
	wantTags(t, g.tags("demo"), map[string]string{"latest": "1.0.0"})
	wantCalls(t, g.tagCalls(), "tag.delete demo stable 1.1.0> ok", "tag.set demo latest 1.1.0>1.0.0 ok")
	calls := g.audit.recorded()
	if last := calls[len(calls)-1]; last.action != audit.ActionDelete || last.key != "demo/-/demo-1.1.0.tgz" {
		t.Errorf("the tags were not audited before the delete: %+v", calls)
	}
	// No release left: the highest pre-release.
	must(g.svc.Delete(ctx, admin, g.repo, NPMKey("demo", "1.0.0"), store.TombstoneDelete))
	wantTags(t, g.tags("demo"), map[string]string{"latest": "1.5.0-rc.1"})
	// The last version: latest goes.
	if _, err := g.svc.DeleteUnit(ctx, admin, g.repo, "demo@1.5.0-rc.1"); err != nil {
		t.Fatal(err)
	}
	if _, err := g.svc.DeleteUnit(ctx, admin, g.repo, "demo@0.9.0-beta.1"); err != nil {
		t.Fatal(err)
	}
	wantTags(t, g.tags("demo"), map[string]string{})
	if rows, _ := g.svc.Rows(ctx, "tools", "demo"); len(rows) != 0 {
		t.Errorf("rows %+v", rows)
	}
}

// A delete whose tag record cannot be written deletes nothing, and moves no
// tag (Plan R ruling R9: fail closed).
func TestADeleteWhoseTagCannotBeAuditedChangesNothing(t *testing.T) {
	g := npmRig(t)
	g.mustPublishNPM("demo", "1.0.0")
	g.mustPublishNPM("demo", "2.0.0", "latest")
	svc, err := New(Deps{Config: g.cfg, Store: g.st, Index: g.ix, Engine: g.eng, Audit: actionFailing{g.audit, audit.ActionTagSet}, Now: g.clock.now})
	if err != nil {
		t.Fatal(err)
	}
	svc.SetLatestOf(config.FormatNPM, testLatestOf)
	if _, err := svc.DeleteUnit(ctx, admin, g.repo, "demo@2.0.0"); !errors.Is(err, ErrUnaudited) {
		t.Fatalf("delete unit: %v", err)
	}
	wantErr(t, svc.Delete(ctx, admin, g.repo, NPMKey("demo", "2.0.0"), store.TombstoneDelete), ErrUnaudited)
	if _, ok := g.held(NPMKey("demo", "2.0.0")); !ok {
		t.Fatal("the version went")
	}
	wantTags(t, g.tags("demo"), map[string]string{"latest": "2.0.0"})
}

// A tarball's delete reads the tags from the index, so it waits for it on
// an npm repo, before anything is audited.
func TestAnNPMDeleteWaitsForTheIndex(t *testing.T) {
	g := npmRig(t)
	g.mustPublishNPM("demo", "1.0.0")
	if err := g.ix.MarkHostedStale(); err != nil {
		t.Fatal(err)
	}
	g.audit.reset()
	wantErr(t, g.svc.Delete(ctx, admin, g.repo, NPMKey("demo", "1.0.0"), store.TombstoneDelete), ErrIndexNotReady)
	if _, err := g.svc.DeletePackage(ctx, admin, g.repo, "demo"); !errors.Is(err, ErrIndexNotReady) {
		t.Errorf("delete package: %v", err)
	}
	if _, ok := g.held(NPMKey("demo", "1.0.0")); !ok || len(g.audit.recorded()) != 0 {
		t.Errorf("held %v, audit %+v", ok, g.audit.recorded())
	}
}

// A whole package goes under one lock (Plan R ruling R11): every version
// gets its tombstone and its delete record, every tag its tag.delete, and
// nothing of the package is left but tombstones.
func TestDeletePackage(t *testing.T) {
	g := npmRig(t)
	g.mustPublishNPM("@corp/lib", "1.0.0")
	g.mustPublishNPM("@corp/lib", "2.0.0-rc.1", "next")
	g.mustPublishNPM("@corp/lib", "1.1.0")
	g.mustPublishNPM("@corp/lib-x", "1.0.0")
	if err := g.svc.Delete(ctx, admin, g.repo, NPMKey("@corp/lib", "1.1.0"), store.TombstoneDelete); err != nil {
		t.Fatal(err)
	}
	g.audit.reset()
	n, err := g.svc.DeletePackage(ctx, admin, g.repo, "@corp/lib")
	if err != nil || n != 2 {
		t.Fatalf("deleted %d, %v", n, err)
	}
	for _, v := range []string{"1.0.0", "2.0.0-rc.1", "1.1.0"} {
		if ok, err := g.svc.Tombstoned(ctx, "tools", NPMKey("@corp/lib", v)); !ok || err != nil {
			t.Errorf("%s: tombstoned %v %v", v, ok, err)
		}
	}
	wantTags(t, g.tags("@corp/lib"), map[string]string{})
	wantTags(t, g.tags("@corp/lib-x"), map[string]string{"latest": "1.0.0"})
	if _, ok := g.held(NPMKey("@corp/lib-x", "1.0.0")); !ok {
		t.Error("another package's version went")
	}
	var deletes int
	for _, c := range g.audit.recorded() {
		if c.action == audit.ActionDelete && c.result == audit.ResultOK {
			deletes++
		}
	}
	wantCalls(t, g.tagCalls(), "tag.delete @corp/lib latest 1.0.0> ok", "tag.delete @corp/lib next 2.0.0-rc.1> ok")
	if deletes != 2 {
		t.Errorf("%d delete records", deletes)
	}
	if _, err := g.svc.DeletePackage(ctx, admin, g.repo, "@corp/lib"); !errors.Is(err, ErrNotFound) {
		t.Errorf("again: %v", err)
	}
	for _, pkg := range []string{"", "a/b", "@corp"} {
		if _, err := g.svc.DeletePackage(ctx, admin, g.repo, pkg); !errors.Is(err, ErrInvalid) {
			t.Errorf("%q: %v", pkg, err)
		}
	}
	p := pypiRig(t)
	p.mustPublishPyPI("demo", "demo-1.0.tar.gz", "1.0")
	if _, err := p.svc.DeletePackage(ctx, admin, p.repo, "demo"); !errors.Is(err, ErrInvalid) {
		t.Errorf("pypi: %v", err)
	}
}

// A held version keeps its whole package (Plan R ruling R11): nothing goes,
// and the refusal is audited; a read_only repo refuses, audited too.
func TestDeletePackageRefusals(t *testing.T) {
	g := npmRig(t)
	g.mustPublishNPM("demo", "1.0.0")
	g.mustPublishNPM("demo", "2.0.0")
	if err := g.svc.Hold(ctx, admin, g.repo, "demo@2.0.0", "legal"); err != nil {
		t.Fatal(err)
	}
	g.audit.reset()
	_, err := g.svc.DeletePackage(ctx, admin, g.repo, "demo")
	var held *HeldError
	if !errors.As(err, &held) || held.Key != "demo@2.0.0" || held.Reason != "legal" {
		t.Fatalf("held: %v", err)
	}
	for _, v := range []string{"1.0.0", "2.0.0"} {
		if _, ok := g.held(NPMKey("demo", v)); !ok {
			t.Errorf("%s went", v)
		}
	}
	wantTags(t, g.tags("demo"), map[string]string{"latest": "1.0.0"})
	calls := g.audit.recorded()
	if len(calls) != 1 || calls[0].result != audit.ResultRefused || calls[0].detail["reason"] != "held" || calls[0].key != "demo" {
		t.Fatalf("audit %+v", calls)
	}
	g.repo.ReadOnly = true
	g.audit.reset()
	if _, err := g.svc.DeletePackage(ctx, admin, g.repo, "demo"); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("read only: %v", err)
	}
	if calls := g.audit.recorded(); len(calls) != 1 || calls[0].detail["reason"] != "read_only" {
		t.Fatalf("audit %+v", calls)
	}
}

// A package's delete is not cut short by a client that leaves once every
// version is checked (Plan Q final review I1): every version goes, and no
// tag is left.
func TestAPackageDeleteIsNotCutShortByACancelledRequest(t *testing.T) {
	g := npmRig(t)
	for _, v := range []string{"1.0.0", "1.1.0", "2.0.0"} {
		g.mustPublishNPM("demo", v)
	}
	if err := g.svc.SetPointer(ctx, ci, g.repo, "demo", "next", "2.0.0"); err != nil {
		t.Fatal(err)
	}
	g.audit.reset()
	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	g.audit.mu.Lock()
	g.audit.honorCtx = true
	g.audit.before = func(c auditCall) {
		if c.action == audit.ActionTagDelete {
			cancel()
		}
	}
	g.audit.mu.Unlock()
	n, err := g.svc.DeletePackage(cctx, admin, g.repo, "demo")
	if err != nil || n != 3 {
		t.Fatalf("deleted %d, %v", n, err)
	}
	for _, v := range []string{"1.0.0", "1.1.0", "2.0.0"} {
		if _, ok := g.held(NPMKey("demo", v)); ok {
			t.Errorf("%s is still there", v)
		}
	}
	wantTags(t, g.tags("demo"), map[string]string{})
}

// A package's delete waits for its package lock, as every write of it.
func TestDeletePackageTakesThePackageLock(t *testing.T) {
	g := npmRig(t)
	g.mustPublishNPM("demo", "1.0.0")
	unlock := g.eng.PackageLock("tools", "demo")
	done := make(chan error, 1)
	go func() { _, err := g.svc.DeletePackage(ctx, admin, g.repo, "demo"); done <- err }()
	if !blocked(done) {
		unlock()
		t.Fatal("the delete did not wait for the package lock")
	}
	unlock()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// Pointer changes never delete a hosted object: a tag set, moved and
// removed, and a version's delete that moves its tags, leave every other
// version as it was.
func TestPointerChangesLeaveTheVersions(t *testing.T) {
	g := npmRig(t)
	g.mustPublishNPM("demo", "1.0.0")
	g.mustPublishNPM("demo", "2.0.0", "next")
	for _, op := range []func() error{
		func() error { return g.svc.SetPointer(ctx, ci, g.repo, "demo", "latest", "2.0.0") },
		func() error { return g.svc.DeletePointer(ctx, ci, g.repo, "demo", "next") },
		func() error { return g.svc.SetPointer(ctx, ci, g.repo, "demo", "old", "1.0.0") },
		func() error { _, err := g.svc.DeleteUnit(ctx, admin, g.repo, "demo@2.0.0"); return err },
	} {
		if err := op(); err != nil {
			t.Fatal(err)
		}
	}
	body, ok := g.held(NPMKey("demo", "1.0.0"))
	if !ok || body != "tarball of demo@1.0.0" {
		t.Fatalf("1.0.0: %q %v", body, ok)
	}
	wantTags(t, g.tags("demo"), map[string]string{"latest": "1.0.0", "old": "1.0.0"})
}

// npm's units are versions, <package>@<version> (Plan R ruling R13): matched
// by the version, kept_last per package, deprecated when the record is,
// protected by a hold first, then by the dist-tags on it, latest first.
func TestNPMUnits(t *testing.T) {
	g := npmRig(t)
	g.mustPublishNPM("@corp/lib", "1.0.0")
	g.mustPublishNPM("@corp/lib", "1.1.0", "next", "beta")
	g.mustPublishNPM("@corp/lib", "2.0.0")
	g.mustPublishNPM("demo", "0.1.0")
	if err := g.svc.SetPointer(ctx, ci, g.repo, "@corp/lib", "latest", "1.1.0"); err != nil {
		t.Fatal(err)
	}
	if err := g.svc.Hold(ctx, admin, g.repo, "demo@0.1.0", "legal"); err != nil {
		t.Fatal(err)
	}
	if err := g.ix.Upsert(indexRow("tools", "stray.txt", "1.0")); err != nil {
		t.Fatal(err)
	}
	units, err := g.svc.Units(ctx, g.repo)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, u := range units {
		got[u.Name] = u.Match + "|" + u.Group + "|" + u.Protected
		if len(u.Keys) != 1 || u.Keys[0].ID.Key != NPMKey(u.Group, u.Match) {
			t.Errorf("%s: keys %+v", u.Name, u.Keys)
		}
	}
	want := map[string]string{
		"@corp/lib@1.0.0": "1.0.0|@corp/lib|",
		"@corp/lib@1.1.0": "1.1.0|@corp/lib|dist-tags: latest, beta, next",
		"@corp/lib@2.0.0": "2.0.0|@corp/lib|",
		"demo@0.1.0":      "0.1.0|demo|hold: legal",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("units\n got %v\nwant %v", got, want)
	}
	src, err := g.svc.source(g.repo)
	if err != nil {
		t.Fatal(err)
	}
	u, err := src.Unit(ctx, g.repo, "@corp/lib@1.1.0")
	if err != nil || u.Protected != "dist-tags: latest, beta, next" || u.Group != "@corp/lib" {
		t.Fatalf("unit %+v %v", u, err)
	}
	for _, name := range []string{"@corp/lib@9.9.9", "@corp/lib", "lib@1.0.0", "a/b@1.0.0"} {
		if _, err := src.Unit(ctx, g.repo, name); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// Retention keeps a dist-tagged version (hosted spec §9.2), and a tag moved
// onto a planned version before the pass reaches it keeps it too: the pass
// reads the tags again under the package lock (Plan R ruling R13).
func TestRetentionKeepsTaggedVersions(t *testing.T) {
	g := npmRig(t, func(r *config.Repo) {
		r.Retention = []config.RetentionRule{{Match: pattern(`.*`)}}
		r.RetentionMaxFraction = 1
	})
	for _, v := range []string{"1.0.0", "1.1.0", "1.2.0"} {
		g.mustPublishNPM("demo", v)
	}
	if err := g.svc.SetPointer(ctx, ci, g.repo, "demo", "latest", "1.2.0"); err != nil {
		t.Fatal(err)
	}
	p, err := g.svc.Plan(ctx, g.repo)
	if err != nil {
		t.Fatal(err)
	}
	decided := map[string]string{}
	var planned Unit
	for _, d := range p.Units {
		decided[d.Name] = d.Reason
		if d.Name == "demo@1.1.0" {
			planned = d.Unit
		}
	}
	if decided["demo@1.2.0"] != "kept: dist-tag: latest" || !strings.HasPrefix(decided["demo@1.1.0"], "delete:") {
		t.Fatalf("plan %v", decided)
	}
	if err := g.svc.SetPointer(ctx, ci, g.repo, "demo", "lts", "1.1.0"); err != nil {
		t.Fatal(err)
	}
	g.audit.reset()
	if _, err := g.svc.deleteUnit(ctx, system, g.repo, planned); !errors.Is(err, ErrTagged) {
		t.Fatalf("a unit tagged since the plan: %v", err)
	}
	if len(g.audit.recorded()) != 0 {
		t.Errorf("audit %+v", g.audit.recorded())
	}
	rep, err := g.svc.Run(ctx, system, g.repo, true)
	if err != nil || rep.Deleted != 1 {
		t.Fatalf("run: %+v %v", rep, err)
	}
	for v, want := range map[string]bool{"1.0.0": false, "1.1.0": true, "1.2.0": true} {
		if _, ok := g.held(NPMKey("demo", v)); ok != want {
			t.Errorf("%s: there %v", v, ok)
		}
	}
	wantTags(t, g.tags("demo"), map[string]string{"latest": "1.2.0", "lts": "1.1.0"})
	// Retention's delete of one key refuses a tagged version too.
	wantErr(t, g.svc.Delete(ctx, system, g.repo, NPMKey("demo", "1.1.0"), store.TombstoneRetention), ErrTagged)
}

// Hold, release and tombstone rm take an npm unit (Plan R ruling R13); the
// tombstone of a version is named by its unit as well as by its key.
func TestNPMUnitOperations(t *testing.T) {
	g := npmRig(t)
	g.mustPublishNPM("@corp/lib", "1.0.0")
	g.mustPublishNPM("@corp/lib", "1.1.0")
	if err := g.svc.Hold(ctx, admin, g.repo, "@corp/lib@1.0.0", "legal"); err != nil {
		t.Fatal(err)
	}
	if _, err := g.svc.DeleteUnit(ctx, admin, g.repo, "@corp/lib@1.0.0"); !errors.Is(err, ErrHeld) {
		t.Fatalf("delete held: %v", err)
	}
	if err := g.svc.Release(ctx, admin, g.repo, "@corp/lib@1.0.0"); err != nil {
		t.Fatal(err)
	}
	if _, err := g.svc.DeleteUnit(ctx, admin, g.repo, "@corp/lib@1.1.0"); err != nil {
		t.Fatal(err)
	}
	if err := g.svc.RemoveTombstone(ctx, admin, g.repo, "@corp/lib@1.1.0"); err != nil {
		t.Fatal(err)
	}
	if ok, _ := g.svc.Tombstoned(ctx, "tools", NPMKey("@corp/lib", "1.1.0")); ok {
		t.Fatal("the tombstone is still there")
	}
	if _, err := g.svc.DeleteUnit(ctx, admin, g.repo, "@corp/lib@1.0.0"); err != nil {
		t.Fatal(err)
	}
	if err := g.svc.RemoveTombstone(ctx, admin, g.repo, NPMKey("@corp/lib", "1.0.0")); err != nil {
		t.Fatal(err)
	}
	if err := g.svc.RemoveTombstone(ctx, admin, g.repo, "@corp/lib@2.0.0"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("no tombstone: %v", err)
	}
}

// npm's pointer target (hosted spec §11): a dist-tag whose version is not a
// live tarball naming it is dangling, which reconcile reports and
// accept-missing removes under the package's lock; the versions stay.
func TestDanglingDistTags(t *testing.T) {
	g := npmRig(t)
	g.mustPublishNPM("@corp/lib", "1.0.0")
	g.mustPublishNPM("@corp/lib", "2.0.0", "next")
	// What a crash between a delete's tags and its object, or a lost
	// tarball, leaves: a tag on a version that is not there.
	p := store.Pointer{Repo: "tools", Kind: store.RecordDistTags, Scope: "@corp/lib", Name: "old", Target: "0.9.0",
		SetAt: g.clock.now(), SetBy: store.Publisher{Actor: "ci-bot"}}
	doc, err := p.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if err := g.st.PutRecord(ctx, p.RecordKey(), doc); err != nil {
		t.Fatal(err)
	}
	if err := g.ix.PutPointer(index.PointerFromRecord(&p)); err != nil {
		t.Fatal(err)
	}
	dangling, err := g.svc.DanglingPointers(ctx, g.repo)
	if err != nil || len(dangling) != 1 || dangling[0].Name != "old" {
		t.Fatalf("dangling %+v %v", dangling, err)
	}
	unlock := g.eng.PackageLock("tools", "@corp/lib")
	done := make(chan error, 1)
	go func() { _, err := g.svc.AcceptMissing(ctx, admin, g.repo); done <- err }()
	if !blocked(done) {
		unlock()
		t.Fatal("accept-missing did not wait for the package lock")
	}
	unlock()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	wantTags(t, g.tags("@corp/lib"), map[string]string{"latest": "1.0.0", "next": "2.0.0"})
	for _, v := range []string{"1.0.0", "2.0.0"} {
		if _, ok := g.held(NPMKey("@corp/lib", v)); !ok {
			t.Errorf("%s went", v)
		}
	}
}

// latest moves to the version the format's LatestOf picks (Plan R ruling
// R9): the hosted package knows no version order. Without one, a delete of
// latest's version is the format's mistake, refused before anything is
// audited, and so is a pick of a version the package does not have; a
// version latest is not on goes without one.
func TestLatestMovesByTheFormatsOrder(t *testing.T) {
	g := npmRig(t)
	for _, v := range []string{"1.0.0", "1.1.0", "2.0.0"} {
		g.mustPublishNPM("demo", v)
	}
	if err := g.svc.SetPointer(ctx, ci, g.repo, "demo", "latest", "2.0.0"); err != nil {
		t.Fatal(err)
	}
	var asked []string
	g.svc.SetLatestOf(config.FormatNPM, func(vs []string) string { asked = append([]string(nil), vs...); return "1.0.0" })
	if _, err := g.svc.DeleteUnit(ctx, admin, g.repo, "demo@2.0.0"); err != nil {
		t.Fatal(err)
	}
	sort.Strings(asked)
	if !reflect.DeepEqual(asked, []string{"1.0.0", "1.1.0"}) {
		t.Errorf("LatestOf was asked %v", asked)
	}
	wantTags(t, g.tags("demo"), map[string]string{"latest": "1.0.0"})

	g.svc.SetLatestOf(config.FormatNPM, func([]string) string { return "9.9.9" })
	g.audit.reset()
	if _, err := g.svc.DeleteUnit(ctx, admin, g.repo, "demo@1.0.0"); !errors.Is(err, ErrInternal) {
		t.Fatalf("a pick the package does not have: %v", err)
	}
	g.svc.SetLatestOf(config.FormatNPM, nil)
	wantErr(t, g.svc.Delete(ctx, admin, g.repo, NPMKey("demo", "1.0.0"), store.TombstoneDelete), ErrInternal)
	if _, ok := g.held(NPMKey("demo", "1.0.0")); !ok || len(g.audit.recorded()) != 0 {
		t.Fatalf("held %v, audit %+v", ok, g.audit.recorded())
	}
	if _, err := g.svc.DeleteUnit(ctx, admin, g.repo, "demo@1.1.0"); err != nil {
		t.Fatalf("a version latest is not on: %v", err)
	}
}

// A client that leaves once the publish record is written does not stop
// the tags' records (Plan R ruling R38, review 1 M3): they are written
// under context.WithoutCancel, as the commit is, and the version is
// published with its tags rather than refused as an unwritable audit log.
func TestAPublishAuditsItsTagsAfterTheClientLeft(t *testing.T) {
	g := npmRig(t)
	g.audit.honorCtx = true
	c, cancel := context.WithCancel(ctx)
	defer cancel()
	g.audit.before = func(call auditCall) {
		if call.action == audit.ActionPublish && call.result == audit.ResultOK {
			cancel()
		}
	}
	u := g.npmUpload("demo", "1.0.0", "t")
	u.Tags = []string{"beta"}
	if _, err := g.svc.Publish(c, u); err != nil {
		t.Fatalf("publish: %v", err)
	}
	g.audit.before = nil
	if _, ok := g.held(u.Key); !ok {
		t.Fatal("the version is not there")
	}
	wantTags(t, g.tags("demo"), map[string]string{"beta": "1.0.0", "latest": "1.0.0"})
	for _, call := range g.audit.recorded() {
		if call.action == audit.ActionPublishFailed {
			t.Fatalf("publish.failed recorded: %+v", call)
		}
	}
	wantCalls(t, g.tagCalls(), "tag.set demo beta >1.0.0 ok", "tag.set demo latest >1.0.0 ok")
}

// oneTagFailing fails the tag.set record of one tag, as an audit log that
// fills up between two records does.
type oneTagFailing struct {
	*fakeAuditor
	tag string
}

func (a oneTagFailing) Audit(ctx context.Context, c authz.Caller, action, repo, key, result string, detail map[string]any) error {
	if action == audit.ActionTagSet && result == audit.ResultOK && detail["tag"] == a.tag {
		return authz.ErrAuditUnavailable
	}
	return a.fakeAuditor.Audit(ctx, c, action, repo, key, result, detail)
}

// publishFailedTags is the tags named by the one publish.failed record.
func (g *rig) publishFailedTags() any {
	g.t.Helper()
	var out []any
	for _, c := range g.audit.recorded() {
		if c.action == audit.ActionPublishFailed {
			out = append(out, c.detail["tags"])
		}
	}
	if len(out) != 1 {
		g.t.Fatalf("publish.failed records: %v", out)
	}
	return out[0]
}

// publish.failed names the tags audited as set to the version that was not
// published (Plan R ruling R39, review 1 M4), so that the log never shows a
// tag moved to a version that does not exist without the record that says
// so: those audited before the one that could not be, or all of them when
// the commit failed after their records.
func TestPublishFailedNamesTheAuditedTags(t *testing.T) {
	g := npmRig(t)
	svc, err := New(Deps{Config: g.cfg, Store: g.st, Index: g.ix, Engine: g.eng, Audit: oneTagFailing{g.audit, "latest"}, Now: g.clock.now})
	if err != nil {
		t.Fatal(err)
	}
	svc.SetLatestOf(config.FormatNPM, testLatestOf)
	u := g.npmUpload("demo", "1.0.0", "t")
	u.Tags = []string{"beta"}
	_, err = svc.Publish(ctx, u)
	wantErr(t, err, ErrUnaudited)
	if got := g.publishFailedTags(); !reflect.DeepEqual(got, []string{"beta"}) {
		t.Fatalf("publish.failed tags %#v", got)
	}

	// The commit fails after every tag was audited: "demo/-" is a file, so
	// nothing can be stored under it.
	g = npmRig(t)
	if err := os.MkdirAll(filepath.Dir(g.objectPath("demo/-")), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(g.objectPath("demo/-"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	u = g.npmUpload("demo", "1.0.0", "t")
	u.Tags = []string{"beta"}
	if _, err := g.svc.Publish(ctx, u); err == nil {
		t.Fatal("published under a file")
	}
	wantCalls(t, g.tagCalls(), "tag.set demo beta >1.0.0 ok", "tag.set demo latest >1.0.0 ok")
	if got := g.publishFailedTags(); !reflect.DeepEqual(got, []string{"beta", "latest"}) {
		t.Fatalf("publish.failed tags %#v", got)
	}
}

// A package's delete that stops part way says what went (Plan R ruling
// R36, review 1 M1): its error is a *PartialError that counts the versions
// deleted and the tags removed, keeps the kind of what stopped it, and says
// that running it again finishes it; run again, it does.
func TestAPackageDeleteThatStopsPartWaySaysWhatWent(t *testing.T) {
	g := npmRig(t)
	for _, v := range []string{"1.0.0", "1.1.0", "1.2.0"} {
		g.mustPublishNPM("demo", v)
	}
	g.audit.reset()
	deletes := 0
	g.audit.mu.Lock()
	g.audit.before = func(c auditCall) {
		if c.action == audit.ActionDelete && c.result == audit.ResultOK {
			if deletes++; deletes == 1 {
				g.audit.failing(audit.ResultOK, true)
			}
		}
	}
	g.audit.mu.Unlock()
	n, err := g.svc.DeletePackage(ctx, admin, g.repo, "demo")
	g.audit.mu.Lock()
	g.audit.before = nil
	g.audit.mu.Unlock()
	g.audit.failing(audit.ResultOK, false)
	wantErr(t, err, ErrUnaudited)
	var partial *PartialError
	if n != 1 || !errors.As(err, &partial) || partial.Deleted != 1 || partial.Total != 3 || partial.Tags != 1 {
		t.Fatalf("deleted %d, %v (%+v)", n, err, partial)
	}
	if !strings.Contains(err.Error(), "1 of the 3 versions of demo was deleted") || !strings.Contains(err.Error(), "running it again finishes it") {
		t.Fatalf("error %q", err)
	}
	if rows, _ := g.svc.Rows(ctx, "tools", "demo"); len(rows) != 2 {
		t.Fatalf("%d versions left", len(rows))
	}
	n, err = g.svc.DeletePackage(ctx, admin, g.repo, "demo")
	if err != nil || n != 2 {
		t.Fatalf("again: %d, %v", n, err)
	}
	// A delete refused before anything went is no partial one.
	g.mustPublishNPM("demo", "2.0.0")
	g.audit.failing(audit.ResultOK, true)
	_, err = g.svc.DeletePackage(ctx, admin, g.repo, "demo")
	g.audit.failing(audit.ResultOK, false)
	wantErr(t, err, ErrUnaudited)
	if errors.As(err, &partial) {
		t.Fatalf("partial: %v", err)
	}
}

// caseInsensitive reports whether the filesystem of the test's temporary
// directories folds case, as macOS's does by default.
func caseInsensitive(t *testing.T) bool {
	t.Helper()
	d := t.TempDir()
	if err := os.WriteFile(filepath.Join(d, "a"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := os.Stat(filepath.Join(d, "A"))
	return err == nil
}

// A dist-tag that differs from another tag of its package only by ASCII
// case is refused, audited (Plan R ruling R37, review 1 M2): the index
// tells LATEST from latest, a case-insensitive filesystem keeps one record
// for both, and a write-level `npm dist-tag rm demo LATEST` would remove
// latest's record behind the index's back. A publish that asks for one is
// refused too, and nothing it names changes.
func TestTagsThatDifferOnlyByCaseAreRefused(t *testing.T) {
	g := npmRig(t)
	g.mustPublishNPM("demo", "1.0.0")
	g.mustPublishNPM("demo", "2.0.0", "latest")
	if err := g.svc.SetPointer(ctx, ci, g.repo, "demo", "beta", "1.0.0"); err != nil {
		t.Fatal(err)
	}
	g.audit.reset()
	for _, name := range []string{"LATEST", "Beta"} {
		err := g.svc.SetPointer(ctx, ci, g.repo, "demo", name, "1.0.0")
		wantErr(t, err, ErrInvalid)
		if !strings.Contains(err.Error(), "only by case") {
			t.Errorf("%s: %v", name, err)
		}
	}
	u := g.npmUpload("demo", "3.0.0", "t")
	u.Tags = []string{"BETA"}
	_, err := g.svc.Publish(ctx, u)
	wantErr(t, err, ErrInvalid)
	if _, ok := g.held(u.Key); ok {
		t.Error("the version was published")
	}
	calls := g.audit.recorded()
	if len(calls) != 3 {
		t.Fatalf("audit %+v", calls)
	}
	for i, want := range []string{audit.ActionTagSet, audit.ActionTagSet, audit.ActionPublish} {
		if c := calls[i]; c.action != want || c.result != audit.ResultRefused || c.detail["reason"] != "tag case" {
			t.Errorf("record %d: %+v", i, c)
		}
	}
	// The removal of LATEST finds latest's record on a case-insensitive
	// filesystem, which pointerTarget refuses as another tag's; on any
	// other there is no such tag. latest stays either way.
	err = g.svc.DeletePointer(ctx, ci, g.repo, "demo", "LATEST")
	if caseInsensitive(t) {
		wantErr(t, err, ErrInvalid)
	} else {
		wantErr(t, err, ErrNotFound)
	}
	wantTags(t, g.tags("demo"), map[string]string{"latest": "2.0.0", "beta": "1.0.0"})
}

// pointerTarget refuses a record whose pointer is not the one asked for
// (Plan R ruling R37): what a case-insensitive filesystem answers for
// another spelling of a tag, made here by hand on any filesystem.
func TestPointerTargetRefusesAnotherTagsRecord(t *testing.T) {
	g := npmRig(t)
	g.mustPublishNPM("demo", "1.0.0")
	p := &store.Pointer{Repo: "tools", Kind: store.RecordDistTags, Scope: "demo", Name: "Odd", Target: "1.0.0",
		SetAt: g.clock.now(), SetBy: store.Publisher{Actor: "ci-bot"}}
	doc, err := p.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if err := g.st.PutRecord(ctx, store.PointerKey("tools", store.RecordDistTags, "demo", "odd"), doc); err != nil {
		t.Fatal(err)
	}
	g.audit.reset()
	wantErr(t, g.svc.SetPointer(ctx, ci, g.repo, "demo", "odd", "1.0.0"), ErrInvalid)
	wantErr(t, g.svc.DeletePointer(ctx, ci, g.repo, "demo", "odd"), ErrInvalid)
	calls := g.audit.recorded()
	if len(calls) != 2 || calls[0].result != audit.ResultRefused || calls[1].result != audit.ResultRefused ||
		calls[0].detail["reason"] != "tag case" || calls[1].detail["reason"] != "tag case" {
		t.Fatalf("audit %+v", calls)
	}
}

// A tag that is npm's latest under ASCII case folding but is not latest is
// refused, audited "tag case" (Plan R ruling R43, re-review 1 I1), and so is
// a publish whose tags differ only by case among themselves: the case check
// runs over the whole change set, the tags asked for and the automatic
// latest, not only over the tags the index holds. Before the ruling, a
// package's first publish tagged LATEST set LATEST and latest together (one
// record on a case-insensitive filesystem), and every later publish with the
// default tag latest was refused.
func TestAFirstPublishTaggedLATESTIsRefused(t *testing.T) {
	g := npmRig(t)
	sets := [][]string{{"LATEST"}, {"Latest"}, {"lAtEsT"}, {"next", "NEXT"}, {"beta", "latest", "Beta"}}
	for _, tags := range sets {
		u := g.npmUpload("demo", "1.0.0", "t")
		u.Tags = tags
		_, err := g.svc.Publish(ctx, u)
		wantErr(t, err, ErrInvalid)
		if !strings.Contains(err.Error(), "only by case") {
			t.Errorf("%v: %v", tags, err)
		}
		if _, ok := g.held(u.Key); ok {
			t.Fatalf("%v: the version was published", tags)
		}
	}
	for _, n := range []string{"latest", "LATEST", "next", "NEXT"} {
		if _, err := g.st.GetRecord(ctx, store.PointerKey("tools", store.RecordDistTags, "demo", n)); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("the record of %s: %v", n, err)
		}
	}
	calls := g.audit.recorded()
	if len(calls) != len(sets) {
		t.Fatalf("audit %+v", calls)
	}
	for i, c := range calls {
		if c.action != audit.ActionPublish || c.result != audit.ResultRefused || c.detail["reason"] != "tag case" {
			t.Errorf("record %d: %+v", i, c)
		}
	}
	// The package is published with latest, and a dist-tag add of a case
	// of latest is refused as well, before the index is read.
	g.mustPublishNPM("demo", "1.0.0")
	g.audit.reset()
	for _, name := range []string{"LATEST", "Latest"} {
		err := g.svc.SetPointer(ctx, ci, g.repo, "demo", name, "1.0.0")
		wantErr(t, err, ErrInvalid)
		if !strings.Contains(err.Error(), "only by case from the tag latest") {
			t.Errorf("%s: %v", name, err)
		}
	}
	calls = g.audit.recorded()
	if len(calls) != 2 || calls[0].detail["reason"] != "tag case" || calls[1].detail["reason"] != "tag case" {
		t.Fatalf("audit %+v", calls)
	}
	// Every later publish with the default tag moves latest as it should.
	g.mustPublishNPM("demo", "2.0.0", "latest")
	g.mustPublishNPM("demo", "3.0.0", "next")
	wantTags(t, g.tags("demo"), map[string]string{"latest": "2.0.0", "next": "3.0.0"})
}

// A retag of an empty or invalid package name is refused with ErrInternal
// (Plan R review I1): retagPlan and taggedLocked check the package before
// reading the index.
func TestRetagRefusesAnInvalidPackage(t *testing.T) {
	g := npmRig(t)
	g.mustPublishNPM("demo", "1.0.0")
	_, err := g.svc.retagPlan(ctx, g.repo, store.RecordDistTags, "", map[string]bool{"1.0.0": true})
	wantErr(t, err, ErrInternal)
	if !strings.Contains(err.Error(), "is not an npm package") {
		t.Errorf("retagPlan: %v", err)
	}
	_, err = g.svc.taggedLocked(g.repo, "", map[string]bool{"1.0.0": true})
	wantErr(t, err, ErrInternal)
	if !strings.Contains(err.Error(), "is not an npm package") {
		t.Errorf("taggedLocked: %v", err)
	}
}

// A delete whose index went stale between its first check and the package
// lock refuses without changing any tag (Plan R final review M1): the
// retag and the retention's tag check read the index under the lock, and
// ask for it there again, as SetPointer and Publish do.
func TestARetagWaitsForTheIndexUnderTheLock(t *testing.T) {
	g := npmRig(t)
	g.mustPublishNPM("demo", "1.0.0")
	g.mustPublishNPM("demo", "2.0.0", "latest")
	if err := g.svc.SetPointer(ctx, ci, g.repo, "demo", "beta", "2.0.0"); err != nil {
		t.Fatal(err)
	}
	g.audit.reset()
	unlock := g.eng.PackageLock("tools", "demo")
	done := make(chan error, 1)
	go func() { done <- g.svc.Delete(ctx, admin, g.repo, NPMKey("demo", "2.0.0"), store.TombstoneDelete) }()
	if !blocked(done) {
		unlock()
		t.Fatalf("the delete did not wait for the package lock: %v", <-done)
	}
	if err := g.ix.MarkHostedStale(); err != nil {
		unlock()
		t.Fatal(err)
	}
	unlock()
	wantErr(t, <-done, ErrIndexNotReady)
	if _, err := g.svc.DeleteUnit(ctx, admin, g.repo, "demo@2.0.0"); !errors.Is(err, ErrIndexNotReady) {
		t.Errorf("delete unit: %v", err)
	}
	if _, err := g.svc.taggedLocked(g.repo, "demo", map[string]bool{"2.0.0": true}); !errors.Is(err, ErrIndexNotReady) {
		t.Errorf("taggedLocked: %v", err)
	}
	if calls := g.audit.recorded(); len(calls) != 0 {
		t.Errorf("audit %+v", calls)
	}
	if _, ok := g.held(NPMKey("demo", "2.0.0")); !ok {
		t.Fatal("the version went")
	}
	if cleared, err := g.svc.Resync(ctx); !cleared || err != nil {
		t.Fatalf("resync: %v %v", cleared, err)
	}
	wantTags(t, g.tags("demo"), map[string]string{"latest": "2.0.0", "beta": "2.0.0"})
}

// A LatestOf that picks nothing while versions are left is the format's
// mistake (Plan R Task 8 review, minor): latest would go with versions
// still there, so the delete is ErrInternal before anything is audited,
// as an unknown pick is, and nothing changes.
func TestALatestOfThatPicksNothingIsInternal(t *testing.T) {
	g := npmRig(t)
	g.mustPublishNPM("demo", "1.0.0")
	g.mustPublishNPM("demo", "2.0.0", "latest")
	g.svc.SetLatestOf(config.FormatNPM, func([]string) string { return "" })
	g.audit.reset()
	_, err := g.svc.retagPlan(ctx, g.repo, store.RecordDistTags, "demo", map[string]bool{"2.0.0": true})
	wantErr(t, err, ErrInternal)
	wantErr(t, g.svc.Delete(ctx, admin, g.repo, NPMKey("demo", "2.0.0"), store.TombstoneDelete), ErrInternal)
	if _, err := g.svc.DeleteUnit(ctx, admin, g.repo, "demo@2.0.0"); !errors.Is(err, ErrInternal) {
		t.Errorf("delete unit: %v", err)
	}
	if calls := g.audit.recorded(); len(calls) != 0 {
		t.Errorf("audit %+v", calls)
	}
	if _, ok := g.held(NPMKey("demo", "2.0.0")); !ok {
		t.Fatal("the version went")
	}
	wantTags(t, g.tags("demo"), map[string]string{"latest": "2.0.0"})
	// The last version: latest goes with it, as "" says.
	if _, err := g.svc.DeleteUnit(ctx, admin, g.repo, "demo@1.0.0"); err != nil {
		t.Fatal(err)
	}
	if _, err := g.svc.DeleteUnit(ctx, admin, g.repo, "demo@2.0.0"); err != nil {
		t.Fatal(err)
	}
	wantTags(t, g.tags("demo"), map[string]string{})
}

// A package holds at most maxPackageTags dist-tags (Plan R final review
// I1): a new tag past it is refused, audited "too many tags", by a dist-tag
// add and by a publish, whose tag and automatic latest count; a tag that is
// there already still moves, and a publish that moves one goes through.
func TestAPackageHoldsAtMostItsTags(t *testing.T) {
	defer func(n int) { maxPackageTags = n }(maxPackageTags)
	maxPackageTags = 3
	g := npmRig(t)
	g.mustPublishNPM("demo", "1.0.0")
	g.mustPublishNPM("demo", "2.0.0", "a")
	if err := g.svc.SetPointer(ctx, ci, g.repo, "demo", "b", "1.0.0"); err != nil {
		t.Fatal(err)
	}
	g.audit.reset()
	err := g.svc.SetPointer(ctx, ci, g.repo, "demo", "c", "1.0.0")
	wantErr(t, err, ErrTooManyTags)
	wantErr(t, err, ErrInvalid)
	var many *TooManyTagsError
	if !errors.As(err, &many) || many.Package != "demo" || many.Limit != 3 ||
		err.Error() != "hosted: demo has 3 dist-tags, the most a hosted npm package holds: remove one first" {
		t.Fatalf("error %v", err)
	}
	// A tag there already moves, latest too.
	if err := g.svc.SetPointer(ctx, ci, g.repo, "demo", "b", "2.0.0"); err != nil {
		t.Fatal(err)
	}
	if err := g.svc.SetPointer(ctx, ci, g.repo, "demo", "latest", "2.0.0"); err != nil {
		t.Fatal(err)
	}
	// A publish that would add a tag is refused before its commit; one that
	// moves a tag there already is published.
	u := g.npmUpload("demo", "3.0.0", "t")
	u.Tags = []string{"d"}
	_, err = g.svc.Publish(ctx, u)
	wantErr(t, err, ErrTooManyTags)
	if _, ok := g.held(u.Key); ok {
		t.Fatal("the version was published")
	}
	g.mustPublishNPM("demo", "3.0.0", "a")
	wantTags(t, g.tags("demo"), map[string]string{"latest": "2.0.0", "a": "3.0.0", "b": "2.0.0"})
	var refusals []string
	for _, c := range g.audit.recorded() {
		if c.result == audit.ResultRefused {
			refusals = append(refusals, c.action+" "+c.key+" "+c.detail["reason"].(string))
		}
	}
	if want := []string{"tag.set demo too many tags", "publish demo/-/demo-3.0.0.tgz too many tags"}; !reflect.DeepEqual(refusals, want) {
		t.Fatalf("refusals %q, want %q", refusals, want)
	}
	// A first publish counts the latest it is given: beta and latest are
	// two new tags past a cap of one.
	maxPackageTags = 1
	u = g.npmUpload("fresh", "1.0.0", "t")
	u.Tags = []string{"beta"}
	_, err = g.svc.Publish(ctx, u)
	wantErr(t, err, ErrTooManyTags)
	if _, err := g.svc.Publish(ctx, g.npmUpload("fresh", "1.0.0", "t")); err != nil {
		t.Fatal(err)
	}
}

// pointerReads records how a package's pointers are read.
type pointerReads struct {
	Index
	limits   *[]int
	unbounds *[]string
}

func (p pointerReads) Pointers(repo, kind, scope string) ([]index.Pointer, error) {
	*p.unbounds = append(*p.unbounds, scope)
	return p.Index.Pointers(repo, kind, scope)
}

func (p pointerReads) PackagePointers(repo, kind, scope string, limit int) ([]index.Pointer, error) {
	*p.limits = append(*p.limits, limit)
	return p.Index.PackagePointers(repo, kind, scope, limit)
}

// The reads of one package's dist-tags that a page, a _rev, a tag change,
// a retag and retention make are bounded, maxPackageTags+1 rows (Plan R
// final review I1); a package over the bound, possible only from records
// written before it, is given its first maxPackageTags by name, and is
// logged once.
func TestAPackagesTagsAreReadBounded(t *testing.T) {
	defer func(n int) { maxPackageTags = n }(maxPackageTags)
	maxPackageTags = 5
	g := npmRig(t)
	g.mustPublishNPM("demo", "1.0.0")
	g.mustPublishNPM("demo", "2.0.0")
	for _, name := range []string{"a", "b", "c", "d"} {
		if err := g.svc.SetPointer(ctx, ci, g.repo, "demo", name, "2.0.0"); err != nil {
			t.Fatal(err)
		}
	}
	maxPackageTags = 3
	var limits []int
	var unbounds []string
	g.svc.d.Index = pointerReads{Index: g.ix, limits: &limits, unbounds: &unbounds}
	var logged strings.Builder
	g.svc.log = slog.New(slog.NewTextHandler(&logged, nil))
	for range 2 {
		ps, err := g.svc.Pointers(ctx, "tools", "demo")
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, p := range ps {
			names = append(names, p.Name)
		}
		if want := []string{"a", "b", "c"}; !reflect.DeepEqual(names, want) {
			t.Fatalf("pointers %v, want %v", names, want)
		}
	}
	if n := strings.Count(logged.String(), "more dist-tags than a package holds"); n != 1 {
		t.Errorf("logged %d times:\n%s", n, logged.String())
	}
	// A tag there already moves; the retention's check and a delete's
	// retag read bounded as well.
	if err := g.svc.SetPointer(ctx, ci, g.repo, "demo", "a", "1.0.0"); err != nil {
		t.Fatal(err)
	}
	if _, err := g.svc.taggedLocked(g.repo, "demo", map[string]bool{"1.0.0": true}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.svc.retagPlan(ctx, g.repo, store.RecordDistTags, "demo", map[string]bool{"1.0.0": true}); err != nil {
		t.Fatal(err)
	}
	if len(unbounds) != 0 {
		t.Errorf("unbounded reads of %q", unbounds)
	}
	if len(limits) < 5 {
		t.Errorf("bounded reads %v", limits)
	}
	for _, l := range limits {
		if l != 4 {
			t.Errorf("a read of %d rows, want 4", l)
		}
	}
}
