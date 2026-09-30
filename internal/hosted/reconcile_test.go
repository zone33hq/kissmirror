package hosted

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/audit"
	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/index"
	"github.com/zone33hq/kissmirror/internal/store"
)

func (g *rig) objectPath(key string) string {
	return filepath.Join(g.st.Root(), "objects", "tools", store.HostedUpstream, filepath.FromSlash(key))
}

func (g *rig) sidecarPath(key string) string {
	return filepath.Join(g.st.Root(), "meta", "tools", store.HostedUpstream, filepath.FromSlash(key)) + ".json"
}

// putPointer writes a tag record and its row, as the OCI plan will.
func (g *rig) putPointer(scope, name, target string) {
	g.t.Helper()
	p := &store.Pointer{Repo: "tools", Kind: store.RecordTags, Scope: scope, Name: name, Target: target,
		SetAt: g.clock.now(), SetBy: store.Publisher{Actor: "ci-bot"}}
	doc, err := p.Encode()
	if err != nil {
		g.t.Fatal(err)
	}
	if err := g.st.PutRecord(ctx, p.RecordKey(), doc); err != nil {
		g.t.Fatal(err)
	}
	if err := g.ix.PutPointer(index.PointerFromRecord(p)); err != nil {
		g.t.Fatal(err)
	}
}

// liveTargets makes "live" the only target that exists, for the generic
// pointer code (raw has no pointers of its own).
func (g *rig) liveTargets() {
	g.svc.targets[config.FormatRaw] = func(_ context.Context, _ *config.Repo, p index.Pointer) (bool, error) {
		return p.Target == "live", nil
	}
}

// DanglingPointers lists the pointers whose target is gone, and none for a
// format without a pointer check.
func TestDanglingPointers(t *testing.T) {
	g := newRig(t)
	g.putPointer("app", "v1", "live")
	g.putPointer("app", "v2", "gone")
	if ps, err := g.svc.DanglingPointers(ctx, g.repo); err != nil || len(ps) != 0 {
		t.Fatalf("raw has no pointer check: %v %v", ps, err)
	}
	g.liveTargets()
	ps, err := g.svc.DanglingPointers(ctx, g.repo)
	if err != nil || len(ps) != 1 || ps[0].Name != "v2" {
		t.Fatalf("dangling %+v %v", ps, err)
	}
}

// accept-missing removes the sidecars and rows of the objects whose bytes are
// gone, indexed or not, and the dangling pointers, after its record; an
// object that is there, a restored one that lost its stamp, and a live
// pointer stay (hosted spec §11).
func TestAcceptMissing(t *testing.T) {
	g := newRig(t)
	g.mustPublish("dir/kept.txt", "k")
	g.mustPublish("dir/lost.txt", "l")
	g.mustPublish("unindexed.txt", "u")
	g.mustPublish("restored.txt", "r")
	g.putPointer("app", "v1", "live")
	g.putPointer("app", "v2", "gone")
	g.liveTargets()
	for _, key := range []string{"dir/lost.txt", "unindexed.txt"} {
		if err := os.Remove(g.objectPath(key)); err != nil {
			t.Fatal(err)
		}
	}
	if err := g.ix.Delete("tools", store.HostedUpstream, "unindexed.txt"); err != nil {
		t.Fatal(err)
	}
	old := g.clock.now().AddDate(0, 0, -30)
	if err := os.Chtimes(g.objectPath("restored.txt"), old, old); err != nil {
		t.Fatal(err)
	}
	g.audit.reset()

	g.audit.failing(audit.ResultOK, true)
	if _, err := g.svc.AcceptMissing(ctx, admin, g.repo); !errors.Is(err, ErrUnaudited) {
		t.Fatalf("unaudited: %v", err)
	}
	if _, err := os.Stat(g.sidecarPath("dir/lost.txt")); err != nil {
		t.Fatal("an unaudited accept-missing removed a sidecar")
	}
	g.audit.failing(audit.ResultOK, false)

	rep, err := g.svc.AcceptMissing(ctx, admin, g.repo)
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(rep.Keys)
	if rep.Objects != 2 || rep.Pointers != 1 || !slices.Equal(rep.Keys, []string{"dir/lost.txt", "unindexed.txt"}) {
		t.Fatalf("report %+v", rep)
	}
	for _, key := range []string{"dir/lost.txt", "unindexed.txt"} {
		if _, err := os.Stat(g.sidecarPath(key)); !os.IsNotExist(err) {
			t.Errorf("%s: sidecar %v", key, err)
		}
		if _, ok, _ := g.ix.Get("tools", store.HostedUpstream, key); ok {
			t.Errorf("%s: row still there", key)
		}
		if gone, _ := g.svc.Tombstoned(ctx, "tools", key); gone {
			t.Errorf("%s: accept-missing wrote a tombstone", key)
		}
	}
	if _, ok := g.held("dir/kept.txt"); !ok {
		t.Error("the object that is there went")
	}
	if _, err := os.Stat(g.objectPath("restored.txt")); err != nil {
		t.Error("the restored object went")
	}
	if _, err := g.st.GetRecord(ctx, store.PointerKey("tools", store.RecordTags, "app", "v2")); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("the dangling pointer: %v", err)
	}
	if ps, _ := g.ix.Pointers("tools", store.RecordTags, ""); len(ps) != 1 || ps[0].Name != "v1" {
		t.Errorf("pointers left %+v", ps)
	}
	calls := g.audit.recorded()
	if len(calls) != 2 || calls[0].action != audit.ActionReconcileAcceptMissing || calls[0].detail["stage"] != "planned" ||
		calls[0].detail["objects"] != 2 || calls[0].detail["pointers"] != 1 || calls[0].actor != "alice" {
		t.Errorf("audit %+v", calls)
	}
	if len(calls) == 2 && (calls[1].detail["stage"] != "done" || calls[1].result != audit.ResultOK || calls[1].detail["objects"] != 2) {
		t.Errorf("the record of what was removed %+v", calls[1])
	}
	g.svc.d.Index = notReady{g.ix}
	if _, err := g.svc.AcceptMissing(ctx, admin, g.repo); !errors.Is(err, ErrIndexNotReady) {
		t.Errorf("without the index: %v", err)
	}
}

