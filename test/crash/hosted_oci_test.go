//go:build crash

package crash

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/audit"
	"github.com/zone33hq/kissmirror/internal/hosted"
	"github.com/zone33hq/kissmirror/internal/index"
	"github.com/zone33hq/kissmirror/internal/store"
)

// The crash tests of hosted spec §12.1 for a hosted oci repo (§8.4, Plan
// S): a kill while a chunked upload streams in leaves no session and no
// stray file, and the client's retry publishes; the states a kill leaves
// inside a manifest PUT (the manifest's object without its sidecar, its
// sidecar without its index row, the manifest without its tag) and inside a
// tag move (the untagged_at written, the pointer not) are built on disk
// while nothing runs, as the npm tests build theirs; and the nightly blob
// collection is killed as it sweeps, then finished by the next pass. Every
// state leaves each manifest whole, with its record and its index row, or
// absent, no tag that points to nothing, and no layer a manifest references
// lost (assertOCIConsistent).

// hostedOCIRepo is the crash suite's hosted oci repo: release tags that
// never move, untagged manifests kept a day.
const hostedOCIRepo = `repos:
  apps:
    type: hosted
    format: oci
    immutable_tags: 'v\d+\.\d+\.\d+'
    retention:
      - untagged_days: 1
`

// newHostedOCIInstance starts an instance with apps and a token of a
// service account that may delete there, as a release pipeline's.
func newHostedOCIInstance(t *testing.T) (*instance, string) {
	t.Helper()
	in := newInstanceWith(t, hostedOCIRepo)
	in.start()
	in.cli("sa", "create", "ci-apps", "--description", "the apps pipeline")
	in.cli("group", "create", "apps-publishers", "--description", "push to apps")
	in.cli("group", "grant", "apps-publishers", "apps", "delete")
	in.cli("sa", "groups", "ci-apps", "apps-publishers")
	token := strings.TrimSpace(in.cli("token", "create", "ci-apps", "--name", "apps pipeline", "--repos", "apps"))
	if !strings.HasPrefix(token, "km_ci-apps_") {
		t.Fatalf("token create printed %q, not a token", token)
	}
	return in, token
}

// ociDigest is the sha256 digest of b as the distribution spec writes it.
func ociDigest(b []byte) string { return "sha256:" + sha256Of(b) }

