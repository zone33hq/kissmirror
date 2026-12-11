package hosted

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/audit"
	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/index"
	"github.com/zone33hq/kissmirror/internal/store"
)

// The blob collection marks from the store's manifest records, the truth,
// not from the index (Plan S ruling S80, review 1 C1): a manifest whose row
// never reached the index (a crash between the commit and the upsert, a
// power loss that rolled the index back, an index restored from an older
// backup), while nothing marked the index stale, keeps its layers.
func TestTheCollectionMarksFromTheRecords(t *testing.T) {
	g := ociRig(t)
	d := g.simpleImage("app", "v1", "a")
	orphan := g.blob("orphan")
	if err := g.ix.Delete("tools", store.HostedUpstream, OCIManifestKey("app", hexOf(d))); err != nil {
		t.Fatal(err)
	}
	g.clock.advance(OCIBlobGrace + time.Hour)
	rep, err := g.svc.Run(ctx, admin, g.repo, false)
	if err != nil || !rep.GC || rep.GCBlobs != 1 {
		t.Fatalf("run: %+v %v", rep, err)
	}
	for _, b := range []string{"sha256:" + sum("config a"), "sha256:" + sum("layer a")} {
		if !g.blobThere(b) {
			t.Fatalf("a layer of a stored manifest without its row went: %s", b)
		}
	}
	if g.blobThere(orphan) {
		t.Fatal("the orphan stayed")
	}
	if got, err := g.svc.ResolveTag(ctx, g.repo, "app", "v1"); err != nil || got != d {
		t.Fatalf("tag: %q %v", got, err)
	}
}

// A manifest record that cannot be read stops the collection: what it
// references cannot be told, so nothing goes, and the pass says why
// (gc_error) and raises an event (Plan S ruling S80).
func TestAnUnreadableManifestRecordStopsTheCollection(t *testing.T) {
	g := ociRig(t)
	d := g.simpleImage("app", "v1", "a")
	orphan := g.blob("orphan")
	g.clock.advance(OCIBlobGrace + time.Hour)
	path := g.st.Root() + "/meta/tools/_hosted/" + OCIManifestKey("app", hexOf(d)) + ".json"
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	g.audit.reset()
	rep, err := g.svc.Run(ctx, admin, g.repo, false)
	if err != nil || rep.GC || rep.GCBlobs != 0 || !g.blobThere(orphan) {
		t.Fatalf("run: %+v %v, orphan there %v", rep, err, g.blobThere(orphan))
	}
	calls := g.calls(audit.ActionRetentionPass)
	if len(calls) != 1 || !strings.Contains(calls[0].detail["gc_error"].(string), "cannot be collected") {
		t.Fatalf("records %+v", calls)
	}
}

// Every delete asks IndexReady again once it holds the image's lock (Plan S
// ruling S81, review 1 I1): a PUT that held the lock while the delete
// waited, and whose index write failed, leaves a graph without its index or
// its tag, from which the delete would remove a child of a stored index.
func TestOCIDeletesAskIndexReadyUnderTheLock(t *testing.T) {
	for name, del := range map[string]func(g *rig, digest string) error{
		"client": func(g *rig, d string) error { return g.svc.DeleteManifest(ctx, ci, g.repo, "app", d) },
		"admin": func(g *rig, d string) error {
			_, err := g.svc.DeleteUnit(ctx, ci, g.repo, OCIDigestUnit("app", hexOf(d)))
			return err
		},
		"retention": func(g *rig, d string) error {
			u, err := ociUnits{g.ix}.Unit(ctx, g.repo, OCIDigestUnit("app", hexOf(d)))
			if err != nil {
				return err
			}
			_, err = g.svc.deleteOCIUnit(ctx, admin, g.repo, u)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			g := ociRig(t)
			child := g.simpleImage("app", "", "c")
			pub := g.mustPush("app", "", imageIndexOf(child))
			unlock := g.eng.PackageLock("tools", "app")
			done := make(chan error, 1)
			go func() { done <- del(g, child) }()
			waitForLock(t)
			// The PUT that held it: the index committed to the store, its row
			// lost, the hosted index marked stale (HostedIndexFailed).
			if err := g.ix.Delete("tools", store.HostedUpstream, OCIManifestKey("app", hexOf(pub))); err != nil {
				t.Fatal(err)
			}
			if err := g.ix.MarkHostedStale(); err != nil {
				t.Fatal(err)
			}
			unlock()
			if err := <-done; !errors.Is(err, ErrIndexNotReady) {
				t.Fatalf("delete: %v", err)
			}
			if !g.manifestThere("app", child) || !g.manifestThere("app", pub) {
				t.Fatal("the child or its index went")
			}
		})
	}
}

// waitForLock returns once a goroutine waits for a package lock: the
// stacks are the only place a test outside the cache package sees it.
func waitForLock(t *testing.T) {
	t.Helper()
	buf := make([]byte, 1<<20)
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		if strings.Contains(string(buf[:runtime.Stack(buf, true)]), "internal/cache.(*lockMap[...]).Lock") {
			return
		}
	}
	t.Fatal("nothing waited for the lock")
}

// A client's delete by digest reads the immutable tags from their records,
// the truth (Plan S rulings S27, S81): a tag whose row never reached the
// index, while nothing marked it stale, still refuses it.
func TestDeleteManifestReadsImmutableTagsFromTheRecords(t *testing.T) {
	g := ociRig(t, func(r *config.Repo) {
		r.ImmutableTags = &config.Pattern{Source: `v.*`, RE: regexp.MustCompile(`^(?:v.*)$`)}
	})
	d := g.simpleImage("app", "v1", "a")
	if err := g.ix.DeletePointer("tools", store.RecordTags, "app", "v1"); err != nil {
		t.Fatal(err)
	}
	var imm *ImmutableTagError
	if err := g.svc.DeleteManifest(ctx, ci, g.repo, "app", d); !errors.As(err, &imm) || imm.Tag != "v1" {
		t.Fatalf("delete: %v", err)
	}
	if !g.manifestThere("app", d) {
		t.Fatal("the manifest of an immutable tag went")
	}
}