// The record of an accept-missing names what was removed, not only what it
// meant to remove (review M8): a candidate restored between the look and its
// turn is kept, and the "done" record does not name it.
func TestAcceptMissingAuditsWhatItRemoved(t *testing.T) {
	g := newRig(t)
	g.mustPublish("a.txt", "a")
	g.mustPublish("b.txt", "b")
	for _, key := range []string{"a.txt", "b.txt"} {
		if err := os.Remove(g.objectPath(key)); err != nil {
			t.Fatal(err)
		}
	}
	g.audit.reset()
	g.audit.before = func(c auditCall) {
		if c.action == audit.ActionReconcileAcceptMissing && c.detail["stage"] == "planned" {
			// b.txt is restored after the look, before its removal.
			if _, err := g.publish("b.txt", "b"); err != nil {
				t.Errorf("restore: %v", err)
			}
		}
	}
	rep, err := g.svc.AcceptMissing(ctx, admin, g.repo)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Objects != 1 || !slices.Equal(rep.Keys, []string{"a.txt"}) {
		t.Fatalf("report %+v", rep)
	}
	if body, ok := g.held("b.txt"); !ok || body != "b" {
		t.Error("the restored object went")
	}
	var planned, done auditCall
	for _, c := range g.audit.recorded() {
		switch c.detail["stage"] {
		case "planned":
			planned = c
		case "done":
			done = c
		}
	}
	if keys, _ := planned.detail["keys"].([]string); len(keys) != 2 {
		t.Errorf("planned %+v", planned)
	}
	if keys, _ := done.detail["keys"].([]string); !slices.Equal(keys, []string{"a.txt"}) || done.detail["objects"] != 1 {
		t.Errorf("done %+v", done)
	}
}

