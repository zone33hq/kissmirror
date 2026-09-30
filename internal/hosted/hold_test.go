package hosted

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/audit"
	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/store"
)

// A hold is audited first and written into the sidecar and the row; the
// plan keeps the unit and says why; a release lifts it (hosted spec §9.5).
func TestHoldAndRelease(t *testing.T) {
	g := retentionRig(t, config.RetentionRule{KeepDays: 1})
	g.publishAt("dir/app.tgz", 30)
	g.audit.reset()

	if err := g.svc.Hold(ctx, admin, g.repo, "dir/app.tgz", "  incident 42  "); err != nil {
		t.Fatal(err)
	}
	m, err := g.st.Stat(ctx, g.id("dir/app.tgz"))
	if err != nil || m.Record.Hold == nil || m.Record.Hold.Reason != "incident 42" || m.Record.Hold.By != "alice" ||
		!m.Record.Hold.At.Equal(g.clock.now()) {
		t.Fatalf("sidecar %+v %v", m.Record, err)
	}
	if row, _, _ := g.ix.Get("tools", store.HostedUpstream, "dir/app.tgz"); row.Hold != "incident 42" {
		t.Errorf("row hold %q", row.Hold)
	}
	p, _ := g.svc.Plan(ctx, g.repo)
	if d := p.Units[0]; d.Delete || d.Reason != "kept: hold: incident 42" {
		t.Errorf("plan %+v", d)
	}
	calls := g.audit.recorded()
	if len(calls) != 1 || calls[0].action != audit.ActionHold || calls[0].key != "dir/app.tgz" ||
		calls[0].detail["reason"] != "incident 42" || calls[0].actor != "alice" {
		t.Errorf("audit %+v", calls)
	}

	if err := g.svc.Release(ctx, admin, g.repo, "dir/app.tgz"); err != nil {
		t.Fatal(err)
	}
	if m, _ := g.st.Stat(ctx, g.id("dir/app.tgz")); m.Record.Hold != nil {
		t.Error("the hold is still in the sidecar")
	}
	if p, _ := g.svc.Plan(ctx, g.repo); !p.Units[0].Delete {
		t.Errorf("released unit %+v", p.Units[0])
	}
	if calls := g.audit.recorded(); len(calls) != 2 || calls[1].action != audit.ActionRelease || calls[1].detail["reason"] != "incident 42" {
		t.Errorf("audit %+v", calls)
	}
	if err := g.svc.Release(ctx, admin, g.repo, "dir/app.tgz"); !errors.Is(err, ErrNotHeld) {
		t.Errorf("second release: %v", err)
	}
}

// A hold whose record cannot be written holds nothing; a hold needs one line
// of reason and a unit that exists.
func TestHoldIsAuditedFailClosedAndBounded(t *testing.T) {
	g := newRig(t)
	g.mustPublish("a.txt", "x")
	g.audit.failing(audit.ResultOK, true)
	if err := g.svc.Hold(ctx, admin, g.repo, "a.txt", "why"); !errors.Is(err, ErrUnaudited) {
		t.Fatalf("hold with the audit log down: %v", err)
	}
	if m, _ := g.st.Stat(ctx, g.id("a.txt")); m.Record.Hold != nil {
		t.Fatal("an unaudited hold was written")
	}
	g.audit.failing(audit.ResultOK, false)
	// Every control character is refused, a tab and an escape among them,
	// and the Unicode line separators (Plan P final review F2).
	for _, reason := range []string{"", "   ", "two\nlines", strings.Repeat("x", maxHoldReason+1),
		"a\tb", "red \x1b[31mhold", "a\u2028b", "a\u2029b", "a\x7fb", "a\u0085b"} {
		if err := g.svc.Hold(ctx, admin, g.repo, "a.txt", reason); !errors.Is(err, ErrInvalid) {
			t.Errorf("reason %.20q: %v", reason, err)
		}
	}
	if err := g.svc.Hold(ctx, admin, g.repo, "nothing.txt", "why"); !errors.Is(err, ErrNotFound) {
		t.Errorf("hold of nothing: %v", err)
	}
	proxy := &config.Repo{Name: "tools", Format: config.FormatRaw}
	if err := g.svc.Hold(ctx, admin, proxy, "a.txt", "why"); err == nil {
		t.Error("a hold of a proxy repo")
	}
}

