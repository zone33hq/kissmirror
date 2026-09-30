package hosted

import (
	"errors"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/audit"
	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/store"
)

// setPackage rewrites the package a stored object's record names, as a
// record written under another name would (by an older version, or a format
// that named the lock wrongly before Plan Q ruling Q3).
func (g *rig) setPackage(key, pkg string) {
	g.t.Helper()
	if err := g.eng.UpdateHosted(ctx, g.id(key), func(m *store.Meta) error {
		m.Record.Package = pkg
		return nil
	}); err != nil {
		g.t.Fatal(err)
	}
}

// blocked reports whether done stays empty for a moment: the call behind it
// is waiting for a lock.
func blocked(done <-chan error) bool {
	select {
	case <-done:
		return false
	case <-time.After(100 * time.Millisecond):
		return true
	}
}

func (a *fakeAuditor) setBefore(f func(auditCall)) {
	a.mu.Lock()
	a.before = f
	a.mu.Unlock()
}

// A delete and a hold take the lock of the package the record names, read
// once to know which lock to take and again under it (Plan P carry-over b,
// Plan Q ruling Q3): a record rewritten under another package's lock while
// they waited is changed under that lock, never under the stale one.
func TestAChangeRelocksWhenThePackageChangedWhileItWaited(t *testing.T) {
	for _, op := range []struct {
		name string
		run  func(g *rig) error
		done func(g *rig) bool
	}{
		{"delete", func(g *rig) error { return g.svc.Delete(ctx, ci, g.repo, "k", store.TombstoneDelete) },
			func(g *rig) bool { _, there := g.held("k"); return !there }},
		{"hold", func(g *rig) error { return g.svc.Hold(ctx, admin, g.repo, "k", "incident") },
			func(g *rig) bool { m, _ := g.st.Stat(ctx, g.id("k")); return m.Record.Hold != nil }},
	} {
		t.Run(op.name, func(t *testing.T) {
			g := newRig(t)
			g.mustPublish("k", "bytes")
			g.setPackage("k", "old")
			unlockOld := g.eng.PackageLock("tools", "old")
			done := make(chan error, 1)
			go func() { done <- op.run(g) }()
			if !blocked(done) {
				unlockOld()
				t.Fatal("the change did not wait for the lock its record names")
			}
			// The record moves to "k" under k's lock, which the test keeps.
			unlockNew := g.eng.PackageLock("tools", "k")
			g.setPackage("k", "k")
			unlockOld()
			if !blocked(done) || op.done(g) {
				unlockNew()
				t.Fatal("the change went through under the stale lock, while the record's package was locked")
			}
			unlockNew()
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if !op.done(g) {
				t.Fatal("the change was not made")
			}
		})
	}
}

// A package that changes again under the second lock is ErrChanged: nothing
// is changed, and no lock is left held.
func TestAChangeFailsWhenThePackageChangesTwice(t *testing.T) {
	g := newRig(t)
	g.mustPublish("k", "bytes")
	g.setPackage("k", "p1")
	unlock1 := g.eng.PackageLock("tools", "p1")
	done := make(chan error, 1)
	go func() { done <- g.svc.Delete(ctx, ci, g.repo, "k", store.TombstoneDelete) }()
	if !blocked(done) {
		t.Fatal("the delete did not wait")
	}
	unlock2 := g.eng.PackageLock("tools", "p2")
	g.setPackage("k", "p2")
	unlock1()
	if !blocked(done) {
		t.Fatal("the delete did not wait for p2")
	}
	g.setPackage("k", "p3")
	unlock2()
	wantErr(t, <-done, ErrChanged)
	if _, there := g.held("k"); !there {
		t.Fatal("deleted")
	}
	for _, p := range []string{"p1", "p2", "p3"} {
		g.eng.PackageLock("tools", p)()
	}
}

// The files of a PyPI version are one unit, and a change of the unit takes
// its package lock once for all of them (Plan P carry-over c, Plan Q ruling
// Q4): from the first file's retention.delete record to the last file's
// removal nobody else takes the project's lock, so a hold asked for in the
// middle lands before the unit or after it, never between two of its files.
func TestARetentionDeleteOfAUnitHoldsItsLockOnce(t *testing.T) {
	g := pypiRig(t, func(r *config.Repo) {
		r.Retention = []config.RetentionRule{{KeepDays: 1}}
		r.RetentionMaxFraction = 1
	})
	g.clock.advance(-30 * 24 * time.Hour)
	g.mustPublishPyPI("demo", "demo-1.0.tar.gz", "1.0")
	g.mustPublishPyPI("demo", "demo-1.0-py3-none-any.whl", "1.0")
	g.clock.advance(30 * 24 * time.Hour)

	lockTaken := make(chan struct{})
	holdDone := make(chan error, 1)
	deletes := 0
	g.audit.setBefore(func(c auditCall) {
		if c.action != audit.ActionRetentionDelete || c.result != audit.ResultOK {
			return
		}
		deletes++
		switch deletes {
		case 1:
			go func() {
				g.eng.PackageLock("tools", "demo")()
				close(lockTaken)
			}()
			go func() { holdDone <- g.svc.Hold(ctx, admin, g.repo, "demo==1.0", "legal") }()
		case 2:
			select {
			case <-lockTaken:
				t.Error("the project's lock was free between two files of the unit")
			case err := <-holdDone:
				t.Errorf("a hold landed between two files of the unit: %v", err)
			case <-time.After(100 * time.Millisecond):
			}
		}
	})
	rep, err := g.svc.Run(ctx, system, g.repo, false)
	g.audit.setBefore(nil)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Deleted != 1 || rep.Keys != 2 || deletes != 2 {
		t.Fatalf("report %+v, %d delete records", rep, deletes)
	}
	<-lockTaken
	wantErr(t, <-holdDone, ErrNotFound)
	for _, f := range []string{"demo-1.0.tar.gz", "demo-1.0-py3-none-any.whl"} {
		if _, there := g.held("files/demo/" + f); there {
			t.Errorf("%s kept", f)
		}
	}
}