// An image holds at most maxOCIImageTags tags (Plan S ruling S84, review 1
// I4): a new one past it is refused and audited, read from records/ so that
// pushes by tag keep the bound while the index is stale; a move of a tag it
// has is not a new one; tags/list lists them all.
func TestOCITagsAreBounded(t *testing.T) {
	defer func(n int) { maxOCIImageTags = n }(maxOCIImageTags)
	maxOCIImageTags = 3
	g := ociRig(t)
	d := g.simpleImage("app", "t0", "a")
	e := g.simpleImage("app", "t1", "b")
	if err := g.svc.SetTag(ctx, ci, g.repo, "app", "t2", d); err != nil {
		t.Fatal(err)
	}
	g.audit.reset()
	if err := g.svc.SetTag(ctx, ci, g.repo, "app", "t3", d); !errors.Is(err, ErrOCITooManyTags) || !errors.Is(err, ErrInvalid) {
		t.Fatalf("a fourth tag: %v", err)
	}
	if _, err := g.pushManifest("app", "t4", image(g.blob("config a"), g.blob("layer a"))); !errors.Is(err, ErrOCITooManyTags) {
		t.Fatalf("a push by a fourth tag: %v", err)
	}
	if calls := g.calls(audit.ActionTagSet); len(calls) != 2 || calls[0].result != audit.ResultRefused || calls[0].detail["reason"] != "too many tags" {
		t.Fatalf("audit %+v", calls)
	}
	if err := g.svc.SetTag(ctx, ci, g.repo, "app", "t2", e); err != nil {
		t.Fatalf("a move: %v", err)
	}
	if tags, err := g.svc.OCITags(ctx, g.repo, "app"); err != nil || strings.Join(tags, ",") != "t0,t1,t2" {
		t.Fatalf("tags %q %v", tags, err)
	}
	if err := g.ix.MarkHostedStale(); err != nil {
		t.Fatal(err)
	}
	if err := g.svc.SetTag(ctx, ci, g.repo, "app", "t3", d); !errors.Is(err, ErrOCITooManyTags) {
		t.Fatalf("while the index is stale: %v", err)
	}
}

// npm's dist-tag bound, maxPackageTags (Plan R final review I1), is not an
// image's (Plan S ruling S84; Plan S integration ruling S120): an image
// over it takes new tags, Pointers and tags/list give every one, the resync
// writes every row back, and a delete by digest removes every tag, record
// and row. Before S120, Pointers cut an oci image's tags at npm's bound.
func TestOCITagsAreNotHeldToTheDistTagBound(t *testing.T) {
	defer func(n int) { maxPackageTags = n }(maxPackageTags)
	maxPackageTags = 2
	g := ociRig(t)
	d := g.simpleImage("app", "t0", "a")
	for _, tag := range []string{"t1", "t2", "t3"} {
		if err := g.svc.SetTag(ctx, ci, g.repo, "app", tag, d); err != nil {
			t.Fatalf("tag %s past npm's bound: %v", tag, err)
		}
	}
	want := "t0,t1,t2,t3"
	names := func() string {
		t.Helper()
		ps, err := g.svc.Pointers(ctx, "tools", "app")
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, p := range ps {
			out = append(out, p.Name)
		}
		return strings.Join(out, ",")
	}
	if got := names(); got != want {
		t.Fatalf("Pointers %q, want %q", got, want)
	}
	if tags, err := g.svc.OCITags(ctx, g.repo, "app"); err != nil || strings.Join(tags, ",") != want {
		t.Fatalf("tags/list %q %v", tags, err)
	}
	if err := g.ix.MarkHostedStale(); err != nil {
		t.Fatal(err)
	}
	if ok, err := g.svc.Resync(ctx); err != nil || !ok {
		t.Fatalf("resync %v %v", ok, err)
	}
	if got := names(); got != want {
		t.Fatalf("Pointers after the resync %q, want %q", got, want)
	}
	if err := g.svc.DeleteManifest(ctx, ci, g.repo, "app", d); err != nil {
		t.Fatal(err)
	}
	if ps, err := g.ix.Pointers("tools", store.RecordTags, "app"); err != nil || len(ps) != 0 {
		t.Fatalf("rows after the delete %+v %v", ps, err)
	}
	if left, err := g.st.PointerNames(ctx, "tools", store.RecordTags, "app", 10); err != nil || len(left) != 0 {
		t.Fatalf("records after the delete %q %v", left, err)
	}
}