// tombstone rm frees a deleted key: audited first, fail closed, with what the
// tombstone said; the record and its row go, and the key can be published
// again (hosted spec §9.3).
func TestRemoveTombstone(t *testing.T) {
	g := newRig(t)
	g.mustPublish("dir/f.txt", "v1")
	if err := g.svc.Delete(ctx, ci, g.repo, "dir/f.txt", store.TombstoneDelete); err != nil {
		t.Fatal(err)
	}
	if _, err := g.publish("dir/f.txt", "v2"); !errors.Is(err, ErrTombstone) {
		t.Fatalf("publish over the tombstone: %v", err)
	}
	g.audit.reset()

	g.audit.failing(audit.ResultOK, true)
	if err := g.svc.RemoveTombstone(ctx, admin, g.repo, "dir/f.txt"); !errors.Is(err, ErrUnaudited) {
		t.Fatalf("unaudited removal: %v", err)
	}
	if gone, _ := g.svc.Tombstoned(ctx, "tools", "dir/f.txt"); !gone {
		t.Fatal("an unaudited removal removed the tombstone")
	}
	g.audit.failing(audit.ResultOK, false)

	if err := g.svc.RemoveTombstone(ctx, admin, g.repo, "dir/f.txt"); err != nil {
		t.Fatal(err)
	}
	if gone, _ := g.svc.Tombstoned(ctx, "tools", "dir/f.txt"); gone {
		t.Error("the tombstone is still there")
	}
	if _, ok, _ := g.ix.GetTombstone("tools", "dir/f.txt"); ok {
		t.Error("the tombstone's row is still there")
	}
	calls := g.audit.recorded()
	if len(calls) != 1 || calls[0].action != audit.ActionTombstoneRemove || calls[0].detail["sha256"] != sum("v1") ||
		calls[0].detail["deleted_by"] != "ci-bot" || calls[0].detail["reason"] != store.TombstoneDelete {
		t.Errorf("audit %+v", calls)
	}
	g.mustPublish("dir/f.txt", "v2")

	if err := g.svc.RemoveTombstone(ctx, admin, g.repo, "dir/f.txt"); !errors.Is(err, ErrNotFound) {
		t.Errorf("no tombstone: %v", err)
	}
	if err := g.svc.RemoveTombstone(ctx, admin, g.repo, "../x"); !errors.Is(err, ErrInvalid) {
		t.Errorf("bad key: %v", err)
	}
}

// A hold stands against an overwrite as against a delete (Plan P ruling
// R28, review C1): on a repo that allows overwriting, other bytes over a
// held file are refused with the hold's reason, audited as an overwrite
// refused, and the held bytes and the hold stay. The identical retry still
// answers "no change"; after the release the overwrite goes through.
func TestAHoldBlocksAnOverwrite(t *testing.T) {
	g := newRig(t, func(r *config.Repo) { r.Overwrite = true })
	g.mustPublish("d/f", "one")
	if err := g.svc.Hold(ctx, admin, g.repo, "d/f", "legal"); err != nil {
		t.Fatal(err)
	}
	g.audit.reset()
	_, err := g.publish("d/f", "two")
	var he *HeldError
	if !errors.As(err, &he) || he.Reason != "legal" || he.Key != "d/f" {
		t.Fatalf("an overwrite of a held file: %v", err)
	}
	if body, _ := g.held("d/f"); body != "one" {
		t.Errorf("the held bytes became %q", body)
	}
	if m, err := g.st.Stat(ctx, g.id("d/f")); err != nil || m.Record.Hold == nil || m.Record.Hold.Reason != "legal" {
		t.Errorf("the hold after a refused overwrite: %+v %v", m, err)
	}
	calls := g.audit.recorded()
	if len(calls) != 1 || calls[0].action != audit.ActionOverwrite || calls[0].result != audit.ResultRefused ||
		calls[0].detail["reason"] != "held" || calls[0].detail["hold_reason"] != "legal" || calls[0].detail["old_sha256"] != sum("one") {
		t.Errorf("audit %+v", calls)
	}
	if !g.tmpIsEmpty() {
		t.Error("the refused upload's staged file is left in tmp/")
	}
	if _, err := g.publish("d/f", "one"); !errors.Is(err, ErrIdentical) {
		t.Errorf("the identical retry of a held file: %v", err)
	}
	if err := g.svc.Release(ctx, admin, g.repo, "d/f"); err != nil {
		t.Fatal(err)
	}
	g.mustPublish("d/f", "two")
	if body, _ := g.held("d/f"); body != "two" {
		t.Errorf("after the release: %q", body)
	}
}

// Nor does an overwrite that would repair an undescribed pair pass a hold:
// the sidecar says what is held.
func TestAHoldBlocksTheOverwriteOfAnUndescribedObject(t *testing.T) {
	g := newRig(t, func(r *config.Repo) { r.Overwrite = true })
	g.mustPublish("d/f", "one")
	if err := g.svc.Hold(ctx, admin, g.repo, "d/f", "legal"); err != nil {
		t.Fatal(err)
	}
	old := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := os.Chtimes(filepath.Join(g.st.Root(), "objects", "tools", store.HostedUpstream, "d", "f"), old, old); err != nil {
		t.Fatal(err)
	}
	if _, err := g.publish("d/f", "two"); !errors.Is(err, ErrHeld) {
		t.Fatalf("an overwrite of a held, undescribed file: %v", err)
	}
	if m, err := g.st.Stat(ctx, g.id("d/f")); m == nil || m.SHA256 != sum("one") || m.Record.Hold == nil {
		t.Errorf("sidecar %+v %v", m, err)
	}
}

