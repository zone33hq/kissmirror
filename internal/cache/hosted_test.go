package cache

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/index"
	"github.com/zone33hq/kissmirror/internal/store"
)

func hostedID(key string) store.ID {
	return store.ID{Repo: "tools", Upstream: store.HostedUpstream, Key: key}
}

// staged writes body to a temporary file of the store, as the hosted upload
// pipeline stages one.
func (g *rig) staged(body string) *os.File {
	g.t.Helper()
	tmp, err := g.st.TempFile()
	if err != nil {
		g.t.Fatal(err)
	}
	if _, err := tmp.WriteString(body); err != nil {
		g.t.Fatal(err)
	}
	return tmp
}

func hostedMeta(g *rig, body string) *store.Meta {
	return &store.Meta{
		Kind: store.KindRaw, Size: int64(len(body)), SHA256: sum(body), FetchedAt: g.clock.now(),
		ContentType: "text/plain",
		Record: &store.Record{Package: "dir", Version: "1.0", PublishedAt: g.clock.now(),
			PublishedBy: store.Publisher{Actor: "ci", Token: "tok1", IP: "10.0.0.1"}},
	}
}

func TestPackageLockSerialisesOnePackage(t *testing.T) {
	g := newRig(t)
	unlock := g.eng.PackageLock("tools", "dir")
	g.eng.PackageLock("tools", "other")()    // another package is free
	g.eng.PackageLock("other-repo", "dir")() // and the same name in another repo
	got := make(chan struct{})
	go func() {
		g.eng.PackageLock("tools", "dir")()
		close(got)
	}()
	select {
	case <-got:
		t.Fatal("the same package must wait")
	case <-time.After(50 * time.Millisecond):
	}
	unlock()
	<-got

	// The package lock is taken before an object's lock and never inside
	// one: a commit under a held package lock goes through.
	unlock = g.eng.PackageLock("tools", "dir")
	if err := g.eng.CommitStaged(ctx, hostedID("dir/a.txt"), g.staged("a"), hostedMeta(g, "a")); err != nil {
		t.Fatal(err)
	}
	unlock()

	// A lock no one holds or waits for leaves the map.
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				g.eng.PackageLock("tools", "dir")()
			}
		}()
	}
	wg.Wait()
	g.eng.pkgs.mu.Lock()
	n := len(g.eng.pkgs.m)
	g.eng.pkgs.mu.Unlock()
	if n != 0 {
		t.Errorf("%d package locks left in the map, want 0", n)
	}
}