// Every file of a unit is looked at under its lock before the first goes: a
// hold on any file, or a file published into the version since the plan,
// skips the whole unit, and nothing of it is deleted (Plan P carry-over c).
func TestAUnitIsDeletedWholeOrNotAtAll(t *testing.T) {
	g := pypiRig(t, func(r *config.Repo) {
		r.Retention = []config.RetentionRule{{KeepDays: 1}}
		r.RetentionMaxFraction = 1
	})
	g.clock.advance(-30 * 24 * time.Hour)
	g.mustPublishPyPI("demo", "demo-1.0.tar.gz", "1.0")
	g.mustPublishPyPI("demo", "demo-1.0-py3-none-any.whl", "1.0")
	g.clock.advance(30 * 24 * time.Hour)
	p, err := g.svc.Plan(ctx, g.repo)
	if err != nil || len(p.Units) != 1 || !p.Units[0].Delete {
		t.Fatalf("plan %+v %v", p, err)
	}
	unit := p.Units[0].Unit

	// A hold on the last file in key order only, as a hold of one file
	// would leave it.
	last := g.id("files/demo/demo-1.0.tar.gz")
	if err := g.eng.UpdateHosted(ctx, last, func(m *store.Meta) error {
		m.Record.Hold = &store.Hold{By: "alice", At: g.clock.now(), Reason: "legal"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	n, err := g.svc.deleteUnit(ctx, system, g.repo, unit)
	wantErr(t, err, ErrHeld)
	if n != 0 {
		t.Fatalf("%d deleted", n)
	}
	for _, f := range []string{"demo-1.0.tar.gz", "demo-1.0-py3-none-any.whl"} {
		if _, there := g.held("files/demo/" + f); !there {
			t.Fatalf("%s deleted while another file of its version is held", f)
		}
	}
	if err := g.eng.UpdateHosted(ctx, last, func(m *store.Meta) error { m.Record.Hold = nil; return nil }); err != nil {
		t.Fatal(err)
	}

	// A file published into the version since the plan.
	g.mustPublishPyPI("demo", "demo-1.0-cp312-cp312-win_amd64.whl", "1.0")
	n, err = g.svc.deleteUnit(ctx, system, g.repo, unit)
	wantErr(t, err, ErrChanged)
	if n != 0 {
		t.Fatalf("%d deleted", n)
	}
	for _, c := range g.audit.recorded() {
		if c.action == audit.ActionRetentionDelete {
			t.Fatalf("audited %+v", c)
		}
	}

	// The same pass, planned again, takes all three.
	rep, err := g.svc.Run(ctx, system, g.repo, false)
	if err != nil || rep.Deleted != 1 || rep.Keys != 3 {
		t.Fatalf("report %+v %v", rep, err)
	}
	var deleted []string
	for _, c := range g.audit.recorded() {
		if c.action == audit.ActionRetentionDelete {
			deleted = append(deleted, c.key)
		}
	}
	if len(deleted) != 3 {
		t.Fatalf("one retention.delete record per file: %v", deleted)
	}
}

// A hold, a release and a yank of a unit whose files' records name two
// packages change nothing: that is no unit this version wrote.
func TestAUnitOfTwoPackagesIsRefused(t *testing.T) {
	g := pypiRig(t)
	g.mustPublishPyPI("demo", "demo-1.0.tar.gz", "1.0")
	g.mustPublishPyPI("demo", "demo-1.0-py3-none-any.whl", "1.0")
	g.setPackage("files/demo/demo-1.0.tar.gz", "other")
	g.audit.reset()
	err := g.svc.Hold(ctx, admin, g.repo, "demo==1.0", "x")
	wantErr(t, err, ErrInternal)
	if errors.Is(err, ErrHeld) || len(g.audit.recorded()) != 0 {
		t.Fatalf("audit %+v", g.audit.recorded())
	}
}
