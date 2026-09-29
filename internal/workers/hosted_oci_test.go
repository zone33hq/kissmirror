package workers

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/auth"
	"github.com/jonhicks/kissmirror/internal/authz"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/hosted"
	"github.com/jonhicks/kissmirror/internal/store"
)

// newOCIRig is newHostedRig with a hosted oci repo, "apps", and no rules.
func newOCIRig(t *testing.T) *rig {
	t.Helper()
	g := newHostedRig(t)
	g.cfg.Repos = append(g.cfg.Repos, &config.Repo{
		Name: "apps", Type: config.TypeHosted, Format: config.FormatOCI, MaxUpload: 1 << 30, RetentionMaxFraction: 0.5,
	})
	return g
}

// putHostedBlob commits a layer of a hosted oci repo, a blob reference with
// its record, as a publish does.
func (g *rig) putHostedBlob(repo, body string) (store.ID, string) {
	g.t.Helper()
	sum := sha256.Sum256([]byte(body))
	digest := hex.EncodeToString(sum[:])
	id := store.ID{Repo: repo, Upstream: store.HostedUpstream, Key: "blobs/sha256/" + digest}
	tmp, err := g.fs.TempFile()
	if err != nil {
		g.t.Fatal(err)
	}
	if _, err := tmp.WriteString(body); err != nil {
		g.t.Fatal(err)
	}
	m := &store.Meta{
		Kind: store.KindBlob, Size: int64(len(body)), SHA256: digest, ContentType: "application/octet-stream", FetchedAt: g.clock.Now(),
		Record: &store.Record{Package: "_" + id.Key, PublishedAt: g.clock.Now(), PublishedBy: store.Publisher{Actor: "ci-bot"}},
	}
	if err := g.fs.Commit(ctx, id, tmp, m); err != nil {
		g.t.Fatal(err)
	}
	return id, digest
}