func TestCommitStagedStoresAndIndexesAHostedObject(t *testing.T) {
	g := newRig(t)
	id := hostedID("dir/a.txt")
	m := hostedMeta(g, "first")
	if err := g.eng.CommitStaged(ctx, id, g.staged("first"), m); err != nil {
		t.Fatal(err)
	}
	got, err := g.st.Stat(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if got.Record == nil || got.Record.PublishedBy.Actor != "ci" || got.Record.Package != "dir" {
		t.Fatalf("sidecar record %+v", got.Record)
	}
	row, ok, err := g.ix.Get("tools", store.HostedUpstream, "dir/a.txt")
	if err != nil || !ok {
		t.Fatalf("row %v %v", ok, err)
	}
	if row.Version != "1.0" || !row.PublishedAt.Equal(g.clock.now()) || row.SHA256 != sum("first") {
		t.Errorf("row %+v", row)
	}
	// A publish is not a use (hosted spec §9.1, Plan P final review M1).
	if !row.LastAccess.IsZero() {
		t.Errorf("a publish set the last access: %v", row.LastAccess)
	}

	// An existing object is replaced: whether that is allowed is the
	// caller's check (raw's overwrite).
	if err := g.eng.CommitStaged(ctx, id, g.staged("second!"), hostedMeta(g, "second!")); err != nil {
		t.Fatal(err)
	}
	if row, _, _ := g.ix.Get("tools", store.HostedUpstream, "dir/a.txt"); row.SHA256 != sum("second!") || row.Size != 7 || !row.LastAccess.IsZero() {
		t.Errorf("row after the replacement %+v", row)
	}
	// Nor is a hold on a file nobody downloaded.
	if err := g.eng.UpdateHosted(ctx, id, func(m *store.Meta) error {
		m.Record.Hold = &store.Hold{By: "alice", At: g.clock.now(), Reason: "audit"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if row, _, _ := g.ix.Get("tools", store.HostedUpstream, "dir/a.txt"); row.Hold != "audit" || !row.LastAccess.IsZero() {
		t.Errorf("row after a hold %+v", row)
	}
	if !g.tmpIsEmpty() {
		t.Error("a staged file was left in tmp/")
	}
}

func TestCommitStagedRefusesWhatIsNotAHostedPublication(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	// A proxy object is the engine's fills' to commit.
	err := g.eng.CommitStaged(ctx, rawID("up", "a.txt"), g.staged("a"), hostedMeta(g, "a"))
	if !errors.Is(err, ErrNotHosted) {
		t.Errorf("proxy ID: %v, want ErrNotHosted", err)
	}
	// A hosted object without the record of who published it.
	m := hostedMeta(g, "a")
	m.Record = nil
	if err := g.eng.CommitStaged(ctx, hostedID("a.txt"), g.staged("a"), m); err == nil || !strings.Contains(err.Error(), "record") {
		t.Errorf("no record: %v", err)
	}
	if g.held(hostedID("a.txt")) || g.held(rawID("up", "a.txt")) {
		t.Error("a refused commit stored something")
	}
	if !g.tmpIsEmpty() {
		t.Error("a refused commit left its staged file in tmp/")
	}
}

func TestDeleteHostedRemovesTheObjectAndItsRow(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	id := hostedID("dir/a.txt")
	if err := g.eng.CommitStaged(ctx, id, g.staged("a"), hostedMeta(g, "a")); err != nil {
		t.Fatal(err)
	}
	if err := g.eng.DeleteHosted(ctx, id); err != nil {
		t.Fatal(err)
	}
	if g.held(id) {
		t.Error("the object is still there")
	}
	if _, ok, _ := g.ix.Get("tools", store.HostedUpstream, "dir/a.txt"); ok {
		t.Error("the row is still there")
	}
	// A missing object is not an error, and a proxy ID is not this call's.
	if err := g.eng.DeleteHosted(ctx, id); err != nil {
		t.Errorf("second delete: %v", err)
	}
	if err := g.eng.DeleteHosted(ctx, rawID("up", "a.txt")); !errors.Is(err, ErrNotHosted) {
		t.Errorf("proxy ID: %v, want ErrNotHosted", err)
	}
}

func TestServeStoredAnswersFromTheStoreAndStamps(t *testing.T) {
	g := newRig(t)
	id := hostedID("dir/a.txt")
	if err := g.eng.CommitStaged(ctx, id, g.staged("hello world"), hostedMeta(g, "hello world")); err != nil {
		t.Fatal(err)
	}
	serve := func(method string, header ...string) (*httptest.ResponseRecorder, Outcome, bool) {
		r := httptest.NewRequest(method, "/tools/dir/a.txt", nil)
		for i := 0; i+1 < len(header); i += 2 {
			r.Header.Set(header[i], header[i+1])
		}
		w := httptest.NewRecorder()
		out, ok := g.eng.ServeStored(w, r, id)
		return w, out, ok
	}
	w, out, ok := serve(http.MethodGet)
	if !ok || w.Code != 200 || w.Body.String() != "hello world" || out.Result != Hit || out.Bytes != 11 {
		t.Fatalf("GET: ok %v, %d %q, %+v", ok, w.Code, w.Body.String(), out)
	}
	if w.Header().Get("ETag") != `"`+sum("hello world")+`"` || w.Header().Get("Content-Type") != "text/plain" {
		t.Errorf("headers %v", w.Header())
	}
	if w.Header().Get("Cache-Control") != "" {
		t.Error("a raw hosted object can be overwritten: it is never immutable to caches")
	}
	w, _, _ = serve(http.MethodGet, "Range", "bytes=6-")
	if w.Code != http.StatusPartialContent || w.Body.String() != "world" {
		t.Errorf("Range: %d %q", w.Code, w.Body.String())
	}
	w, _, _ = serve(http.MethodGet, "If-None-Match", `"`+sum("hello world")+`"`)
	if w.Code != http.StatusNotModified {
		t.Errorf("If-None-Match: %d", w.Code)
	}
	w, _, _ = serve(http.MethodHead)
	if w.Code != 200 || w.Body.Len() != 0 || w.Header().Get("Content-Length") != "11" {
		t.Errorf("HEAD: %d %q %v", w.Code, w.Body.String(), w.Header())
	}
	// The access stamp retention's keep_if_used_days reads.
	if n := len(g.eng.Stamps().Drain()); n != 1 {
		t.Errorf("%d access stamps, want 1", n)
	}

	r := httptest.NewRequest(http.MethodGet, "/tools/nothing", nil)
	rec := httptest.NewRecorder()
	if _, ok := g.eng.ServeStored(rec, r, hostedID("nothing")); ok {
		t.Error("an absent object must not be served")
	}
	if rec.Body.Len() != 0 || len(rec.Header()) != 0 {
		t.Errorf("an absent object must leave the response alone: %v", rec.Header())
	}
}

// The results of the writes have their series from the start, and each
// Published or Deleted outcome counts once.
func TestPublishedAndDeletedResultsAreCounted(t *testing.T) {
	g := newRig(t)
	r := httptest.NewRequest(http.MethodPut, "/tools/a", nil)
	g.eng.Record(r, "tools", Outcome{Result: Published, Status: 201}, time.Millisecond)
	g.eng.Record(r, "tools", Outcome{Result: Published, Status: 201}, time.Millisecond)
	g.eng.Record(r, "tools", Outcome{Result: Deleted, Status: 204}, time.Millisecond)
	var b bytes.Buffer
	if err := g.reg.WriteText(&b); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`kissmirror_client_requests_total{repo="tools",format="raw",result="published"} 2`,
		`kissmirror_client_requests_total{repo="tools",format="raw",result="deleted"} 1`,
	} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("missing %s in\n%s", want, b.String())
		}
	}
	if c := g.tallies.Snapshot()["tools"]; c.ClientRequests != 3 || c.Hits != 0 || c.Errors != 0 {
		t.Errorf("tallies %+v: a write counts as a request and nothing else", c)
	}
}

// UpdateHosted changes the record in the sidecar and the row, never the
// bytes or the last access, and refuses a proxy ID and a missing object.
func TestUpdateHostedRewritesTheRecordAndItsRow(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	id := hostedID("dir/a.txt")
	if err := g.eng.CommitStaged(ctx, id, g.staged("a"), hostedMeta(g, "a")); err != nil {
		t.Fatal(err)
	}
	used := g.clock.now().Add(time.Hour)
	if err := g.ix.ApplyAccess([]index.Access{{Repo: "tools", Upstream: store.HostedUpstream, Key: "dir/a.txt", At: used, Hits: 1}}); err != nil {
		t.Fatal(err)
	}
	g.clock.advance(48 * time.Hour)
	err := g.eng.UpdateHosted(ctx, id, func(m *store.Meta) error {
		m.Record.Hold = &store.Hold{By: "alice", At: g.clock.now(), Reason: "audit 2026"}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	m, err := g.st.Stat(ctx, id)
	if err != nil || m.Record.Hold == nil || m.Record.Hold.Reason != "audit 2026" || m.SHA256 != sum("a") {
		t.Fatalf("sidecar %+v %v", m, err)
	}
	row, _, _ := g.ix.Get("tools", store.HostedUpstream, "dir/a.txt")
	if row.Hold != "audit 2026" || !row.LastAccess.Equal(used) {
		t.Errorf("row %+v: the hold is in, the last access %v unchanged", row, used)
	}

	// An edit that fails changes nothing.
	boom := errors.New("boom")
	if err := g.eng.UpdateHosted(ctx, id, func(m *store.Meta) error { m.Record.Hold = nil; return boom }); !errors.Is(err, boom) {
		t.Errorf("failed edit: %v", err)
	}
	if m, _ := g.st.Stat(ctx, id); m.Record.Hold == nil {
		t.Error("a failed edit was written")
	}
	if err := g.eng.UpdateHosted(ctx, hostedID("nothing"), func(*store.Meta) error { return nil }); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("missing object: %v", err)
	}
	if err := g.eng.UpdateHosted(ctx, rawID("up", "a.txt"), func(*store.Meta) error { return nil }); !errors.Is(err, ErrNotHosted) {
		t.Errorf("proxy ID: %v", err)
	}
}

// DeleteHostedIfGone removes what is left of a hosted object whose bytes
// are gone, its sidecar and its row, and leaves alone one that is there,
// even one that does not carry its sidecar's stamp.
func TestDeleteHostedIfGoneRemovesOnlyALostObject(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	lost, kept, undescribed := hostedID("dir/lost.txt"), hostedID("dir/kept.txt"), hostedID("dir/restored.txt")
	for _, id := range []store.ID{lost, kept, undescribed} {
		if err := g.eng.CommitStaged(ctx, id, g.staged(id.Key), hostedMeta(g, id.Key)); err != nil {
			t.Fatal(err)
		}
	}
	objectPath := func(id store.ID) string {
		return filepath.Join(g.st.Root(), "objects", id.Repo, id.Upstream, filepath.FromSlash(id.Key))
	}
	if err := os.Remove(objectPath(lost)); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-240 * time.Hour)
	if err := os.Chtimes(objectPath(undescribed), old, old); err != nil {
		t.Fatal(err)
	}

	for _, id := range []store.ID{kept, undescribed} {
		if gone, err := g.eng.DeleteHostedIfGone(ctx, id); gone || err != nil {
			t.Errorf("%s: removed %v, %v", id.Key, gone, err)
		}
		if _, ok, _ := g.ix.Get(id.Repo, id.Upstream, id.Key); !ok {
			t.Errorf("%s lost its row", id.Key)
		}
	}
	if !g.held(kept) {
		t.Error("the object that is there went")
	}
	if _, err := os.Stat(objectPath(undescribed)); err != nil {
		t.Errorf("the undescribed object went: %v", err)
	}
	if gone, err := g.eng.DeleteHostedIfGone(ctx, lost); !gone || err != nil {
		t.Fatalf("lost: removed %v, %v", gone, err)
	}
	if _, ok, _ := g.ix.Get(lost.Repo, lost.Upstream, lost.Key); ok {
		t.Error("the lost object's row is still there")
	}
	if _, err := os.Stat(filepath.Join(g.st.Root(), "meta", "tools", store.HostedUpstream, "dir", "lost.txt.json")); !os.IsNotExist(err) {
		t.Errorf("the lost object's sidecar: %v", err)
	}
	if _, err := g.eng.DeleteHostedIfGone(ctx, rawID("up", "a.txt")); !errors.Is(err, ErrNotHosted) {
		t.Errorf("proxy ID: %v", err)
	}
}

// DeleteHostedIfGone judges the bytes by the object's path, not by Stat,
// which answers "not found" for a sidecar it cannot read: such an object is
// there and stays, with its sidecar and its row (Plan P re-review N2).
func TestDeleteHostedIfGoneKeepsBytesUnderAnUnreadableSidecar(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	id := hostedID("dir/f.txt")
	if err := g.eng.CommitStaged(ctx, id, g.staged(id.Key), hostedMeta(g, id.Key)); err != nil {
		t.Fatal(err)
	}
	object := filepath.Join(g.st.Root(), "objects", id.Repo, id.Upstream, "dir", "f.txt")
	sidecar := filepath.Join(g.st.Root(), "meta", id.Repo, id.Upstream, "dir", "f.txt.json")
	if err := os.WriteFile(sidecar, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if gone, err := g.eng.DeleteHostedIfGone(ctx, id); gone || err != nil {
		t.Fatalf("removed %v, %v", gone, err)
	}
	for _, p := range []string{object, sidecar} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("%s went: %v", p, err)
		}
	}
	if _, ok, _ := g.ix.Get(id.Repo, id.Upstream, id.Key); !ok {
		t.Error("the row went")
	}
	// Once the bytes are gone too, what is left of it goes.
	if err := os.Remove(object); err != nil {
		t.Fatal(err)
	}
	if gone, err := g.eng.DeleteHostedIfGone(ctx, id); !gone || err != nil {
		t.Fatalf("gone: removed %v, %v", gone, err)
	}
	if _, err := os.Stat(sidecar); !os.IsNotExist(err) {
		t.Errorf("the sidecar: %v", err)
	}
}