// ociSend sends one request with the token and a Content-Type, and returns
// the response's status, headers and body.
func (in *instance) ociSend(method, path, token, contentType string, body io.Reader, length int64) (int, http.Header, string) {
	in.t.Helper()
	req, err := http.NewRequest(method, in.url(path), body)
	if err != nil {
		in.t.Fatal(err)
	}
	req.ContentLength = length
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	req.SetBasicAuth("token", token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		in.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, string(b)
}

// pushBlob pushes a layer or a config to an image of apps in one POST, as
// BuildKit and oras do, and returns its digest.
func (in *instance) pushBlob(token, image string, body []byte) string {
	in.t.Helper()
	d := ociDigest(body)
	code, _, msg := in.ociSend(http.MethodPost, "/v2/apps/"+image+"/blobs/uploads/?digest="+d, token, "application/octet-stream",
		bytes.NewReader(body), int64(len(body)))
	if code != http.StatusCreated {
		in.t.Fatalf("POST of the blob %s answered %d: %s", d, code, msg)
	}
	return d
}

// ociImage is an OCI image manifest of a config and one layer, each pushed
// to the image first; seed makes it one of its own.
func (in *instance) ociImage(token, image, seed string) []byte {
	in.t.Helper()
	cfg := []byte(`{"architecture":"amd64","os":"linux","seed":"` + seed + `"}`)
	layer := []byte("the layer of " + seed)
	doc, err := json.Marshal(map[string]any{
		"schemaVersion": 2, "mediaType": "application/vnd.oci.image.manifest.v1+json",
		"config": map[string]any{"mediaType": "application/vnd.oci.image.config.v1+json", "digest": in.pushBlob(token, image, cfg), "size": len(cfg)},
		"layers": []any{map[string]any{"mediaType": "application/vnd.oci.image.layer.v1.tar+gzip", "digest": in.pushBlob(token, image, layer), "size": len(layer)}},
	})
	if err != nil {
		in.t.Fatal(err)
	}
	return doc
}

// putManifest PUTs a manifest by tag or digest and checks the 201.
func (in *instance) putManifest(token, image, ref string, body []byte) string {
	in.t.Helper()
	code, h, msg := in.ociSend(http.MethodPut, "/v2/apps/"+image+"/manifests/"+ref, token, "application/vnd.oci.image.manifest.v1+json",
		bytes.NewReader(body), int64(len(body)))
	if code != http.StatusCreated {
		in.t.Fatalf("PUT %s:%s answered %d: %s", image, ref, code, msg)
	}
	return h.Get("Docker-Content-Digest")
}

// getManifest GETs a manifest by tag or digest and returns the status and
// the digest it answered with. A 503 is the index being built after a
// start without one: asked again, for up to a minute.
func (in *instance) getManifest(token, image, ref string) (int, string) {
	in.t.Helper()
	code, h, _ := in.ociSend(http.MethodGet, "/v2/apps/"+image+"/manifests/"+ref, token, "", nil, 0)
	for deadline := time.Now().Add(time.Minute); code == http.StatusServiceUnavailable && time.Now().Before(deadline); {
		time.Sleep(50 * time.Millisecond)
		code, h, _ = in.ociSend(http.MethodGet, "/v2/apps/"+image+"/manifests/"+ref, token, "", nil, 0)
	}
	return code, h.Get("Docker-Content-Digest")
}

// manifestPaths are the object and the sidecar of a manifest of apps.
func manifestPaths(data, image, digest string) (object, sidecar string) {
	object, sidecar, _ = hostedPaths(data, "apps", hosted.OCIManifestKey(image, strings.TrimPrefix(digest, "sha256:")))
	return object, sidecar
}

// blobPaths are a layer's reference sidecar in apps and its bytes in the
// shared tree (Plan S ruling S1).
func blobPaths(data, digest string) (reference, blob string) {
	hex := strings.TrimPrefix(digest, "sha256:")
	return filepath.Join(data, "meta", "apps", store.HostedUpstream, "blobs", "sha256", hex+".json"),
		filepath.Join(data, "blobs", "sha256", hex)
}

// tagRecord is where a tag of an image of apps is kept.
func tagRecord(data, image, tag string) string {
	return filepath.Join(data, "records", filepath.FromSlash(store.PointerKey("apps", store.RecordTags, image, tag)))
}

// openIndex opens the index of a stopped instance.
func openIndex(t *testing.T, data string) *index.Index {
	t.Helper()
	ix, err := index.Open(filepath.Join(data, index.FileName))
	if err != nil {
		t.Fatal(err)
	}
	return ix
}

// assertOCIConsistent checks the hosted oci repo where it is kept, with
// the instance stopped, and starts it again: every manifest sidecar of apps
// has its object and its index row, and every manifest row its sidecar
// (whole, or absent); every tag record and every pointer row names a
// manifest of its image whose sidecar is there, and the rows are the
// records; every layer a manifest names has its reference and its bytes.
func assertOCIConsistent(t *testing.T, in *instance) {
	t.Helper()
	in.stop()
	defer in.start()
	ix := openIndex(t, in.data)
	defer ix.Close()
	metaRoot := filepath.Join(in.data, "meta", "apps", store.HostedUpstream)
	manifests := map[string]bool{} // key
	err := filepath.WalkDir(filepath.Join(metaRoot, "manifests"), func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(metaRoot, p)
		key := filepath.ToSlash(strings.TrimSuffix(rel, ".json"))
		manifests[key] = true
		if !exists(t, filepath.Join(in.data, "objects", "apps", store.HostedUpstream, filepath.FromSlash(key))) {
			t.Errorf("the manifest %s has its sidecar and not its bytes", key)
		}
		if _, ok, err := ix.Get("apps", store.HostedUpstream, key); err != nil || !ok {
			t.Errorf("the manifest %s has its sidecar and no index row (%v): the blob collection would not see its layers", key, err)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		m, err := store.DecodeMeta(b)
		if err != nil {
			return err
		}
		var sum struct {
			Blobs []string `json:"blobs"`
		}
		if err := json.Unmarshal(m.Record.Summary, &sum); err != nil {
			t.Errorf("the summary of %s: %v", key, err)
		}
		for _, h := range sum.Blobs {
			ref, blob := blobPaths(in.data, "sha256:"+h)
			if !exists(t, ref) || !exists(t, blob) {
				t.Errorf("the manifest %s names the layer %s, whose reference is there: %v, bytes: %v", key, h, exists(t, ref), exists(t, blob))
			}
		}
		return nil
	})
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	err = ix.Each(context.Background(), func(r index.Row) error {
		if r.Repo == "apps" && strings.HasPrefix(r.Key, "manifests/") && !manifests[r.Key] {
			t.Errorf("the index row of %s names a manifest whose sidecar is gone", r.Key)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	records := map[string]string{}
	tagsRoot := filepath.Join(in.data, "records", "apps", store.RecordTags)
	err = filepath.WalkDir(tagsRoot, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		ptr, err := store.DecodePointer(b)
		if err != nil {
			t.Errorf("the tag record %s: %v", p, err)
			return nil
		}
		records[ptr.Scope+":"+ptr.Name] = ptr.Target
		if _, sidecar := manifestPaths(in.data, ptr.Scope, ptr.Target); !exists(t, sidecar) {
			t.Errorf("the tag %s:%s points to %s, which has no sidecar", ptr.Scope, ptr.Name, ptr.Target)
		}
		return nil
	})
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	rows := map[string]string{}
	for scope := range scopesOf(records) {
		ps, err := ix.Pointers("apps", store.RecordTags, scope)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range ps {
			rows[p.Scope+":"+p.Name] = p.Target
		}
	}
	if fmt.Sprint(rows) != fmt.Sprint(records) {
		t.Errorf("the index's tags %v, the records' %v", rows, records)
	}
}

// scopesOf are the images of tag records keyed image:tag.
func scopesOf(records map[string]string) map[string]bool {
	out := map[string]bool{}
	for k := range records {
		out[k[:strings.LastIndexByte(k, ':')]] = true
	}
	return out
}

// TestKillDuringAChunkedOCIUpload is §6.1 step 3 cut short for a blob
// upload session (Plan S ruling S4): the one PATCH podman and skopeo send
// of each layer is streaming into tmp/ when the process dies. Nothing was audited as published, no
// reference is written; the session lived in memory, so the restarted
// instance does not know it (404 BLOB_UPLOAD_UNKNOWN), its start emptied
// tmp/, and the client's new upload publishes the layer whole.
func TestKillDuringAChunkedOCIUpload(t *testing.T) {
	in, token := newHostedOCIInstance(t)
	layer := make([]byte, 4<<20)
	if _, err := rand.Read(layer); err != nil {
		t.Fatal(err)
	}
	d := ociDigest(layer)
	code, h, msg := in.ociSend(http.MethodPost, "/v2/apps/team/app/blobs/uploads/", token, "", nil, 0)
	if code != http.StatusAccepted {
		t.Fatalf("POST answered %d: %s", code, msg)
	}
	session := h.Get("Location")

	pr, pw := io.Pipe()
	req, err := http.NewRequest(http.MethodPatch, in.url(session), pr)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	req.SetBasicAuth("token", token)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if resp, err := http.DefaultClient.Do(req); err == nil {
			resp.Body.Close()
		}
	}()
	// A fifth of the layer, streamed without a Content-Length, as podman
	// sends a layer, then nothing: the session's file holds it.
	go pw.Write(layer[:len(layer)/5])
	tmp := filepath.Join(in.data, "tmp")
	eventually(t, "the session's file in tmp/", func() bool { return countFiles(t, tmp) > 0 })
	in.kill()
	pw.CloseWithError(io.ErrClosedPipe)
	<-done

	ref, blob := blobPaths(in.data, d)
	if exists(t, ref) || exists(t, blob) {
		t.Errorf("a killed upload left its reference (%v) or its bytes (%v)", exists(t, ref), exists(t, blob))
	}
	if n := audited(t, in.data, audit.ActionPublish, audit.ResultOK, "apps", hosted.OCIBlobKey(sha256Of(layer))); n != 0 {
		t.Errorf("a killed upload was audited as published %d times", n)
	}

	in.start()
	if n := countFiles(t, tmp); n != 0 {
		t.Errorf("tmp/ holds %d files after the restart: the start does not clean up after a killed upload", n)
	}
	code, _, msg = in.ociSend(http.MethodPatch, session, token, "application/octet-stream", strings.NewReader("more"), 4)
	if code != http.StatusNotFound || !strings.Contains(msg, "BLOB_UPLOAD_UNKNOWN") {
		t.Errorf("the session of the killed process answered %d: %s", code, msg)
	}
	if code, _, _ := in.ociSend(http.MethodHead, "/v2/apps/team/app/blobs/"+d, token, "", nil, 0); code != http.StatusNotFound {
		t.Errorf("HEAD of the killed upload's layer answered %d, want 404", code)
	}

	// podman pushes it again: POST, one PATCH, the PUT with the digest.
	code, h, msg = in.ociSend(http.MethodPost, "/v2/apps/team/app/blobs/uploads/", token, "", nil, 0)
	if code != http.StatusAccepted {
		t.Fatalf("POST answered %d: %s", code, msg)
	}
	code, h, msg = in.ociSend(http.MethodPatch, h.Get("Location"), token, "application/octet-stream", bytes.NewReader(layer), -1)
	if code != http.StatusAccepted {
		t.Fatalf("PATCH answered %d: %s", code, msg)
	}
	loc := h.Get("Location")
	sep := "?"
	if strings.Contains(loc, "?") {
		sep = "&"
	}
	if code, _, msg := in.ociSend(http.MethodPut, loc+sep+"digest="+d, token, "", nil, 0); code != http.StatusCreated {
		t.Fatalf("the final PUT answered %d: %s", code, msg)
	}
	if code, _, got := in.ociSend(http.MethodGet, "/v2/apps/team/app/blobs/"+d, token, "", nil, 0); code != http.StatusOK || got != string(layer) {
		t.Errorf("the retried layer: %d, %d bytes of %d", code, len(got), len(layer))
	}
	if n := audited(t, in.data, audit.ActionPublish, audit.ResultOK, "apps", hosted.OCIBlobKey(sha256Of(layer))); n != 1 {
		t.Errorf("%d publish records of the retried layer, want 1", n)
	}
}

// TestAKillInsideAManifestPUT is the window of a manifest PUT's commit
// (§6.1 steps 5 and 6, Plan S ruling S11), built on disk since there is no
// I/O to hold there, one image per state: team/one's manifest has its
// object and neither its sidecar nor its row nor its tag (a kill inside the
// commit); team/two's its sidecar and not its index row (a kill before the
// row); team/three's is whole and its tag is not written (a kill before
// the tag's record, Plan R ruling R9). The client got no answer for any of
// them. The restarted instance, which finds the index left open by a kill,
// resyncs the hosted part of it (index.MarkRunning) before it serves the
// listings: team/one's is served by neither digest nor tag, team/two's and
// team/three's by digest; each state is consistent (every manifest whole
// with its record and index row, or absent: team/two's row is back, so the
// blob collection sees its layers), and the client's retries publish and
// tag.
func TestAKillInsideAManifestPUT(t *testing.T) {
	in, token := newHostedOCIInstance(t)
	one, two, three := in.ociImage(token, "team/one", "one"), in.ociImage(token, "team/two", "two"), in.ociImage(token, "team/three", "three")
	d1 := in.putManifest(token, "team/one", "1.0", one)
	d2 := in.putManifest(token, "team/two", ociDigest(two), two)
	d3 := in.putManifest(token, "team/three", "3.0", three)
	in.kill()

	_, sidecar1 := manifestPaths(in.data, "team/one", d1)
	for _, p := range []string{sidecar1, tagRecord(in.data, "team/one", "1.0"), tagRecord(in.data, "team/three", "3.0")} {
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
	}
	ix := openIndex(t, in.data)
	for _, key := range []string{hosted.OCIManifestKey("team/one", sha256Of(one)), hosted.OCIManifestKey("team/two", sha256Of(two))} {
		if err := ix.Delete("apps", store.HostedUpstream, key); err != nil {
			t.Fatal(err)
		}
	}
	for _, tag := range [][2]string{{"team/one", "1.0"}, {"team/three", "3.0"}} {
		if err := ix.DeletePointer("apps", store.RecordTags, tag[0], tag[1]); err != nil {
			t.Fatal(err)
		}
	}
	ix.Close()

	in.start()
	waitHostedReady(t, in, token)
	for _, c := range []struct {
		image, ref string
		want       int
	}{
		{"team/one", d1, http.StatusNotFound}, {"team/one", "1.0", http.StatusNotFound},
		{"team/two", d2, http.StatusOK},
		{"team/three", d3, http.StatusOK}, {"team/three", "3.0", http.StatusNotFound},
	} {
		if code, _ := in.getManifest(token, c.image, c.ref); code != c.want {
			t.Errorf("GET %s:%s after the kill answered %d, want %d", c.image, c.ref, code, c.want)
		}
	}
	assertOCIConsistent(t, in)

	// The client pushes again: each manifest lands, with its tag.
	in.putManifest(token, "team/one", "1.0", one)
	in.putManifest(token, "team/two", "2.0", two)
	in.putManifest(token, "team/three", "3.0", three)
	for image, ref := range map[string]string{"team/one": "1.0", "team/two": "2.0", "team/three": "3.0"} {
		if code, _ := in.getManifest(token, image, ref); code != http.StatusOK {
			t.Errorf("GET %s:%s after the retry answered %d", image, ref, code)
		}
	}
	assertOCIConsistent(t, in)
}

// setUntaggedAt writes a manifest's untagged_at into its sidecar's summary,
// with the instance stopped, and its publish time the same number of days
// back, as time would have done.
func setUntaggedAt(t *testing.T, data, image, digest string, days int) {
	t.Helper()
	st, err := store.OpenFS(data, store.FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	id := store.ID{Repo: "apps", Upstream: store.HostedUpstream, Key: hosted.OCIManifestKey(image, strings.TrimPrefix(digest, "sha256:"))}
	m, err := st.Stat(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	var sum map[string]any
	if err := json.Unmarshal(m.Record.Summary, &sum); err != nil {
		t.Fatal(err)
	}
	back := time.Now().UTC().Add(-time.Duration(days) * 24 * time.Hour)
	sum["untagged_at"] = back
	if m.Record.Summary, err = json.Marshal(sum); err != nil {
		t.Fatal(err)
	}
	m.Record.PublishedAt = back
	if err := st.PutMeta(context.Background(), id, m); err != nil {
		t.Fatal(err)
	}
}

// TestAKillDuringATagMove is the window of a tag move (Plan S ruling S13):
// the manifest the tag leaves has its untagged_at written, and the tag's
// record still points to it (applyOCITagsLocked writes untagged_at first).
// The manifest it was to point to is published and untagged. Days later,
// the untagged_days rule of apps sees the tag where its record is: the
// manifest it points to is a tag's unit, kept, whatever untagged_at says;
// the tag answers it; the index is the records. The client's retry moves
// the tag, and the manifest it leaves counts its untagged days from then.
func TestAKillDuringATagMove(t *testing.T) {
	in, token := newHostedOCIInstance(t)
	first, second := in.ociImage(token, "team/app", "first"), in.ociImage(token, "team/app", "second")
	d1 := in.putManifest(token, "team/app", "latest", first)
	saved := filepath.Join(t.TempDir(), "latest.json")
	copyFile(t, tagRecord(in.data, "team/app", "latest"), saved)
	d2 := in.putManifest(token, "team/app", "latest", second)
	in.stop()

	// The state of the kill: latest's record back on the first manifest,
	// its row too, the first manifest's untagged_at written, three days
	// ago as the whole of it, so that untagged_days would delete it.
	if err := os.Rename(saved, tagRecord(in.data, "team/app", "latest")); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(tagRecord(in.data, "team/app", "latest"))
	if err != nil {
		t.Fatal(err)
	}
	ptr, err := store.DecodePointer(b)
	if err != nil {
		t.Fatal(err)
	}
	ix := openIndex(t, in.data)
	if err := ix.PutPointer(index.PointerFromRecord(ptr)); err != nil {
		t.Fatal(err)
	}
	ix.Close()
	setUntaggedAt(t, in.data, "team/app", d1, 3)
	removeIndex(t, in.data)

	in.start()
	// The index is rebuilt in the background, and a manifest by tag is
	// answered from the records meanwhile: the index is looked at once it
	// is ready, as the kill during a PUT waits for it.
	waitHostedReady(t, in, token)
	if _, got := in.getManifest(token, "team/app", "latest"); got != d1 {
		t.Errorf("latest after the kill answers %s, want the first manifest %s", got, d1)
	}
	assertOCIConsistent(t, in)
	plan := retentionPlan(t, in)
	for _, want := range []string{"team/app:latest", "team/app@" + d2} {
		if !strings.Contains(plan, want) {
			t.Errorf("the plan does not list %s:\n%s", want, plan)
		}
	}
	if strings.Contains(plan, "team/app@"+d1) || strings.Contains(plan, "the next pass deletes 1") {
		t.Errorf("the plan counts the tagged manifest as untagged, or deletes something:\n%s", plan)
	}
	out := retentionRun(t, in)
	if code, got := in.getManifest(token, "team/app", d1); code != http.StatusOK || got != d1 {
		t.Errorf("after a pass, the manifest latest points to answers %d:\n%s", code, out)
	}

	// The client moves the tag again: it lands, and the first manifest is
	// untagged from now, kept by the day of untagged_days.
	in.putManifest(token, "team/app", "latest", second)
	if _, got := in.getManifest(token, "team/app", "latest"); got != d2 {
		t.Errorf("latest after the retry answers %s, want %s", got, d2)
	}
	if plan := retentionPlan(t, in); !strings.Contains(plan, "team/app@"+d1) || strings.Contains(plan, "the next pass deletes 1") {
		t.Errorf("the plan after the retry:\n%s", plan)
	}
	assertOCIConsistent(t, in)
}

// waitHostedReady waits until the hosted part of the index answers: a
// start after a kill resyncs it first, and tags/list answers 503 until it
// has.
func waitHostedReady(t *testing.T, in *instance, token string) {
	t.Helper()
	deadline := time.Now().Add(time.Minute)
	for {
		code, _, _ := in.ociSend(http.MethodGet, "/v2/apps/team/app/tags/list", token, "", nil, 0)
		if code != http.StatusServiceUnavailable {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the hosted part of the index never became ready")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// retentionRun is kissmirror retention run apps, asked again while the
// index is being built or resynced.
func retentionRun(t *testing.T, in *instance) string {
	t.Helper()
	deadline := time.Now().Add(time.Minute)
	for {
		code, out, errs := in.cliRun("retention", "run", "apps")
		if code == 0 {
			return out
		}
		if time.Now().After(deadline) {
			t.Fatalf("retention run: %d %s%s", code, out, errs)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// retentionPlan is kissmirror retention plan apps, asked again while the
// index is being built.
func retentionPlan(t *testing.T, in *instance) string {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		code, out, errs := in.cliRun("retention", "plan", "apps")
		if code == 0 {
			return out
		}
		if time.Now().After(deadline) {
			t.Fatalf("retention plan: %d %s%s", code, out, errs)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// ageBlobs moves the publish time of every layer of apps back by days, with
// the instance stopped, and rebuilds the index as of days-1 days ago, so
// that no row carries a use younger than the blob collection's grace (Plan
// S ruling S33: a rebuild counts as a use).
func ageBlobs(t *testing.T, data string, days int) {
	t.Helper()
	root := filepath.Join(data, "meta", "apps", store.HostedUpstream, "blobs", "sha256")
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		ageRecord(t, data, "apps", "blobs/sha256/"+strings.TrimSuffix(e.Name(), ".json"), days)
	}
	removeIndex(t, data)
	rebuildIndexAt(t, data, time.Now().Add(-time.Duration(days-1)*24*time.Hour), "apps")
}

// TestAKillDuringTheBlobCollection is the nightly blob collection (Plan S
// ruling S6) killed as it sweeps: 200 layers no manifest references, two
// days old, and an image whose layers are as old. The pass is started
// through the admin socket and the process killed once some of the 200 are
// gone. The restarted instance serves the image whole: no layer a manifest
// references is lost. Two more half-collected layers are built on disk:
// one whose reference went and whose bytes did not, one whose reference and
// bytes went and whose index row did not. The next pass finishes the
// collection: the orphans' references, bytes and rows are gone, and the
// image is still whole.
func TestAKillDuringTheBlobCollection(t *testing.T) {
	in, token := newHostedOCIInstance(t)
	image := in.ociImage(token, "team/app", "kept")
	d := in.putManifest(token, "team/app", "v1.0.0", image)
	var orphans []string
	for i := range 200 {
		orphans = append(orphans, in.pushBlob(token, "team/app", []byte(fmt.Sprintf("an abandoned layer %03d", i))))
	}
	halfBytes := in.pushBlob(token, "team/app", []byte("half collected: its reference went"))
	halfRow := in.pushBlob(token, "team/app", []byte("half collected: its reference and bytes went"))
	in.stop()
	ageBlobs(t, in.data, 3)

	in.start()
	refs := filepath.Join(in.data, "meta", "apps", store.HostedUpstream, "blobs", "sha256")
	all := countFiles(t, refs)
	pass := make(chan struct{})
	go func() {
		defer close(pass)
		in.cliRun("retention", "run", "apps")
	}()
	eventually(t, "the sweep under way", func() bool { return countFiles(t, refs) < all-20 })
	in.kill()
	<-pass
	t.Logf("the kill landed with %d of %d layer references left", countFiles(t, refs), all)

	// The two half-collected layers.
	ref, _ := blobPaths(in.data, halfBytes)
	if err := os.Remove(ref); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	ref, blob := blobPaths(in.data, halfRow)
	for _, p := range []string{ref, blob} {
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}

	in.start()
	waitHostedReady(t, in, token)
	if code, got := in.getManifest(token, "team/app", "v1.0.0"); code != http.StatusOK || got != d {
		t.Fatalf("the kept image after the kill: %d %s", code, got)
	}
	assertOCIConsistent(t, in)
	out := retentionRun(t, in)
	t.Logf("the next pass: %s", strings.TrimSpace(out))
	for _, o := range append(orphans, halfBytes, halfRow) {
		if ref, _ := blobPaths(in.data, o); exists(t, ref) {
			t.Errorf("the orphan layer %s keeps its reference after the next pass", o)
		}
	}
	in.stop()
	ix := openIndex(t, in.data)
	for _, o := range append(orphans, halfBytes, halfRow) {
		if _, ok, err := ix.Get("apps", store.HostedUpstream, hosted.OCIBlobKey(strings.TrimPrefix(o, "sha256:"))); err != nil || ok {
			t.Errorf("the orphan layer %s keeps its index row after the next pass (%v)", o, err)
		}
	}
	ix.Close()
	// Bytes whose reference and row both went (the resync after the kill
	// removed the row of halfBytes before the pass could see it) are the
	// store's orphans: reconcile removes them once an hour old, as it does
	// a proxy repo's (OCI spec §11).
	var stray []string
	for _, o := range append(orphans, halfBytes, halfRow) {
		if _, blob := blobPaths(in.data, o); exists(t, blob) {
			stray = append(stray, blob)
			past := time.Now().Add(-2 * time.Hour)
			if err := os.Chtimes(blob, past, past); err != nil {
				t.Fatal(err)
			}
		}
	}
	t.Logf("%d orphan layers' bytes left for reconcile", len(stray))
	in.start()
	out = in.cli("admin", "reconcile")
	for _, p := range stray {
		if exists(t, p) {
			t.Errorf("reconcile kept the orphan bytes %s:\n%s", p, out)
		}
	}
	if code, got := in.getManifest(token, "team/app", "v1.0.0"); code != http.StatusOK || got != d {
		t.Errorf("the kept image after the next pass: %d %s", code, got)
	}
	var m struct {
		Config struct{ Digest string }
		Layers []struct{ Digest string }
	}
	_, _, body := in.ociSend(http.MethodGet, "/v2/apps/team/app/manifests/v1.0.0", token, "", nil, 0)
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		t.Fatal(err)
	}
	for _, l := range append([]string{m.Config.Digest}, m.Layers[0].Digest) {
		if code, _, _ := in.ociSend(http.MethodGet, "/v2/apps/team/app/blobs/"+l, token, "", nil, 0); code != http.StatusOK {
			t.Errorf("the kept image's blob %s answers %d", l, code)
		}
	}
	assertOCIConsistent(t, in)
}

// TestTheHostedGuidesOCISnippet runs the Hosted guide's hosted.oci snippet
// as it stands (Plan S ruling S20) against apps holding team/app:v1.2.0: the
// plan lists it, the hold and the release are audited, and kissmirror oci
// delete removes the release tag no client may remove, and its manifest
// with it; the same manifest is pushed again, since nothing is tombstoned.
func TestTheHostedGuidesOCISnippet(t *testing.T) {
	in, token := newHostedOCIInstance(t)
	image := in.ociImage(token, "team/app", "release")
	d := in.putManifest(token, "team/app", "v1.2.0", image)
	if code, _, msg := in.ociSend(http.MethodDelete, "/v2/apps/team/app/manifests/v1.2.0", token, "", nil, 0); code != http.StatusConflict ||
		!strings.Contains(msg, "immutable") {
		t.Errorf("a client's delete of the release tag answered %d: %s", code, msg)
	}
	out := in.snippet("hosted.oci", "--admin http://"+in.admin)
	if !strings.Contains(out, "team/app:v1.2.0") {
		t.Errorf("the retention plan in the snippet's output:\n%s", out)
	}
	for _, c := range []struct{ action, key string }{
		{audit.ActionHold, "team/app:v1.2.0"},
		{audit.ActionRelease, "team/app:v1.2.0"},
		{audit.ActionTagDelete, "team/app"},
	} {
		if n := audited(t, in.data, c.action, audit.ResultOK, "apps", c.key); n != 1 {
			t.Errorf("%d %s records of %s, want 1", n, c.action, c.key)
		}
	}
	if code, _ := in.getManifest(token, "team/app", "v1.2.0"); code != http.StatusNotFound {
		t.Errorf("the deleted release tag answers %d", code)
	}
	if code, _ := in.getManifest(token, "team/app", d); code != http.StatusNotFound {
		t.Errorf("the manifest of the deleted release tag answers %d", code)
	}
	if got := in.putManifest(token, "team/app", "v1.2.0", image); got != d {
		t.Errorf("the release pushed again answers the digest %s, want %s", got, d)
	}
}