// The resync's rules for what it cannot read (Plan R rulings R35, R44 and
// its final review's hold limited to configured hosted repos) hold for an
// oci tag record: a hosted oci repo is a configured hosted repo, so an
// unreadable tag record keeps the hosted part stale, and what reads the
// index (tags/list) answers ErrIndexNotReady, while a pull by another tag,
// read from its record (Plan S ruling S7), still resolves. Once readable,
// the next resync clears the mark and the row is back.
func TestAnUnreadableOCITagRecordKeepsTheResyncMark(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads every file")
	}
	g := ociRig(t)
	d := g.simpleImage("app", "v1", "a")
	if err := g.svc.SetTag(ctx, ci, g.repo, "app", "v2", d); err != nil {
		t.Fatal(err)
	}
	if err := g.ix.DeletePointer("tools", store.RecordTags, "app", "v2"); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(g.st.Root(), "records", "tools", store.RecordTags, "app", "v2.json")
	if err := os.Chmod(path, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(path, 0o600) })
	if err := g.ix.MarkHostedStale(); err != nil {
		t.Fatal(err)
	}
	if cleared, err := g.svc.Resync(ctx); cleared || err == nil || !strings.Contains(err.Error(), path) {
		t.Fatalf("resync over an unreadable tag record: cleared %v, %v", cleared, err)
	}
	if _, err := g.svc.OCITags(ctx, g.repo, "app"); !errors.Is(err, ErrIndexNotReady) {
		t.Fatalf("tags/list while stale: %v", err)
	}
	if got, err := g.svc.ResolveTag(ctx, g.repo, "app", "v1"); err != nil || got != d {
		t.Fatalf("a pull by tag while stale: %q %v", got, err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	if cleared, err := g.svc.Resync(ctx); !cleared || err != nil {
		t.Fatalf("resync once readable: cleared %v, %v", cleared, err)
	}
	if tags, err := g.svc.OCITags(ctx, g.repo, "app"); err != nil || strings.Join(tags, ",") != "v1,v2" {
		t.Fatalf("tags after the resync %q %v", tags, err)
	}
}

// ociRows writes n manifest rows of the image app into the index, each a
// referrer of subject whose summary carries annotations of annBytes: what a
// writer can push (review 1 probes W4).
func ociRows(t *testing.T, g *rig, n int, subject string, annBytes int) {
	t.Helper()
	ann := map[string]string{"org.example.note": strings.Repeat("x", annBytes)}
	for i := 0; i < n; i++ {
		sum := ociSummary{MediaType: imageManifest, ArtifactType: "application/vnd.example", Subject: subject,
			Blobs: []string{fakeHex(-1)}, Annotations: ann}
		doc, _ := json.Marshal(sum)
		h := fakeHex(i)
		row := index.Row{Repo: "tools", Upstream: store.HostedUpstream, Key: OCIManifestKey("app", h), Kind: string(store.KindManifest),
			Name: "app", Size: int64(len(doc)), SHA256: h, FetchedAt: g.clock.now(), PublishedAt: g.clock.now(),
			Version: "sha256:" + h, Summary: string(doc)}
		if err := g.ix.Upsert(row); err != nil {
			t.Fatal(err)
		}
	}
}

// fakeHex is a made-up digest's hex of i.
func fakeHex(i int) string {
	s := sha256.Sum256([]byte(fmt.Sprint("probe", i)))
	return hex.EncodeToString(s[:])
}

// liveHeap is the heap in use once the garbage is collected.
func liveHeap() uint64 {
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return m.HeapAlloc
}

// The retention graph keeps digests, times and flags of each manifest, not
// its summary or its annotations (Plan S ruling S85, review 1 I5): at
// 10,000 manifests with 2 KiB of annotations each, it holds a few MiB, not
// the 40 MiB of their summaries.
func TestTheRetentionGraphHoldsNoSummaries(t *testing.T) {
	if testing.Short() {
		t.Skip("writes 10,000 index rows")
	}
	g := ociRig(t)
	const n = 10000
	ociRows(t, g, n, fakeHex(1<<30), 2<<10)
	before := liveHeap()
	graphs, err := ociGraphs(ctx, g.ix, "tools", "app")
	if err != nil {
		t.Fatal(err)
	}
	held := int64(liveHeap()) - int64(before)
	if len(graphs["app"].nodes) != n {
		t.Fatalf("nodes %d", len(graphs["app"].nodes))
	}
	for _, nd := range graphs["app"].nodes {
		if nd.sum.Annotations != nil || nd.sum.Blobs != nil {
			t.Fatal("a node keeps its annotations or its layers")
		}
	}
	if held > 16<<20 {
		t.Fatalf("the graph of %d manifests holds %d MiB", n, held>>20)
	}
	t.Logf("the graph of %d manifests holds %.1f MiB", n, float64(held)/(1<<20))
	runtime.KeepAlive(graphs)
}

// allocated is what f allocates, garbage included.
func allocated(f func()) uint64 {
	runtime.GC()
	var a, b runtime.MemStats
	runtime.ReadMemStats(&a)
	f()
	runtime.ReadMemStats(&b)
	return b.TotalAlloc - a.TotalAlloc
}

// The referrers API looks through at most maxOCIReferrerRows manifests of
// an image, else ErrTooManyFiles (Plan S rulings S15, S82, S100; review 1
// I2).
func TestReferrersLookThroughABoundedImage(t *testing.T) {
	defer func(n int) { maxOCIReferrerRows = n }(maxOCIReferrerRows)
	maxOCIReferrerRows = 5
	g := ociRig(t)
	subject := fakeHex(1 << 30)
	ociRows(t, g, 5, subject, 10)
	if refs, next, err := g.svc.Referrers(ctx, g.repo, "app", "sha256:"+subject, "", ""); err != nil || len(refs) != 5 || next != "" {
		t.Fatalf("at the bound: %d %q %v", len(refs), next, err)
	}
	ociRows(t, g, 6, subject, 10)
	if _, _, err := g.svc.Referrers(ctx, g.repo, "app", "sha256:"+subject, "", ""); !errors.Is(err, ErrTooManyFiles) {
		t.Fatalf("past the bound: %v", err)
	}
}

// The referrers API reads only the manifests that name the subject, and
// answers pages of about 4 MiB (Plan S rulings S82, S100; review 1 I2): a
// request for a digest nothing refers to allocates next to nothing however
// large the image's summaries are, and one for a digest 600 signatures of
// 16 KiB of annotations refer to allocates a page's worth, not the lot.
func TestReferrersReadOnlyTheirCandidatesAndPage(t *testing.T) {
	g := ociRig(t)
	subject, other := fakeHex(1<<30), fakeHex(1<<29)
	ociRows(t, g, 600, subject, 16<<10-64)
	// Another subject, and an annotation that spells this one: neither is
	// a referrer of it.
	for i := 1000; i < 1300; i++ {
		sum := ociSummary{MediaType: imageManifest, Subject: other, Annotations: map[string]string{"subject": subject,
			"note": strings.Repeat("y", 16<<10-128)}}
		doc, _ := json.Marshal(sum)
		h := fakeHex(i)
		if err := g.ix.Upsert(index.Row{Repo: "tools", Upstream: store.HostedUpstream, Key: OCIManifestKey("app", h), Kind: string(store.KindManifest),
			Name: "app", Size: 1, SHA256: h, FetchedAt: g.clock.now(), Summary: string(doc)}); err != nil {
			t.Fatal(err)
		}
	}
	if n := allocated(func() {
		refs, next, err := g.svc.Referrers(ctx, g.repo, "app", "sha256:"+fakeHex(7), "", "")
		if err != nil || len(refs) != 0 || next != "" {
			t.Fatalf("no referrer: %d %q %v", len(refs), next, err)
		}
	}); n > 1<<20 {
		t.Fatalf("a digest nothing refers to allocated %d KiB", n>>10)
	}
	var all []string
	after := ""
	for pages := 0; ; pages++ {
		var refs []OCIReferrer
		var next string
		n := allocated(func() {
			var err error
			refs, next, err = g.svc.Referrers(ctx, g.repo, "app", "sha256:"+subject, "", after)
			if err != nil {
				t.Fatal(err)
			}
		})
		size := 0
		for _, r := range refs {
			size += r.encodedSize()
			all = append(all, r.Digest)
		}
		if size > maxOCIReferrersPage || n > 6*maxOCIReferrersPage {
			t.Fatalf("a page of %d referrers: %d bytes, %d MiB allocated", len(refs), size, n>>20)
		}
		if next == "" {
			if pages < 2 {
				t.Fatalf("%d pages", pages+1)
			}
			break
		}
		if next != refs[len(refs)-1].Digest {
			t.Fatalf("next %s", next)
		}
		after = next
	}
	if len(all) != 600 || !slices.IsSorted(all) || len(slices.Compact(slices.Clone(all))) != 600 {
		t.Fatalf("%d referrers over the pages", len(all))
	}
}

// A layer used a moment ago keeps its grace while the statistics worker
// flushes its stamp: drained and not yet written to the index, the stamp is
// still what the sweep reads (Plan S ruling S87, review 1 m1).
func TestADrainedStampKeepsItsLayer(t *testing.T) {
	g := ociRig(t)
	d := g.blob("old unreferenced layer")
	g.clock.advance(OCIBlobGrace + time.Hour)
	g.svc.TouchOCIBlob("tools", hexOf(d))
	batch := g.eng.Stamps().Drain() // the flush drained, and has not applied
	if rep, err := g.svc.Run(ctx, admin, g.repo, false); err != nil || rep.GCBlobs != 0 || !g.blobThere(d) {
		t.Fatalf("between the drain and the write: %+v %v", rep, err)
	}
	if err := g.ix.ApplyAccess(batch); err != nil {
		t.Fatal(err)
	}
	g.eng.Stamps().Applied()
	if rep, err := g.svc.Run(ctx, admin, g.repo, false); err != nil || rep.GCBlobs != 0 || !g.blobThere(d) {
		t.Fatalf("written: %+v %v", rep, err)
	}
}

// The same layer uploaded or mounted again is a use, noted under the
// layer's lock before the push is answered, not after by the format (Plan
// S ruling S87): a sweep that takes the lock next sees it.
func TestAnIdenticalLayerIsAUseUnderItsLock(t *testing.T) {
	g := ociRig(t)
	other := &config.Repo{Name: "other", Type: config.TypeHosted, Format: config.FormatOCI, MaxUpload: 1 << 20}
	g.cfg.Repos = append(g.cfg.Repos, other)
	d := g.blob("layer")
	if _, err := g.svc.PublishBlob(ctx, OCIBlobUpload{Repo: other, Digest: d, Body: strings.NewReader("layer"), Length: 5, Caller: ci}); err != nil {
		t.Fatal(err)
	}
	g.clock.advance(OCIBlobGrace + time.Hour)
	g.eng.Stamps().Drain()
	g.eng.Stamps().Applied()
	id := g.id(OCIBlobKey(hexOf(d)))
	if _, err := g.svc.PublishBlob(ctx, OCIBlobUpload{Repo: g.repo, Digest: d, Body: strings.NewReader("layer"), Length: 5, Caller: ci}); !errors.Is(err, ErrIdentical) {
		t.Fatal(err)
	}
	if at := g.eng.Stamps().Peek(id); !at.Equal(g.clock.now()) {
		t.Fatalf("an identical upload: stamp %v", at)
	}
	g.eng.Stamps().Drain()
	g.eng.Stamps().Applied()
	if _, err := g.svc.MountBlob(ctx, ci, g.repo, other, d); !errors.Is(err, ErrIdentical) {
		t.Fatal(err)
	}
	if at := g.eng.Stamps().Peek(id); !at.Equal(g.clock.now()) {
		t.Fatalf("an identical mount: stamp %v", at)
	}
}

// An oci delete leaves no tombstone (Plan S ruling S2), so a delete a crash
// cut after the sidecar and the bytes went, before the row, is finished by
// reconcile from the store alone (Plan S ruling S88, review 1 m2): a row
// whose sidecar and bytes are both gone goes, and is no loss. One whose
// sidecar stands over bytes that are gone is still a loss.
func TestReconcileFinishesACutOCIDelete(t *testing.T) {
	g := ociRig(t)
	layer := g.blob("layer to collect")
	d := g.simpleImage("app", "", "m")
	for _, key := range []string{OCIBlobKey(hexOf(layer)), OCIManifestKey("app", hexOf(d))} {
		id := g.id(key)
		if err := g.st.Delete(ctx, id); err != nil {
			t.Fatal(err)
		}
		row, ok, _ := g.ix.Get("tools", store.HostedUpstream, key)
		if !ok {
			t.Fatal("no row to finish")
		}
		if done, err := g.svc.FinishDeleted(ctx, id, row.SHA256, row.PublishedAt); err != nil || !done {
			t.Fatalf("%s: done %v %v", key, done, err)
		}
		if _, ok, _ := g.ix.Get("tools", store.HostedUpstream, key); ok {
			t.Fatalf("%s: the row stayed", key)
		}
	}
	// A loss: the sidecar stands, the manifest's bytes are gone.
	lost := g.simpleImage("app", "", "lost")
	id := g.id(OCIManifestKey("app", hexOf(lost)))
	if err := os.Remove(g.st.Root() + "/objects/tools/_hosted/" + id.Key); err != nil {
		t.Fatal(err)
	}
	row, _, _ := g.ix.Get("tools", store.HostedUpstream, id.Key)
	if done, err := g.svc.FinishDeleted(ctx, id, row.SHA256, row.PublishedAt); err != nil || done {
		t.Fatalf("a loss was finished: %v %v", done, err)
	}
	if _, err := g.st.Sidecar(ctx, id); err != nil {
		t.Fatalf("the sidecar of a loss went: %v", err)
	}
}

// A layer whose reference sidecar is lost while its bytes stay in the
// shared tree is not a delete cut short (Plan S ruling S105, re-review 1
// I-new-1): the bytes are there, so FinishDeleted leaves the row and the
// bytes, and reconcile reports the layer for repair instead of removing
// what a stored manifest still names. Accept-missing does not take it for
// lost either.
func TestReconcileKeepsAReferencedLayerThatLostItsSidecar(t *testing.T) {
	g := ociRig(t)
	d := g.simpleImage("app", "v1", "a")
	layer := "sha256:" + sum("layer a")
	key := OCIBlobKey(hexOf(layer))
	id := g.id(key)
	if err := os.Remove(g.st.Root() + "/meta/tools/_hosted/" + key + ".json"); err != nil {
		t.Fatal(err)
	}
	if there, err := g.st.HasObject(ctx, id); err != nil || !there {
		t.Fatalf("HasObject of a layer in blobs/ without its sidecar: %v %v", there, err)
	}
	row, ok, _ := g.ix.Get("tools", store.HostedUpstream, key)
	if !ok {
		t.Fatal("no row")
	}
	if done, err := g.svc.FinishDeleted(ctx, id, row.SHA256, row.PublishedAt); err != nil || done {
		t.Fatalf("finish deleted: %v %v", done, err)
	}
	if _, ok, _ := g.ix.Get("tools", store.HostedUpstream, key); !ok {
		t.Fatal("the row went")
	}
	if rep, err := g.svc.AcceptMissing(ctx, admin, g.repo); err != nil || rep.Objects != 0 {
		t.Fatalf("accept-missing %+v %v", rep, err)
	}
	if _, err := os.Lstat(g.st.BlobPath(hexOf(layer))); err != nil || !g.manifestThere("app", d) {
		t.Fatalf("the bytes of a referenced layer went: %v", err)
	}
}

// A tag leaving a manifest whose record cannot take the time it lost it
// does not leave (Plan S ruling S89, review 1 m3): untagged_days would
// count from the publish and could delete the manifest at the next pass.
// Nothing is audited as done, and the tag still points where it did.
func TestATagStaysWhenUntaggedAtCannotBeWritten(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes every directory")
	}
	g := ociRig(t)
	d := g.simpleImage("app", "v1", "a")
	e := g.simpleImage("app", "", "b")
	dir := g.st.Root() + "/meta/tools/_hosted/manifests/app/-/sha256"
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o700) })
	g.audit.reset()
	if err := g.svc.SetTag(ctx, ci, g.repo, "app", "v1", e); err == nil {
		t.Fatal("the move went through")
	}
	if err := g.svc.Untag(ctx, ci, g.repo, "app", "v1"); err == nil {
		t.Fatal("the untag went through")
	}
	for _, c := range g.audit.recorded() {
		if c.result == audit.ResultOK {
			t.Fatalf("audited as done: %+v", c)
		}
	}
	if got, err := g.svc.ResolveTag(ctx, g.repo, "app", "v1"); err != nil || got != d {
		t.Fatalf("tag %q %v", got, err)
	}
	os.Chmod(dir, 0o700)
	if err := g.svc.SetTag(ctx, ci, g.repo, "app", "v1", e); err != nil {
		t.Fatal(err)
	}
}