// DeleteHostedWithoutSidecar removes the bytes and the row of a hosted
// object only while its sidecar is gone (Plan P Task 9 review I1): one with
// its sidecar, readable or not, keeps everything.
func TestDeleteHostedWithoutSidecarNeedsTheSidecarGone(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	healthy, garbled, bare := hostedID("dir/healthy.txt"), hostedID("dir/garbled.txt"), hostedID("dir/bare.txt")
	for _, id := range []store.ID{healthy, garbled, bare} {
		if err := g.eng.CommitStaged(ctx, id, g.staged(id.Key), hostedMeta(g, id.Key)); err != nil {
			t.Fatal(err)
		}
	}
	root := g.st.Root()
	object := func(id store.ID) string {
		return filepath.Join(root, "objects", id.Repo, id.Upstream, filepath.FromSlash(id.Key))
	}
	sidecar := func(id store.ID) string {
		return filepath.Join(root, "meta", id.Repo, id.Upstream, filepath.FromSlash(id.Key)) + ".json"
	}
	if err := os.WriteFile(sidecar(garbled), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(sidecar(bare)); err != nil {
		t.Fatal(err)
	}
	for _, id := range []store.ID{healthy, garbled} {
		if gone, err := g.eng.DeleteHostedWithoutSidecar(ctx, id); gone || err != nil {
			t.Errorf("%s: removed %v, %v", id.Key, gone, err)
		}
		if _, err := os.Stat(object(id)); err != nil {
			t.Errorf("%s: the bytes went: %v", id.Key, err)
		}
		if _, ok, _ := g.ix.Get(id.Repo, id.Upstream, id.Key); !ok {
			t.Errorf("%s lost its row", id.Key)
		}
	}
	if gone, err := g.eng.DeleteHostedWithoutSidecar(ctx, bare); !gone || err != nil {
		t.Fatalf("bare: removed %v, %v", gone, err)
	}
	if _, err := os.Stat(object(bare)); !os.IsNotExist(err) {
		t.Errorf("the bytes of the object without a sidecar: %v", err)
	}
	if _, ok, _ := g.ix.Get(bare.Repo, bare.Upstream, bare.Key); ok {
		t.Error("the row of the object without a sidecar is still there")
	}
	if _, err := g.eng.DeleteHostedWithoutSidecar(ctx, rawID("up", "a.txt")); !errors.Is(err, ErrNotHosted) {
		t.Errorf("proxy ID: %v", err)
	}
}

// RemoveHostedOrphan removes the bytes of a hosted object only while its
// sidecar is gone and the file is the one reported (Plan P final review
// I2): a sidecar that came back, readable or not, keeps them, and so does a
// file written again since.
func TestRemoveHostedOrphanNeedsTheSidecarGoneAndTheSameFile(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	root := g.st.Root()
	orphan := func(id store.ID) store.Orphan {
		path := filepath.Join(root, "objects", id.Repo, id.Upstream, filepath.FromSlash(id.Key))
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		return store.Orphan{Path: path, Reason: store.ReasonNoSidecar, ModTime: fi.ModTime(), Hosted: true, ID: id}
	}
	sidecar := func(id store.ID) string {
		return filepath.Join(root, "meta", id.Repo, id.Upstream, filepath.FromSlash(id.Key)) + ".json"
	}
	healthy, garbled, changed, bare := hostedID("d/healthy.txt"), hostedID("d/garbled.txt"), hostedID("d/changed.txt"), hostedID("d/bare.txt")
	for _, id := range []store.ID{healthy, garbled, changed, bare} {
		if err := g.eng.CommitStaged(ctx, id, g.staged(id.Key), hostedMeta(g, id.Key)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(sidecar(garbled), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, id := range []store.ID{changed, bare} {
		if err := os.Remove(sidecar(id)); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []store.ID{healthy, garbled} {
		if gone, err := g.eng.RemoveHostedOrphan(ctx, orphan(id)); gone || err != nil {
			t.Errorf("%s: removed %v, %v", id.Key, gone, err)
		}
	}
	o := orphan(changed)
	later := o.ModTime.Add(time.Minute)
	if err := os.Chtimes(o.Path, later, later); err != nil {
		t.Fatal(err)
	}
	if gone, err := g.eng.RemoveHostedOrphan(ctx, o); gone || !errors.Is(err, store.ErrOrphanChanged) {
		t.Errorf("a file written again: removed %v, %v", gone, err)
	}
	o = orphan(bare)
	if gone, err := g.eng.RemoveHostedOrphan(ctx, o); !gone || err != nil {
		t.Fatalf("bare: removed %v, %v", gone, err)
	}
	if _, err := os.Stat(o.Path); !os.IsNotExist(err) {
		t.Errorf("the bytes of the object without a sidecar: %v", err)
	}
	for _, id := range []store.ID{healthy, garbled, changed} {
		if _, err := os.Stat(orphan(id).Path); err != nil {
			t.Errorf("%s: the bytes went: %v", id.Key, err)
		}
	}
	proxy := store.Orphan{Path: filepath.Join(root, "objects", "raw", "up", "a.txt"), Reason: store.ReasonNoSidecar}
	if _, err := g.eng.RemoveHostedOrphan(ctx, proxy); !errors.Is(err, ErrNotHosted) {
		t.Errorf("a proxy orphan: %v", err)
	}
}

// staleCountingIndex fails every write, and counts the times its hosted
// part is marked stale.
type staleCountingIndex struct {
	*index.Index
	stale int
}

func (x *staleCountingIndex) Upsert(index.Row) error { return errors.New("index: disk I/O error") }
func (x *staleCountingIndex) Delete(repo, upstream, key string) error {
	return errors.New("index: disk I/O error")
}
func (x *staleCountingIndex) MarkHostedStale() error {
	x.stale++
	return x.Index.MarkHostedStale()
}

// A hosted index write that fails leaves the operation done (the sidecar is
// the truth) and marks the hosted part of the index stale, which the hosted
// checks wait for, never the whole index, which cleanup and the proxy
// listings read (Plan Q final review I2); a write that works marks nothing.
func TestAFailedHostedIndexWriteMarksTheHostedIndexStale(t *testing.T) {
	g := newRig(t)
	if _, err := g.ix.Rebuild(ctx, g.st, g.clock.now()); err != nil {
		t.Fatal(err)
	}
	id := hostedID("dir/a.txt")
	if err := g.eng.CommitStaged(ctx, id, g.staged("first"), hostedMeta(g, "first")); err != nil {
		t.Fatal(err)
	}
	if g.ix.HostedStale() {
		t.Fatal("a write that worked marked the index stale")
	}
	fi := &staleCountingIndex{Index: g.ix}
	g.eng.index = fi
	if err := g.eng.CommitStaged(ctx, id, g.staged("second"), hostedMeta(g, "second")); err != nil {
		t.Fatal(err)
	}
	if fi.stale != 1 || !g.ix.HostedStale() || !g.ix.Ready() {
		t.Fatalf("after a failed upsert: marked %d, hosted stale %v, ready %v", fi.stale, g.ix.HostedStale(), g.ix.Ready())
	}
	if err := g.eng.UpdateHosted(ctx, id, func(m *store.Meta) error { m.Record.State = store.StateYanked; return nil }); err != nil {
		t.Fatal(err)
	}
	if err := g.eng.DeleteHosted(ctx, id); err != nil {
		t.Fatal(err)
	}
	if fi.stale != 3 {
		t.Errorf("marked %d times; want once per failed write", fi.stale)
	}
	var b bytes.Buffer
	g.reg.WriteText(&b)
	if !strings.Contains(b.String(), "kissmirror_index_write_errors_total 3") {
		t.Errorf("the failed writes are not counted:\n%s", b.String())
	}
}

// The row removals of DeleteHostedIfGone and DeleteHostedWithoutSidecar go
// the way of every other hosted index write (Plan Q final review I2): the
// removal stands, answered as done, and a row that could not be removed
// marks the hosted part stale for the resync to remove.
func TestAFailedRowRemovalOfALostObjectMarksTheHostedIndexStale(t *testing.T) {
	g := newRig(t)
	root := g.st.Root()
	lost, bare := hostedID("dir/lost.txt"), hostedID("dir/bare.txt")
	for _, id := range []store.ID{lost, bare} {
		if err := g.eng.CommitStaged(ctx, id, g.staged(id.Key), hostedMeta(g, id.Key)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Remove(filepath.Join(root, "objects", "tools", store.HostedUpstream, "dir", "lost.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(root, "meta", "tools", store.HostedUpstream, "dir", "bare.txt.json")); err != nil {
		t.Fatal(err)
	}
	fi := &staleCountingIndex{Index: g.ix}
	g.eng.index = fi
	if gone, err := g.eng.DeleteHostedIfGone(ctx, lost); !gone || err != nil {
		t.Errorf("if gone: removed %v, %v", gone, err)
	}
	if gone, err := g.eng.DeleteHostedWithoutSidecar(ctx, bare); !gone || err != nil {
		t.Errorf("without sidecar: removed %v, %v", gone, err)
	}
	if fi.stale != 2 || !g.ix.HostedStale() {
		t.Errorf("marked %d times, hosted stale %v; want 2, true", fi.stale, g.ix.HostedStale())
	}
}

// ReindexHosted writes a hosted row as the store has it, under the
// object's lock (Plan Q final review I2): a missing row comes back, a ghost
// row goes, a row keeps its last access, and the row of a lost object, or
// of one whose sidecar cannot be read, stays for reconcile to judge.
func TestReindexHosted(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	root := g.st.Root()
	missing, ghost, used, lost, garbled := hostedID("dir/missing.txt"), hostedID("dir/ghost.txt"), hostedID("dir/used.txt"),
		hostedID("dir/lost.txt"), hostedID("dir/garbled.txt")
	for _, id := range []store.ID{missing, ghost, used, lost, garbled} {
		if err := g.eng.CommitStaged(ctx, id, g.staged(id.Key), hostedMeta(g, id.Key)); err != nil {
			t.Fatal(err)
		}
	}
	if err := g.ix.Delete(missing.Repo, missing.Upstream, missing.Key); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"objects/tools/_hosted/dir/ghost.txt", "meta/tools/_hosted/dir/ghost.txt.json", "objects/tools/_hosted/dir/lost.txt"} {
		if err := os.Remove(filepath.Join(root, filepath.FromSlash(p))); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "meta", "tools", store.HostedUpstream, "dir", "garbled.txt.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	at := g.clock.now().Add(time.Hour).Truncate(time.Second)
	if err := g.ix.ApplyAccess([]index.Access{{Repo: used.Repo, Upstream: used.Upstream, Key: used.Key, At: at, Hits: 3}}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []store.ID{missing, ghost, used, lost, garbled} {
		if err := g.eng.ReindexHosted(ctx, id); err != nil {
			t.Fatalf("%s: %v", id.Key, err)
		}
	}
	for id, want := range map[store.ID]bool{missing: true, ghost: false, used: true, lost: true, garbled: true} {
		if _, ok, _ := g.ix.Get(id.Repo, id.Upstream, id.Key); ok != want {
			t.Errorf("%s: row %v, want %v", id.Key, ok, want)
		}
	}
	if row, _, _ := g.ix.Get(used.Repo, used.Upstream, used.Key); !row.LastAccess.Equal(at) || row.Hits != 3 {
		t.Errorf("the used row: last access %v, hits %d; want %v, 3", row.LastAccess, row.Hits, at)
	}
	if err := g.eng.ReindexHosted(ctx, rawID("up", "a.txt")); !errors.Is(err, ErrNotHosted) {
		t.Errorf("proxy ID: %v", err)
	}
}