// accept-missing never removes bytes that are there, whatever their sidecar
// says: an object whose sidecar cannot be read, or that has none, is not a
// loss, and it stays with its sidecar and its row (Plan P re-review N2).
func TestAcceptMissingKeepsBytesThatAreThere(t *testing.T) {
	g := newRig(t)
	g.mustPublish("d/unreadable", "original")
	g.mustPublish("d/nosidecar", "bytes")
	g.mustPublish("d/lost", "lost")
	if err := os.WriteFile(g.sidecarPath("d/unreadable"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{g.sidecarPath("d/nosidecar"), g.objectPath("d/lost")} {
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
	}
	rep, err := g.svc.AcceptMissing(ctx, admin, g.repo)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Objects != 1 || !slices.Equal(rep.Keys, []string{"d/lost"}) {
		t.Errorf("report %+v, want d/lost alone", rep)
	}
	if calls := g.audit.recorded(); len(calls) == 0 || !slices.Equal(calls[len(calls)-2].detail["keys"].([]string), []string{"d/lost"}) {
		t.Errorf("the planned record names %+v", calls)
	}
	for key, body := range map[string]string{"d/unreadable": "original", "d/nosidecar": "bytes"} {
		if b, err := os.ReadFile(g.objectPath(key)); err != nil || string(b) != body {
			t.Errorf("%s: the object holds %q (%v)", key, b, err)
		}
		if _, ok, _ := g.ix.Get("tools", store.HostedUpstream, key); !ok {
			t.Errorf("%s: its row went", key)
		}
	}
	if b, err := os.ReadFile(g.sidecarPath("d/unreadable")); err != nil || string(b) != "{not json" {
		t.Errorf("the unreadable sidecar: %q %v", b, err)
	}
}

// A tombstone older than the publish is no delete to finish (Plan P
// re-review N3): in a repo that allows overwriting, the same bytes published
// again after a delete, whose tombstone's removal a crash lost, and then
// lost, are data loss, whether the sidecar or only the row says when they
// were published. A tombstone as late as the publish is a delete cut short.
func TestFinishDeletedNeedsATombstoneAsLateAsThePublish(t *testing.T) {
	for _, sidecar := range []bool{true, false} {
		g := newRig(t, func(r *config.Repo) { r.Overwrite = true })
		g.mustPublish("d/f", "same")
		if err := g.svc.Delete(ctx, ci, g.repo, "d/f", store.TombstoneDelete); err != nil {
			t.Fatal(err)
		}
		doc, err := g.st.GetRecord(ctx, store.TombstoneKey("tools", "d/f"))
		if err != nil {
			t.Fatal(err)
		}
		g.clock.advance(24 * time.Hour)
		m := g.mustPublish("d/f", "same")
		// The crash between the commit and the tombstone's removal.
		if err := g.st.PutRecord(ctx, store.TombstoneKey("tools", "d/f"), doc); err != nil {
			t.Fatal(err)
		}
		// Months later the bytes are lost.
		if err := os.Remove(g.objectPath("d/f")); err != nil {
			t.Fatal(err)
		}
		if !sidecar {
			if err := os.Remove(g.sidecarPath("d/f")); err != nil {
				t.Fatal(err)
			}
		}
		done, err := g.svc.FinishDeleted(ctx, g.id("d/f"), m.SHA256, m.Record.PublishedAt)
		if err != nil || done {
			t.Fatalf("sidecar %v: FinishDeleted %v, %v: a loss taken for a finished delete", sidecar, done, err)
		}
		if _, ok, _ := g.ix.Get("tools", store.HostedUpstream, "d/f"); !ok {
			t.Errorf("sidecar %v: the row of the loss went", sidecar)
		}
		if _, err := os.Stat(g.sidecarPath("d/f")); sidecar && err != nil {
			t.Errorf("the evidence of the loss went: %v", err)
		}

		// The delete of that publish, cut short after its tombstone.
		g.clock.advance(time.Hour)
		tb := store.Tombstone{Repo: "tools", Key: "d/f", DeletedAt: g.clock.now(), DeletedBy: store.Publisher{Actor: "ci-bot"},
			SHA256: m.SHA256, Reason: store.TombstoneDelete}
		doc, err = tb.Encode()
		if err != nil {
			t.Fatal(err)
		}
		if err := g.st.PutRecord(ctx, tb.RecordKey(), doc); err != nil {
			t.Fatal(err)
		}
		done, err = g.svc.FinishDeleted(ctx, g.id("d/f"), m.SHA256, m.Record.PublishedAt)
		if err != nil || !done {
			t.Fatalf("sidecar %v: a delete cut short: FinishDeleted %v, %v", sidecar, done, err)
		}
	}
}

// strayObject writes bytes at a key's object path with no sidecar, aged past
// the grace period, and returns the orphan reconcile would report for it.
func (g *rig) strayObject(key, body string) store.Orphan {
	g.t.Helper()
	path := g.objectPath(key)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		g.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		g.t.Fatal(err)
	}
	old := time.Now().Add(-2 * store.OrphanGrace).Truncate(time.Second)
	if err := os.Chtimes(path, old, old); err != nil {
		g.t.Fatal(err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		g.t.Fatal(err)
	}
	return store.Orphan{Path: path, Reason: store.ReasonNoSidecar, ModTime: fi.ModTime(), Hosted: true, ID: g.id(key)}
}

// RemoveUnanswered takes the key's package lock before it looks (Plan P
// final review I2): while a publish of the key holds it, the removal waits,
// and a publish that commits in the meantime keeps its bytes. Once the lock
// is free, an object still without its sidecar goes.
func TestRemoveUnansweredWaitsForThePackageLock(t *testing.T) {
	g := newRig(t)
	o := g.strayObject("d/f.txt", "stray")

	unlock := g.eng.PackageLock("tools", PackageOf(g.repo, "d/f.txt"))
	type result struct {
		gone bool
		err  error
	}
	done := make(chan result, 1)
	go func() {
		gone, err := g.svc.RemoveUnanswered(ctx, o)
		done <- result{gone, err}
	}()
	select {
	case r := <-done:
		unlock()
		t.Fatalf("the removal did not wait for the package lock: %+v", r)
	case <-time.After(200 * time.Millisecond):
	}
	if _, err := os.Stat(o.Path); err != nil {
		t.Fatalf("the bytes went while the package lock was held: %v", err)
	}
	// The publish that holds the lock commits its bytes and its sidecar.
	tmp, err := g.st.TempFile()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tmp.WriteString("published"); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("published"))
	m := &store.Meta{Kind: store.KindRaw, Size: 9, SHA256: hex.EncodeToString(sum[:]),
		FetchedAt: g.clock.now(), Record: &store.Record{Package: "d/f.txt", PublishedAt: g.clock.now(), PublishedBy: publisher(ci)}}
	if err := g.eng.CommitStaged(ctx, g.id("d/f.txt"), tmp, m); err != nil {
		t.Fatal(err)
	}
	unlock()
	r := <-done
	if r.gone || (r.err != nil && !errors.Is(r.err, store.ErrOrphanChanged)) {
		t.Fatalf("after a publish under the lock: removed %v, %v", r.gone, r.err)
	}
	if body, ok := g.held("d/f.txt"); !ok || body != "published" {
		t.Fatalf("the published object: %q %v", body, ok)
	}

	// Without a publish, the unanswered upload goes once the lock is free.
	o = g.strayObject("d/g.txt", "stray")
	gone, err := g.svc.RemoveUnanswered(ctx, o)
	if err != nil || !gone {
		t.Fatalf("an unanswered upload: removed %v, %v", gone, err)
	}
	if _, err := os.Stat(o.Path); !os.IsNotExist(err) {
		t.Errorf("the unanswered upload is still there: %v", err)
	}
}

// The planned record of accept-missing names the held keys whose hold goes
// with their sidecar, by their row or, without one, by their sidecar (Plan
// P final review F5); a repo with no held loss has no such list.
func TestAcceptMissingNamesTheHeldKeysItClears(t *testing.T) {
	g := newRig(t)
	for _, key := range []string{"a.txt", "b.txt", "c.txt"} {
		g.mustPublish(key, key)
	}
	for _, key := range []string{"a.txt", "c.txt"} {
		if err := g.svc.Hold(ctx, admin, g.repo, key, "legal"); err != nil {
			t.Fatal(err)
		}
	}
	for _, key := range []string{"a.txt", "b.txt", "c.txt"} {
		if err := os.Remove(g.objectPath(key)); err != nil {
			t.Fatal(err)
		}
	}
	if err := g.ix.Delete("tools", store.HostedUpstream, "c.txt"); err != nil {
		t.Fatal(err)
	}
	g.audit.reset()
	rep, err := g.svc.AcceptMissing(ctx, admin, g.repo)
	if err != nil || rep.Objects != 3 {
		t.Fatalf("report %+v %v", rep, err)
	}
	calls := g.audit.recorded()
	if len(calls) != 2 || calls[0].detail["stage"] != "planned" {
		t.Fatalf("records %+v", calls)
	}
	held, _ := calls[0].detail["held"].([]string)
	if !slices.Equal(held, []string{"a.txt", "c.txt"}) {
		t.Errorf("held %#v", calls[0].detail["held"])
	}

	g = newRig(t)
	g.mustPublish("a.txt", "a")
	if err := os.Remove(g.objectPath("a.txt")); err != nil {
		t.Fatal(err)
	}
	g.audit.reset()
	if _, err := g.svc.AcceptMissing(ctx, admin, g.repo); err != nil {
		t.Fatal(err)
	}
	if calls := g.audit.recorded(); len(calls) == 0 || calls[0].detail["held"] != nil {
		t.Errorf("records %+v", calls)
	}
}