// A manifest that names one layer many times has it looked at once, under
// the repo's collection lock, which every manifest PUT of the repo waits
// for (Plan S ruling S91, review 1 m5).
func TestAManifestsLayersAreLookedAtOnce(t *testing.T) {
	g := ociRig(t)
	cfg, layer := g.blob("config"), g.blob("layer")
	m := image(cfg)
	for range 1000 {
		m.Layers = append(m.Layers, OCIDescriptor{Digest: layer, MediaType: imageLayer})
	}
	idx := imageIndexOf(g.simpleImage("app", "", "child"))
	idx.Manifests = append(idx.Manifests, idx.Manifests[0], idx.Manifests[0])
	g.st.mu.Lock()
	g.st.stats = map[string]int{}
	g.st.mu.Unlock()
	g.mustPush("app", "v1", m)
	g.mustPush("app", "multi", idx)
	g.st.mu.Lock()
	defer g.st.mu.Unlock()
	for _, key := range []string{OCIBlobKey(hexOf(layer)), OCIBlobKey(hexOf(cfg)), OCIManifestKey("app", hexOf(idx.Manifests[0].Digest))} {
		if n := g.st.stats[key]; n != 1 {
			t.Errorf("%s looked at %d times", key, n)
		}
	}
}

// An admin's delete of a referrer by its digest deletes it, its subject
// kept or not: naming the digest is the intent (Plan S ruling S93, review
// 1 m7). A child of a kept index is still refused.
func TestAnAdminDeletesAReferrerByItsDigest(t *testing.T) {
	g := ociRig(t)
	subj := g.simpleImage("app", "v1", "a")
	sig := image(g.blob("sig config"), g.blob("sig layer"))
	sig.Subject = subj
	sd := g.mustPush("app", "sha256-"+hexOf(subj)+".sig", sig)
	n, err := g.svc.DeleteUnit(ctx, ci, g.repo, OCIDigestUnit("app", hexOf(sd)))
	if err != nil || n != 1 || g.manifestThere("app", sd) || !g.manifestThere("app", subj) {
		t.Fatalf("delete of a referrer: %d %v, there %v", n, err, g.manifestThere("app", sd))
	}
	if tags := g.ociTags("app"); len(tags) != 1 || tags["v1"] != subj {
		t.Fatalf("tags %v", tags)
	}
	child := g.simpleImage("app", "", "c")
	g.mustPush("app", "multi", imageIndexOf(child))
	var ref *ReferencedError
	if _, err := g.svc.DeleteUnit(ctx, ci, g.repo, OCIDigestUnit("app", hexOf(child))); !errors.As(err, &ref) {
		t.Fatalf("a child of a kept index: %v", err)
	}
}

