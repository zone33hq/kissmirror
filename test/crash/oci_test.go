//go:build crash

package crash

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/store"
	"github.com/zone33hq/kissmirror/test/e2e/fixture"
)

// The two crash legs of OCI spec §11 (acceptance criterion 8), against the
// fixture registry of the e2e suite:
//
//  1. kill -9 during a layer download: no partial blob is ever served, and
//     after the restart the blob is absent and a request fetches it again.
//  2. kill -9 between the blob commit and the reference write (§6.1: blob
//     first, reference second): the blob is an orphan, a request refills its
//     reference without downloading it, and reconcile removes an orphan blob
//     older than an hour and nothing else.
//
// And the transfer that breaks without a kill: a body cut in the middle is
// never stored.

// ociRepo and ociUpstream name the repo of the suite's instance and its one
// upstream, which the store's paths are made of.
const (
	ociRepo     = "docker"
	ociUpstream = "registry"
	ociFamily   = "crash"
)

// newOCIInstance is an instance with one oci repo whose upstream is the
// fixture registry.
func newOCIInstance(t *testing.T, reg *fixture.Registry) *instance {
	t.Helper()
	return newInstanceWith(t, fmt.Sprintf(`oci: { default_repo: %s }
repos:
  %s:
    format: oci
    upstreams:
      - name: %s
        url: %q
        ttl: 8760h
`, ociRepo, ociRepo, ociUpstream, reg.URL()))
}

// blobURL is the mirror's path of one blob of the family's app image. The
// repo is the default oci repo, which the bare /v2/<name> reaches (OCI spec
// §4.1, rule 2); /v2/docker/<name> would be Docker Hub's docker/ namespace.
func blobURL(digest string) string {
	return "/v2/" + fixture.AppName(ociFamily) + "/blobs/" + digest
}

// referencePath and blobFile are the two files a committed blob is made of
// (OCI spec §6.1): the reference sidecar of the repo and upstream, and the
// bytes, once, in the shared tree.
func referencePath(data string, c fixture.Content) string {
	return filepath.Join(data, "meta", ociRepo, ociUpstream, "blobs", "sha256", c.Hex()+".json")
}

func blobFile(data string, c fixture.Content) string {
	return filepath.Join(data, "blobs", "sha256", c.Hex())
}

func exists(t *testing.T, path string) bool {
	t.Helper()
	_, err := os.Stat(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("%s: %v", path, err)
	}
	return err == nil
}

// waitBlobCommitted waits until a blob and its reference are both on disk: a
// fill publishes its last byte to the client before it commits (the stamp
// protocol of step 1, §4.5), so the GET that filled can return first.
func waitBlobCommitted(t *testing.T, data string, c fixture.Content) {
	t.Helper()
	eventually(t, "the blob and its reference on disk", func() bool {
		return exists(t, blobFile(data, c)) && exists(t, referencePath(data, c))
	})
}

// getBlob asks the mirror for a blob and says whether it answered the whole,
// verified bytes. A transfer cut short is an error, which is what a client
// must see rather than a truncated layer served as whole: a connection
// closed before or during the body is such an error, with status 0 when no
// answer came at all.
func getBlob(t *testing.T, in *instance, c fixture.Content) (whole bool, status int) {
	t.Helper()
	resp, err := http.Get(in.url(blobURL(c.Digest)))
	if err != nil {
		t.Logf("GET %s: %v", c.Digest, err)
		return false, 0
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return false, resp.StatusCode
	}
	return resp.StatusCode == http.StatusOK && bytes.Equal(body, c.Bytes), resp.StatusCode
}