// A tombstone is removed under its key's package lock, like every write of
// the key (review M1): while a publish or a delete of the key holds it, the
// removal waits.
func TestRemoveTombstoneTakesThePackageLock(t *testing.T) {
	g := newRig(t)
	g.mustPublish("d/f", "one")
	if err := g.svc.Delete(ctx, ci, g.repo, "d/f", store.TombstoneDelete); err != nil {
		t.Fatal(err)
	}
	unlock := g.eng.PackageLock("tools", PackageOf(g.repo, "d/f"))
	done := make(chan error, 1)
	go func() { done <- g.svc.RemoveTombstone(ctx, admin, g.repo, "d/f") }()
	select {
	case err := <-done:
		unlock()
		t.Fatalf("the removal did not wait for the package lock: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	unlock()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if tb, err := g.svc.Tombstoned(ctx, "tools", "d/f"); tb || err != nil {
		t.Errorf("tombstoned %v %v", tb, err)
	}
}

// An object that does not carry its sidecar's stamp is held and released
// like any other: the record changes, the object stays undescribed, and
// neither answers "not found" (Plan P re-review N4).
func TestHoldAndReleaseOfAnUndescribedObject(t *testing.T) {
	g := newRig(t)
	g.mustPublish("d/f", "one")
	object := g.objectPath("d/f")
	old := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := os.Chtimes(object, old, old); err != nil {
		t.Fatal(err)
	}
	g.audit.reset()
	if err := g.svc.Hold(ctx, admin, g.repo, "d/f", "legal"); err != nil {
		t.Fatalf("hold of an undescribed object: %v", err)
	}
	m, err := g.st.Stat(ctx, g.id("d/f"))
	if !errors.Is(err, store.ErrNotDescribed) || m == nil || m.Record.Hold == nil || m.Record.Hold.Reason != "legal" {
		t.Fatalf("after the hold: %+v %v, want the hold in a sidecar that still does not describe the object", m, err)
	}
	if row, _, _ := g.ix.Get("tools", store.HostedUpstream, "d/f"); row.Hold != "legal" {
		t.Errorf("row hold %q", row.Hold)
	}
	if err := g.svc.Release(ctx, admin, g.repo, "d/f"); err != nil {
		t.Fatalf("release of an undescribed object: %v", err)
	}
	if m, err := g.st.Stat(ctx, g.id("d/f")); !errors.Is(err, store.ErrNotDescribed) || m == nil || m.Record.Hold != nil {
		t.Fatalf("after the release: %+v %v", m, err)
	}
	if b, err := os.ReadFile(object); err != nil || string(b) != "one" {
		t.Errorf("the object holds %q (%v)", b, err)
	}
	calls := g.audit.recorded()
	if len(calls) != 2 || calls[0].action != audit.ActionHold || calls[1].action != audit.ActionRelease {
		t.Errorf("audit %+v", calls)
	}
}

// A sidecar that cannot be read can be neither held nor released: 409 with
// what to do, not 404, and nothing audited as done (Plan P re-review N4).
func TestHoldAndReleaseOfAnUnreadableSidecar(t *testing.T) {
	g := newRig(t)
	g.mustPublish("d/f", "one")
	if err := g.svc.Hold(ctx, admin, g.repo, "d/f", "legal"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(g.sidecarPath("d/f"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	g.audit.reset()
	for name, op := range map[string]func() error{
		"hold":    func() error { return g.svc.Hold(ctx, admin, g.repo, "d/f", "other") },
		"release": func() error { return g.svc.Release(ctx, admin, g.repo, "d/f") },
	} {
		err := op()
		var ue *UnreadableError
		if !errors.As(err, &ue) || errors.Is(err, ErrNotFound) ||
			!strings.Contains(err.Error(), "d/f: its sidecar is unreadable: restore it from a backup, or ask an admin (kissmirror admin reconcile)") {
			t.Errorf("%s: %v, want an UnreadableError", name, err)
		}
	}
	if calls := g.audit.recorded(); len(calls) != 0 {
		t.Errorf("audit %+v", calls)
	}
	if b, _ := os.ReadFile(g.sidecarPath("d/f")); string(b) != "{not json" {
		t.Errorf("the sidecar was rewritten: %q", b)
	}
}