// A hosted layer is an original (Plan S ruling S3): no cleanup rule evicts
// it, and when a proxy repo's reference to the same bytes is evicted, the
// bytes stay for the hosted one; reconcile finds it whole where its bytes
// are, the shared tree, and reports it lost only when they are not the
// digest's.
func TestCleanupAndReconcileKeepAHostedLayer(t *testing.T) {
	g := newOCIRig(t)
	layer := "a layer pushed to apps and pulled through tools"
	proxy, digest := g.putBlob("tools", "up", layer)
	hostedID, _ := g.putHostedBlob("apps", layer)
	other, otherDigest := g.putHostedBlob("apps", "another layer")
	g.index(base.Add(-1000 * 24 * time.Hour))
	g.withHosted()
	w := g.start()

	rep, err := w.RunCleanup(ctx, ReasonNightly)
	if err != nil {
		t.Fatal(err)
	}
	if g.has(proxy) || rep.ByRule[RuleUnused].Deleted != 1 {
		t.Fatalf("the proxy reference: still there %v, report %+v", g.has(proxy), rep)
	}
	for _, id := range []store.ID{hostedID, other} {
		if !g.has(id) {
			t.Fatalf("cleanup took the hosted layer %s", id)
		}
	}
	if ok, err := g.fs.HasBlob(ctx, digest); err != nil || !ok {
		t.Fatalf("the shared bytes went with the proxy reference: %v %v", ok, err)
	}

	rr, err := w.RunReconcile(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if rr.Missing != 0 || rr.Orphans != 0 || !g.has(hostedID) || !g.has(other) {
		t.Fatalf("reconcile %+v", rr)
	}
	for _, id := range []store.ID{hostedID, other} {
		if _, ok := g.row(id); !ok {
			t.Errorf("reconcile dropped the row of %s", id.Key)
		}
	}

	// Bytes that are not the digest's: the hosted layer is lost, reported,
	// its reference kept.
	if err := os.WriteFile(g.fs.BlobPath(otherDigest), []byte("short"), 0o600); err != nil {
		t.Fatal(err)
	}
	rr, err = w.RunReconcile(ctx)
	if err != nil || rr.Missing != 1 || rr.MissingByRepo["apps"] != 1 {
		t.Fatalf("a damaged hosted layer: %+v %v", rr, err)
	}
	if _, err := g.fs.Sidecar(ctx, other); err != nil {
		t.Fatalf("reconcile removed the reference of a lost layer: %v", err)
	}
}

// The nightly pass runs the blob collection of a hosted oci repo without
// rules (Plan S ruling S6), as the system: a layer no manifest names, older
// than a day, goes; the pass is recorded once.
func TestTheNightlyPassCollectsTheLayersOfAnOCIRepo(t *testing.T) {
	g := newOCIRig(t)
	_, a := g.withHosted()
	g.clock.set(base.Add(-2 * 24 * time.Hour))
	oldID, _ := g.putHostedBlob("apps", "an old layer")
	g.clock.set(base)
	youngID, _ := g.putHostedBlob("apps", "a young layer")
	// The rebuild counts as the last access of what it indexes, which the
	// collection reads as a use (Plan S ruling S33): it ran two days ago.
	g.index(base.Add(-2 * 24 * time.Hour))
	w := g.start()

	rep, err := w.RunCleanup(ctx, ReasonNightly)
	if err != nil {
		t.Fatal(err)
	}
	var sum *RetentionSummary
	for i := range rep.Retention {
		if rep.Retention[i].Repo == "apps" {
			sum = &rep.Retention[i]
		}
	}
	if sum == nil || sum.GCBlobs != 1 || sum.Error != "" {
		t.Fatalf("retention %+v", rep.Retention)
	}
	if g.has(oldID) || !g.has(youngID) {
		t.Fatalf("old there %v, young there %v", g.has(oldID), g.has(youngID))
	}
	var passes int
	for _, r := range a.all() {
		if r == "system retention.pass apps  ok" {
			passes++
		}
	}
	if passes != 1 {
		t.Fatalf("audit %q", a.all())
	}
}

// The workers end the blob upload sessions idle for an hour, every minute
// (Plan S ruling S4), with their files in tmp/.
func TestTheWorkersExpireIdleUploadSessions(t *testing.T) {
	g := newOCIRig(t)
	g.index(base)
	svc, _ := g.withHosted()
	caller := authz.Caller{Principal: auth.Principal{Name: "ci-bot", Kind: auth.KindServiceAccount}}
	if _, err := svc.OpenOCIUpload(ctx, caller, g.cfg.Repo("apps"), "app"); err != nil {
		t.Fatal(err)
	}
	g.start()
	if g.fileCount("tmp") != 1 {
		t.Fatalf("%d files in tmp/", g.fileCount("tmp"))
	}
	g.clock.advance(hosted.OCIUploadIdle)
	g.clock.tickAll()
	eventually(t, "the session to expire", func() bool { return svc.OCIUploads() == 0 && g.fileCount("tmp") == 0 })
}

// A hosted layer whose reference sidecar is lost while a stored manifest
// may still name it keeps its bytes through a whole reconcile pass (Plan S
// ruling S105, re-review 1 I-new-1): phase 2 finds its bytes in the shared
// tree and reports it for repair, as any hosted object without a sidecar,
// and phase 3 does not remove the blob as an orphan, although no sidecar
// references it. The blob collection, which reads the manifest records, is
// what judges an unreferenced one.
func TestReconcileKeepsTheBytesOfAHostedLayerThatLostItsSidecar(t *testing.T) {
	g := newOCIRig(t)
	id, digest := g.putHostedBlob("apps", "a layer whose reference is lost")
	g.index(base)
	g.withHosted()
	w := g.start()
	if err := os.Remove(g.fs.Root() + "/meta/apps/" + store.HostedUpstream + "/" + id.Key + ".json"); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * store.OrphanGrace)
	if err := os.Chtimes(g.fs.BlobPath(digest), old, old); err != nil {
		t.Fatal(err)
	}
	rr, err := w.RunReconcile(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(g.fs.BlobPath(digest)); err != nil {
		t.Fatalf("reconcile removed the bytes of a hosted layer: %v (%+v)", err, rr)
	}
	if _, ok := g.row(id); !ok {
		t.Fatalf("reconcile dropped the row (%+v)", rr)
	}
	if rr.Orphans != 0 || rr.HostedNoSidecar != 1 || rr.FinishedDeletes != 0 {
		t.Fatalf("report %+v", rr)
	}
}

// A hosted layer whose reference sidecar is lost and whose index row is
// gone too, after a rebuild or the hosted resync that runs at start after a
// kill, keeps its bytes through a reconcile pass while a stored manifest
// names it (Plan S final review I1): phase 2 has no row to find it by, so
// phase 3 asks the manifest records of every hosted oci repo, and keeps and
// reports as a hosted object without a sidecar every blob they name.
func TestReconcileKeepsTheBytesOfAManifestsLayerThatLostItsSidecarAndItsRow(t *testing.T) {
	g := newOCIRig(t)
	svc, _ := g.withHosted()
	caller := authz.Caller{Principal: auth.Principal{Name: "ci-bot", Kind: auth.KindServiceAccount}}
	repo := g.cfg.Repo("apps")
	var digests []string
	for _, body := range []string{"a config", "a layer whose reference is lost"} {
		sum := sha256.Sum256([]byte(body))
		d := "sha256:" + hex.EncodeToString(sum[:])
		if _, err := svc.PublishBlob(ctx, hosted.OCIBlobUpload{Repo: repo, Digest: d, Body: strings.NewReader(body), Length: int64(len(body)), Caller: caller}); err != nil {
			t.Fatal(err)
		}
		digests = append(digests, d)
	}
	man := hosted.OCIManifest{MediaType: "application/vnd.oci.image.manifest.v1+json",
		Config: hosted.OCIDescriptor{Digest: digests[0], MediaType: "application/vnd.oci.image.config.v1+json"},
		Layers: []hosted.OCIDescriptor{{Digest: digests[1], MediaType: "application/vnd.oci.image.layer.v1.tar+gzip"}}}
	if _, err := svc.PublishManifest(ctx, hosted.OCIManifestUpload{Repo: repo, Image: "app", Tag: "v1", Body: []byte(`{"a":"manifest"}`), Manifest: man, Caller: caller}); err != nil {
		t.Fatal(err)
	}
	layer := strings.TrimPrefix(digests[1], "sha256:")
	id := store.ID{Repo: "apps", Upstream: store.HostedUpstream, Key: "blobs/sha256/" + layer}
	if err := os.Remove(g.fs.Root() + "/meta/apps/" + store.HostedUpstream + "/" + id.Key + ".json"); err != nil {
		t.Fatal(err)
	}
	// The row goes as the hosted resync removes the row of a key whose
	// sidecar is gone.
	if err := g.ix.Delete(id.Repo, id.Upstream, id.Key); err != nil {
		t.Fatal(err)
	}
	g.index(base)
	if _, ok := g.row(id); ok {
		t.Fatal("the rebuild wrote a row for a layer without its sidecar")
	}
	w := g.start()
	old := time.Now().Add(-2 * store.OrphanGrace)
	if err := os.Chtimes(g.fs.BlobPath(layer), old, old); err != nil {
		t.Fatal(err)
	}
	rr, err := w.RunReconcile(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(g.fs.BlobPath(layer)); err != nil {
		t.Fatalf("reconcile removed the bytes of a layer a stored manifest names: %v (%+v)", err, rr)
	}
	if rr.Orphans != 0 || rr.HostedNoSidecar != 1 {
		t.Fatalf("report %+v", rr)
	}
}

// The mark of the manifest records fails closed (Plan S final review I1):
// a record that cannot be read keeps every blob no sidecar references for
// the pass; once it is gone, a blob no manifest names is removed.
func TestReconcileKeepsUnreferencedBlobsWhenTheManifestsCannotBeRead(t *testing.T) {
	g := newOCIRig(t)
	id, digest := g.putHostedBlob("apps", "a layer no manifest names")
	if err := os.Remove(g.fs.Root() + "/meta/apps/" + store.HostedUpstream + "/" + id.Key + ".json"); err != nil {
		t.Fatal(err)
	}
	garbled := g.fs.Root() + "/meta/apps/" + store.HostedUpstream + "/manifests/app/-/sha256/" + strings.Repeat("a", 64) + ".json"
	if err := os.MkdirAll(filepath.Dir(garbled), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(garbled, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	g.index(base)
	g.withHosted()
	w := g.start()
	old := time.Now().Add(-2 * store.OrphanGrace)
	if err := os.Chtimes(g.fs.BlobPath(digest), old, old); err != nil {
		t.Fatal(err)
	}
	rr, err := w.RunReconcile(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(g.fs.BlobPath(digest)); err != nil || rr.Orphans != 0 || rr.Errors == 0 {
		t.Fatalf("a pass that could not read the manifests: %v %+v", err, rr)
	}
	if err := os.Remove(garbled); err != nil {
		t.Fatal(err)
	}
	if rr, err = w.RunReconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(g.fs.BlobPath(digest)); err == nil || rr.Orphans != 1 {
		t.Fatalf("a blob no manifest names: %+v", rr)
	}
}