// TestKillDuringALayerDownloadServesNoPartialBlob is leg 1.
func TestKillDuringALayerDownloadServesNoPartialBlob(t *testing.T) {
	reg := fixture.StartRegistry(t, fixture.RegistryOptions{Families: []string{ociFamily}})
	layers := reg.Image(fixture.AppName(ociFamily), "latest").Platform("linux/amd64").Layers
	whole, held := layers[0], layers[2]
	in := newOCIInstance(t, reg)
	in.start()

	// A blob that is whole in the store before the crash, so that the walk
	// after it has something to confirm as well as a fill to have discarded.
	if ok, status := getBlob(t, in, whole); !ok {
		t.Fatalf("GET %s before the crash: status %d, not the whole blob", whole.Digest, status)
	}
	waitBlobCommitted(t, in.data, whole)

	// The registry sends half of the layer and holds the rest: when Begun
	// says so, the mirror is certainly in the middle of the download, with
	// bytes in tmp/ and nothing committed. No sleep decides it.
	reg.SetBodyMode(fixture.BodySlow)
	done := make(chan struct{})
	go func() {
		defer close(done)
		resp, err := http.Get(in.url(blobURL(held.Digest)))
		if err != nil {
			return // the crash cuts this connection: that is the point
		}
		defer resp.Body.Close()
		io.Copy(io.Discard, resp.Body)
	}()
	if got := <-reg.Begun(); got != fixture.BlobPath(fixture.AppName(ociFamily), held.Digest) {
		t.Fatalf("the registry held %s, not the layer asked for", got)
	}
	eventually(t, "a temporary file while the layer is downloaded", func() bool {
		return countFiles(t, filepath.Join(in.data, "tmp")) > 0
	})

	in.kill()
	<-done
	reg.Release()
	in.start()

	if n := countFiles(t, filepath.Join(in.data, "tmp")); n != 0 {
		t.Errorf("tmp/ still holds %d files after the restart", n)
	}
	if exists(t, blobFile(in.data, held)) {
		t.Errorf("the layer whose download was killed is in the shared tree: a partial blob")
	}
	if exists(t, referencePath(in.data, held)) {
		t.Errorf("the layer whose download was killed has a reference")
	}
	if sum, size, ok := hashFile(t, blobFile(in.data, whole)); !ok || "sha256:"+sum != whole.Digest || size != int64(len(whole.Bytes)) {
		t.Errorf("the blob committed before the crash is not whole after it (%v, %d bytes, %s)", ok, size, sum)
	}

	// A request after the restart fetches the whole layer again, verified.
	before := reg.Snapshot()
	if ok, status := getBlob(t, in, held); !ok {
		t.Fatalf("GET %s after the restart: status %d, not the whole layer", held.Digest, status)
	}
	path := fixture.BlobPath(fixture.AppName(ociFamily), held.Digest)
	if n := reg.Snapshot().Since(before)[path]; n != 1 {
		t.Errorf("the registry was asked for the killed layer %d times after the restart, want 1", n)
	}
	waitBlobCommitted(t, in.data, held)
	if sum, size, ok := hashFile(t, blobFile(in.data, held)); !ok || "sha256:"+sum != held.Digest || size != int64(len(held.Bytes)) {
		t.Errorf("the refetched layer is not whole in the shared tree (%v, %d bytes, %s)", ok, size, sum)
	}
	if ok, _ := getBlob(t, in, whole); !ok {
		t.Errorf("the blob committed before the crash is not served whole after it")
	}
}

// TestCutLayerIsNeverStored is the transfer that breaks without a kill: the
// registry drops the connection half way through a layer. The client must
// not get a 200 with the whole length of wrong bytes, nothing is stored, and
// the next request fetches the layer whole.
func TestCutLayerIsNeverStored(t *testing.T) {
	reg := fixture.StartRegistry(t, fixture.RegistryOptions{Families: []string{ociFamily}})
	layer := reg.Image(fixture.AppName(ociFamily), "latest").Platform("linux/arm64").Layers[2]
	in := newOCIInstance(t, reg)
	in.start()

	reg.SetBodyMode(fixture.BodyCut)
	if ok, status := getBlob(t, in, layer); ok {
		t.Fatalf("a layer the registry cut was served whole (status %d)", status)
	}
	reg.SetBodyMode(fixture.BodyWhole)
	if exists(t, blobFile(in.data, layer)) || exists(t, referencePath(in.data, layer)) {
		t.Errorf("a layer whose transfer was cut is in the store")
	}
	if ok, status := getBlob(t, in, layer); !ok {
		t.Fatalf("GET after the cut: status %d, not the whole layer", status)
	}
	waitBlobCommitted(t, in.data, layer)
}