// An immutable tag whose record does not decode is not taken for no tag:
// its re-point is refused, audited (Plan S ruling S94, review 1 m8).
func TestAnUndecodableImmutableTagIsNotMoved(t *testing.T) {
	g := ociRig(t, func(r *config.Repo) {
		r.ImmutableTags = &config.Pattern{Source: `v.*`, RE: regexp.MustCompile(`^(?:v.*)$`)}
	})
	g.simpleImage("app", "v1", "a")
	e := g.simpleImage("app", "", "b")
	path := g.st.Root() + "/records/" + store.PointerKey("tools", store.RecordTags, "app", "v1")
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	g.audit.reset()
	if err := g.svc.SetTag(ctx, ci, g.repo, "app", "v1", e); !errors.Is(err, ErrUnreadable) {
		t.Fatalf("re-point: %v", err)
	}
	if calls := g.calls(audit.ActionTagSet); len(calls) != 1 || calls[0].result != audit.ResultRefused || calls[0].detail["reason"] != "unreadable" {
		t.Fatalf("audit %+v", calls)
	}
	if b, _ := os.ReadFile(path); string(b) != "{not json" {
		t.Fatalf("the record was rewritten: %s", b)
	}
	// A tag immutable_tags does not cover is repaired by a set.
	path = g.st.Root() + "/records/" + store.PointerKey("tools", store.RecordTags, "app", "latest")
	if err := g.svc.SetTag(ctx, ci, g.repo, "app", "latest", e); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := g.svc.SetTag(ctx, ci, g.repo, "app", "latest", e); err != nil {
		t.Fatalf("a mutable tag: %v", err)
	}
}

// A hold by a tag holds the manifest the tag points to when it is placed,
// and says which (Plan S ruling S96, review 1 m10); its release by the tag
// releases that manifest while the tag still points there, and once the tag
// has moved is refused, naming the digest to release by: it never frees the
// manifest the tag points to now, which another hold may keep.
func TestAHoldByTagIsTheManifestItWasPlacedOn(t *testing.T) {
	g := ociRig(t)
	d := g.simpleImage("app", "v1", "a")
	e := g.simpleImage("app", "", "b")
	held, err := g.svc.HoldUnit(ctx, ci, g.repo, "app:v1", "prod")
	if want := OCIDigestUnit("app", hexOf(d)); err != nil || held != want {
		t.Fatalf("hold: %q %v, want %q", held, err, want)
	}
	if err := g.svc.Release(ctx, ci, g.repo, "app:v1"); err != nil {
		t.Fatalf("release while the tag is there: %v", err)
	}
	if _, err := g.svc.HoldUnit(ctx, ci, g.repo, "app:v1", "prod"); err != nil {
		t.Fatal(err)
	}
	if err := g.svc.SetTag(ctx, ci, g.repo, "app", "v1", e); err != nil {
		t.Fatal(err)
	}
	if err := g.svc.Hold(ctx, ci, g.repo, OCIDigestUnit("app", hexOf(e)), "other"); err != nil {
		t.Fatal(err)
	}
	err = g.svc.Release(ctx, ci, g.repo, "app:v1")
	if !errors.Is(err, ErrNotHeld) || !strings.Contains(err.Error(), OCIDigestUnit("app", "")) {
		t.Fatalf("release after the tag moved: %v", err)
	}
	for _, digest := range []string{d, e} {
		m, err := g.st.Sidecar(ctx, g.id(OCIManifestKey("app", hexOf(digest))))
		if err != nil || m.Record.Hold == nil {
			t.Fatalf("%s lost its hold: %v", digest, err)
		}
	}
	if err := g.svc.Release(ctx, ci, g.repo, OCIDigestUnit("app", hexOf(d))); err != nil {
		t.Fatalf("release by digest: %v", err)
	}
}