// TestKillBetweenBlobAndReference is leg 2. The window between the blob's
// rename into blobs/ and the write of its reference sidecar is a few
// microseconds of in-process work with no I/O to hold, and the binary has no
// fault-injection hook to stop in it; timing a kill into it would be a race
// dressed up as a test. So the state that kill leaves is built on disk while
// nothing runs, as replace_test.go does for the replace window: the bytes of
// a layer under blobs/sha256/<hex>, and no sidecar referencing them. Two more
// orphans stand for older crashes: one a day old, one a minute old.
//
// The running instance must then serve the orphan's layer from the store
// and write its reference, with no download (OCI spec §11: "a request
// meanwhile refills the reference without downloading"). Reconcile's rule of
// §6.4 is then run through the store, offline, as the weekly pass runs it
// (store.FS.Orphans and RemoveOrphan with store.OrphanGrace; the pass itself
// waits an hour after a start, which no test waits for): the old orphan goes,
// the young one stays, the referenced one stays.
func TestKillBetweenBlobAndReference(t *testing.T) {
	reg := fixture.StartRegistry(t, fixture.RegistryOptions{Families: []string{ociFamily}})
	layers := reg.Image(fixture.AppName(ociFamily), "latest").Platform("linux/amd64").Layers
	killed, old, young := layers[0], layers[1], layers[2]
	in := newOCIInstance(t, reg)
	// One start and stop, so that the data directory exists and is the
	// instance's own; then the crash's leftovers are put in it.
	in.start()
	in.stop()

	for _, c := range []fixture.Content{killed, old, young} {
		p := blobFile(in.data, c)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, c.Bytes, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	day := time.Now().Add(-24 * time.Hour)
	if err := os.Chtimes(blobFile(in.data, old), day, day); err != nil {
		t.Fatal(err)
	}

	in.start()
	before := reg.Snapshot()
	if ok, status := getBlob(t, in, killed); !ok {
		t.Fatalf("GET of the orphan's layer: status %d, not the whole layer", status)
	}
	// The registry confirms the digest with one HEAD before the orphan is
	// linked (auth spec §16, amendment C1); its bytes are never asked for.
	asked := reg.Snapshot().Since(before)
	heads := asked.Matching(func(k string) bool { return strings.HasPrefix(k, "HEAD /") && strings.Contains(k, "/blobs/") })
	gets := asked.Matching(func(k string) bool { return strings.HasPrefix(k, "/") && strings.Contains(k, "/blobs/") })
	if gets != 0 || heads != 1 {
		t.Errorf("the registry was asked for %d blobs and %d HEADs: the orphan's bytes were in the store and needed one HEAD, no download", gets, heads)
	}
	eventually(t, "the orphan's reference on disk", func() bool { return exists(t, referencePath(in.data, killed)) })
	in.stop()

	// The weekly reconcile's orphan rule, through the store's own API.
	st, err := store.OpenFS(in.data, store.FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var found []store.Orphan
	if _, err := st.Orphans(context.Background(), store.OrphanGrace, func(o store.Orphan) error {
		found = append(found, o)
		return nil
	}); err != nil {
		t.Fatalf("orphans: %v", err)
	}
	if len(found) != 1 || found[0].Path != blobFile(in.data, old) || found[0].Reason != store.ReasonNoReference {
		t.Fatalf("reconcile would remove %+v, want only the day-old orphan %s", found, blobFile(in.data, old))
	}
	if err := st.RemoveOrphan(context.Background(), found[0]); err != nil {
		t.Fatalf("removing the orphan: %v", err)
	}
	if exists(t, blobFile(in.data, old)) {
		t.Errorf("the day-old orphan blob is still there")
	}
	for _, c := range []fixture.Content{killed, young} {
		if !exists(t, blobFile(in.data, c)) {
			t.Errorf("blob %s was removed: it is referenced, or younger than an hour", c.Digest)
		}
	}
	// Reused, never duplicated: the layer is one file, and one reference.
	if n, err := st.BlobReferences(context.Background(), killed.Hex()); err != nil || n != 1 {
		t.Errorf("the orphan's layer has %d references (%v), want 1", n, err)
	}
}