// A delete by digest of a manifest with many tags removes their records in
// one batch (Plan S ruling S103): one DeleteRecords call, whose directory
// syncs follow the distinct directories and not the tags
// (store.TestDeleteRecordsSyncsEachDirectoryOnce), and no DeleteRecord
// per tag. Every tag.delete is audited before anything changes, then the
// delete, as before; the records and the rows of every tag go.
func TestADeleteByDigestRemovesItsTagsInOneBatch(t *testing.T) {
	g := ociRig(t)
	a := g.simpleImage("app", "t0", "a")
	const tags = 40
	for i := 1; i < tags; i++ {
		if err := g.svc.SetTag(ctx, ci, g.repo, "app", fmt.Sprintf("t%d", i), a); err != nil {
			t.Fatal(err)
		}
	}
	g.audit.reset()
	g.st.mu.Lock()
	g.st.recordDeletes, g.st.recordBatches = 0, nil
	g.st.mu.Unlock()
	if err := g.svc.DeleteManifest(ctx, ci, g.repo, "app", a); err != nil {
		t.Fatal(err)
	}
	g.st.mu.Lock()
	deletes, batches := g.st.recordDeletes, slices.Clone(g.st.recordBatches)
	g.st.mu.Unlock()
	if deletes != 0 || !slices.Equal(batches, []int{tags}) {
		t.Fatalf("DeleteRecord calls %d, DeleteRecords batches %v; want 0, [%d]", deletes, batches, tags)
	}
	if n, err := g.st.PointerNames(ctx, "tools", store.RecordTags, "app", 10); err != nil || len(n) != 0 {
		t.Fatalf("tag records left: %v %v", n, err)
	}
	if left := g.ociTags("app"); len(left) != 0 || g.manifestThere("app", a) {
		t.Fatalf("tags %v, manifest there %v", left, g.manifestThere("app", a))
	}
	var got []string
	for _, c := range g.audit.recorded() {
		got = append(got, c.action+" "+c.result)
	}
	want := append(slices.Repeat([]string{"tag.delete ok"}, tags), "delete ok")
	if !slices.Equal(got, want) {
		t.Fatalf("audit %q", got)
	}
}

// A batch that fails part way keeps applyTagsLocked's rule (Plan S ruling
// S103): the changes before the failing one stand, records and rows; the
// failing one is audited failed; the ones after it, and the manifest,
// stay. Nothing is audited as done that did not happen beyond what was
// audited before the change, fail closed (hosted spec §9).
func TestAFailedTagBatchKeepsTheChangesBeforeIt(t *testing.T) {
	g := ociRig(t)
	a := g.simpleImage("app", "t0", "a")
	for i := 1; i < 6; i++ {
		if err := g.svc.SetTag(ctx, ci, g.repo, "app", fmt.Sprintf("t%d", i), a); err != nil {
			t.Fatal(err)
		}
	}
	g.audit.reset()
	g.st.mu.Lock()
	g.st.deleteRecordsFailAt = 2
	g.st.mu.Unlock()
	if err := g.svc.DeleteManifest(ctx, ci, g.repo, "app", a); !errors.Is(err, errRecordRemoval) {
		t.Fatalf("DeleteManifest: %v", err)
	}
	g.st.mu.Lock()
	g.st.deleteRecordsFailAt = -1
	g.st.mu.Unlock()
	records, err := g.st.PointerNames(ctx, "tools", store.RecordTags, "app", 10)
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(records)
	rows := slices.Sorted(maps.Keys(g.ociTags("app")))
	want := []string{"t2", "t3", "t4", "t5"}
	if !slices.Equal(records, want) || !slices.Equal(rows, want) {
		t.Fatalf("records %v, rows %v; want %v", records, rows, want)
	}
	if !g.manifestThere("app", a) {
		t.Fatal("the manifest went")
	}
	var failed []string
	for _, c := range g.audit.recorded() {
		switch {
		case c.action == "delete":
			t.Fatalf("the delete was audited: %+v", c)
		case c.result == audit.ResultFailed:
			failed = append(failed, fmt.Sprint(c.action, " ", c.detail["tag"]))
		}
	}
	if !slices.Equal(failed, []string{"tag.delete t2"}) {
		t.Fatalf("failed records %q", failed)
	}
	// The next delete finishes the job.
	if err := g.svc.DeleteManifest(ctx, ci, g.repo, "app", a); err != nil || g.manifestThere("app", a) {
		t.Fatalf("the delete after: %v", err)
	}
}

// Retention and admin deletes of a digest unit with many tags write the
// manifest's untagged_at once, not once per tag (Plan S ruling S103): the
// tags all leave the same manifest.
func TestAnAdminDeleteMarksTheManifestUntaggedOnce(t *testing.T) {
	g := ociRig(t)
	a := g.simpleImage("app", "t0", "a")
	for i := 1; i < 10; i++ {
		if err := g.svc.SetTag(ctx, ci, g.repo, "app", fmt.Sprintf("t%d", i), a); err != nil {
			t.Fatal(err)
		}
	}
	g.st.mu.Lock()
	g.st.putMetas = map[string]int{}
	g.st.mu.Unlock()
	if n, err := g.svc.DeleteUnit(ctx, admin, g.repo, "app@"+a); err != nil || n != 1 {
		t.Fatalf("DeleteUnit: %d %v", n, err)
	}
	g.st.mu.Lock()
	rewrites := g.st.putMetas[OCIManifestKey("app", hexOf(a))]
	g.st.mu.Unlock()
	if rewrites > 1 {
		t.Fatalf("the manifest's sidecar was rewritten %d times", rewrites)
	}
	if g.manifestThere("app", a) || len(g.ociTags("app")) != 0 {
		t.Fatal("the unit stayed")
	}
}

// TestDeletePackageRefusesAnOCIRepo: an image is not a package whose files
// go at once. Its manifests go through DeleteManifest, retention or an
// admin's DeleteUnit, which keep immutable tags, holds and the parents of a
// kept index (Plan S ruling S121).
func TestDeletePackageRefusesAnOCIRepo(t *testing.T) {
	g := ociRig(t)
	g.simpleImage("app", "t0", "a")
	n, err := g.svc.DeletePackage(ctx, ci, g.repo, "app")
	if !errors.Is(err, ErrInvalid) || n != 0 {
		t.Fatalf("DeletePackage on an oci repo = %d, %v, want 0 and ErrInvalid", n, err)
	}
	if got, err := g.svc.ResolveTag(ctx, g.repo, "app", "t0"); err != nil || got == "" {
		t.Fatalf("the image's tag after a refused DeletePackage: %q, %v", got, err)
	}
}

// moveManifestSidecar moves the sidecar of a stored manifest to another key
// under meta/, rewritten to name it, and removes the manifest's bytes: what
// the store then holds is a record under manifests/ at that key.
func (g *rig) moveManifestSidecar(img, digest, key string) {
	g.t.Helper()
	id := g.id(OCIManifestKey(img, hexOf(digest)))
	m, err := g.st.Sidecar(ctx, id)
	if err != nil {
		g.t.Fatal(err)
	}
	m.Key = key
	b, err := m.Encode()
	if err != nil {
		g.t.Fatal(err)
	}
	root := g.st.Root()
	dst := root + "/meta/tools/_hosted/" + key + ".json"
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		g.t.Fatal(err)
	}
	if err := os.WriteFile(dst, b, 0o600); err != nil {
		g.t.Fatal(err)
	}
	for _, p := range []string{root + "/meta/tools/_hosted/" + id.Key + ".json", root + "/objects/tools/_hosted/" + id.Key} {
		if err := os.Remove(p); err != nil {
			g.t.Fatal(err)
		}
	}
}

// A sidecar under manifests/ whose key is not a manifest's stops the
// collection, the error naming its key (Plan S final review T6-61): what it
// references cannot be told, and skipping it would leave the layers its
// record names unmarked.
func TestAManifestRecordAtAStrayKeyStopsTheCollection(t *testing.T) {
	g := ociRig(t)
	d := g.simpleImage("app", "", "a")
	g.moveManifestSidecar("app", d, "manifests/stray")
	g.clock.advance(OCIBlobGrace + time.Hour)
	g.audit.reset()
	rep, err := g.svc.Run(ctx, admin, g.repo, false)
	if err != nil || rep.GC || rep.GCBlobs != 0 {
		t.Fatalf("run: %+v %v", rep, err)
	}
	for _, b := range []string{"sha256:" + sum("config a"), "sha256:" + sum("layer a")} {
		if !g.blobThere(b) {
			t.Fatalf("a layer the stray record names went: %s", b)
		}
	}
	calls := g.calls(audit.ActionRetentionPass)
	if len(calls) != 1 || !strings.Contains(fmt.Sprint(calls[0].detail["gc_error"]), "manifests/stray") {
		t.Fatalf("records %+v", calls)
	}
}

// The mark does not run while the hosted index is not ready (Plan S final
// review T6-61, folded in): its candidates are read from the index, and a
// resync that is owed may be putting rows back.
func TestTheMarkWaitsForTheHostedIndex(t *testing.T) {
	g := ociRig(t)
	orphan := g.blob("orphan")
	g.clock.advance(OCIBlobGrace + time.Hour)
	if err := g.ix.MarkHostedStale(); err != nil {
		t.Fatal(err)
	}
	if sw, err := g.svc.ociMark(ctx, g.repo); !errors.Is(err, ErrIndexNotReady) || sw != nil {
		t.Fatalf("mark %+v %v", sw, err)
	}
	if !g.blobThere(orphan) {
		t.Fatal("the orphan went")
	}
}

// A manifest whose sidecar is lost while its bytes stand under objects/
// stops the collection, the error naming its key (Plan S final review I2):
// the mark reads records, and one that is gone would otherwise cost the
// manifest its layers. Reconcile judges the manifest first.
func TestAManifestWithoutItsSidecarStopsTheCollection(t *testing.T) {
	g := ociRig(t)
	d := g.simpleImage("app", "", "a")
	orphan := g.blob("orphan")
	key := OCIManifestKey("app", hexOf(d))
	if err := os.Remove(g.st.Root() + "/meta/tools/_hosted/" + key + ".json"); err != nil {
		t.Fatal(err)
	}
	g.clock.advance(OCIBlobGrace + time.Hour)
	g.audit.reset()
	rep, err := g.svc.Run(ctx, admin, g.repo, false)
	if err != nil || rep.GC || rep.GCBlobs != 0 || !g.blobThere(orphan) {
		t.Fatalf("run: %+v %v, orphan there %v", rep, err, g.blobThere(orphan))
	}
	for _, b := range []string{"sha256:" + sum("config a"), "sha256:" + sum("layer a")} {
		if !g.blobThere(b) {
			t.Fatalf("a layer of a manifest without its sidecar went: %s", b)
		}
	}
	calls := g.calls(audit.ActionRetentionPass)
	if len(calls) != 1 || !strings.Contains(fmt.Sprint(calls[0].detail["gc_error"]), key) {
		t.Fatalf("records %+v", calls)
	}
}

// An index row whose summary cannot be parsed fails the graph closed, the
// error naming its key (Plan S final review T6-graphs): read as a manifest
// that references nothing, it would leave its children without their
// parent, and retention's untagged_days or a client's delete by digest
// would remove a platform manifest of a kept, immutably tagged, index.
func TestAnIndexRowWhoseSummaryCannotBeReadFailsTheGraphClosed(t *testing.T) {
	g := ociRig(t, func(r *config.Repo) {
		r.RetentionMaxFraction = 1
		r.Retention = []config.RetentionRule{{UntaggedDays: 1}}
		r.ImmutableTags = &config.Pattern{Source: `v.*`, RE: regexp.MustCompile(`^(?:v.*)$`)}
	})
	child := g.simpleImage("app", "", "c")
	idx := g.mustPush("app", "v1", imageIndexOf(child))
	key := OCIManifestKey("app", hexOf(idx))
	row, ok, err := g.ix.Get("tools", store.HostedUpstream, key)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	row.Summary = "{not json"
	if err := g.ix.Upsert(row); err != nil {
		t.Fatal(err)
	}
	g.clock.advance(5 * 24 * time.Hour)
	if err := g.svc.DeleteManifest(ctx, ci, g.repo, "app", child); err == nil || !strings.Contains(err.Error(), key) {
		t.Fatalf("a client delete of the child: %v", err)
	}
	if _, err := g.svc.Run(ctx, admin, g.repo, false); err == nil || !strings.Contains(err.Error(), key) {
		t.Fatalf("retention: %v", err)
	}
	if !g.manifestThere("app", child) || !g.manifestThere("app", idx) {
		t.Fatal("the child or its index went")
	}
}
