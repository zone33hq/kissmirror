package store

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// layer is the body the blob tests share: two repos backed by two registries
// pull the same image layer, which is the case the blobs/ tree exists for
// (OCI spec §6.1).
const layer = "layer bytes, identical whatever registry served them"

// digestOf is the sha256 hex of a body.
func digestOf(body string) string {
	sum := sha256.Sum256([]byte(body))
	return hex.EncodeToString(sum[:])
}

// blobRef is the ID of one reference to the blob of body.
func blobRef(repo, upstream, body string) ID {
	return ID{Repo: repo, Upstream: upstream, Key: "blobs/sha256/" + digestOf(body)}
}

// putBlob commits body as a reference, with the given fetch time, and returns
// the sidecar as committed.
func putBlob(t *testing.T, s *FS, id ID, body string, fetched time.Time) *Meta {
	t.Helper()
	tmp, err := s.TempFile()
	must(t, err)
	_, err = tmp.WriteString(body)
	must(t, err)
	m := metaFor(body, KindBlob)
	m.Name = "library/nginx"
	m.FetchedAt, m.CheckedAt = fetched, fetched
	must(t, s.Commit(ctx, id, tmp, m))
	return m
}

var (
	hubRef  = blobRef("docker", "docker.io", layer)
	ghcrRef = blobRef("ghcr", "ghcr.io", layer)
)

func TestIsBlobKey(t *testing.T) {
	hex := digestOf("x")
	if got, ok := IsBlobKey("blobs/sha256/" + hex); !ok || got != hex {
		t.Errorf("IsBlobKey of a blob key = %q, %v", got, ok)
	}
	for _, key := range []string{
		"blobs/sha256/" + strings.ToUpper(hex), // the digest is lower case, like the sidecar's
		"blobs/sha256/" + hex[:63],
		"blobs/sha256/" + hex + "0",
		"blobs/sha512/" + hex,
		"blobs/sha256/" + hex + "/x",
		"x/blobs/sha256/" + hex,
		"manifests/library/nginx/-/sha256/" + hex,
		"files/pkg/pkg-1.0.whl",
		"",
	} {
		if got, ok := IsBlobKey(key); ok || got != "" {
			t.Errorf("IsBlobKey(%q) = %q, %v; want not a blob key", key, got, ok)
		}
	}
}

func TestBlobPaths(t *testing.T) {
	s := newFS(t)
	hex := digestOf(layer)
	if got, want := s.BlobRoot(), filepath.Join(s.Root(), "blobs"); got != want {
		t.Errorf("BlobRoot = %q, want %q", got, want)
	}
	if got, want := s.BlobPath(hex), filepath.Join(s.Root(), "blobs", "sha256", hex); got != want {
		t.Errorf("BlobPath = %q, want %q", got, want)
	}
	// The bytes of a blob reference live in the shared tree; everything else
	// stays where step 1 put it.
	m := putBlob(t, s, hubRef, layer, time.Now())
	if got := s.DataPath(m); got != s.BlobPath(hex) {
		t.Errorf("DataPath of a blob reference = %q", got)
	}
	file := put(t, s, wheel, "abc")
	if got := s.DataPath(file); got != s.ObjectPath(wheel) {
		t.Errorf("DataPath of a file = %q", got)
	}
}

// Two repos, two upstreams, one layer: one file in blobs/, two reference
// sidecars, nothing in objects/ (OCI spec §6.1).
func TestCommitStoresABlobOnceForEveryReference(t *testing.T) {
	s := newFS(t)
	first := putBlob(t, s, hubRef, layer, time.Now())
	second := putBlob(t, s, ghcrRef, layer, time.Now().Add(time.Minute))

	for _, id := range []ID{hubRef, ghcrRef} {
		body, m := read(t, s, id)
		if body != layer || m.Kind != KindBlob || m.ID() != id || m.Size != int64(len(layer)) {
			t.Errorf("%s: body %q, sidecar %+v", id, body, m)
		}
		if _, err := os.Stat(s.metaPath(id)); err != nil {
			t.Errorf("%s: no reference sidecar: %v", id, err)
		}
	}
	if !first.FetchedAt.Before(second.FetchedAt) {
		t.Errorf("each reference keeps its own fetched_at: %v, %v", first.FetchedAt, second.FetchedAt)
	}
	blobs := 0
	must(t, filepath.WalkDir(s.BlobRoot(), func(_ string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			blobs++
		}
		return err
	}))
	if blobs != 1 {
		t.Errorf("%d files under blobs/, want one", blobs)
	}
	if entries, _ := os.ReadDir(s.ObjectRoot()); len(entries) != 0 {
		t.Errorf("a blob reference wrote into objects/: %v", entries)
	}
	if entries, _ := os.ReadDir(filepath.Join(s.Root(), "tmp")); len(entries) != 0 {
		t.Errorf("the second commit's temporary file was not discarded: %v", entries)
	}
	if n, err := s.BlobReferences(ctx, digestOf(layer)); err != nil || n != 2 {
		t.Errorf("BlobReferences = %d, %v; want 2", n, err)
	}
}

// A blob lives under the digest it was verified against, and nowhere else:
// a key that is not blobs/sha256/<that digest> would let one repo's bytes be
// served under another digest to every repo.
func TestCommitRefusesABlobWhoseKeyIsNotItsDigest(t *testing.T) {
	s := newFS(t)
	for _, key := range []string{"blobs/sha256/" + digestOf("other bytes"), "files/pkg/pkg-1.0.whl"} {
		tmp, err := s.TempFile()
		must(t, err)
		tmp.WriteString(layer)
		id := ID{Repo: "docker", Upstream: "docker.io", Key: key}
		if err := s.Commit(ctx, id, tmp, metaFor(layer, KindBlob)); !errors.Is(err, ErrConflict) {
			t.Errorf("Commit under %q = %v, want ErrConflict", key, err)
		}
		if _, err := os.Stat(tmp.Name()); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the temporary file survived a refused commit: %v", err)
		}
	}
	if _, err := os.Stat(s.BlobPath(digestOf(layer))); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a refused commit left a blob: %v", err)
	}
	if entries, _ := os.ReadDir(s.MetaRoot()); len(entries) != 0 {
		t.Errorf("a refused commit left a sidecar: %v", entries)
	}
}

// Same digest, other size: the file on disk is not the one its digest names.
// It is never overwritten in silence; the commit fails and the damaged file
// stays for reconcile to judge.
func TestCommitRefusesABlobOfAnotherSizeUnderTheSameDigest(t *testing.T) {
	s := newFS(t)
	path := s.BlobPath(digestOf(layer))
	must(t, os.MkdirAll(filepath.Dir(path), 0o755))
	must(t, os.WriteFile(path, []byte("short"), 0o600))

	tmp, err := s.TempFile()
	must(t, err)
	tmp.WriteString(layer)
	err = s.Commit(ctx, hubRef, tmp, metaFor(layer, KindBlob))
	if err == nil || errors.Is(err, ErrConflict) || !strings.HasPrefix(err.Error(), "store: ") {
		t.Fatalf("Commit = %v, want a store error that is not a conflict", err)
	}
	if b, _ := os.ReadFile(path); string(b) != "short" {
		t.Errorf("the blob was overwritten: %q", b)
	}
	if _, err := os.Stat(s.metaPath(hubRef)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a reference was written for bytes that are not there: %v", err)
	}
	if _, err := os.Stat(tmp.Name()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the temporary file survived: %v", err)
	}
}

// One blob, many references, each with its own fetched_at: the stamp check of
// step 1 cannot hold for all of them, so it is skipped for blobs. The size
// check still applies, and a blob of the wrong size is plainly not cached:
// `index restamp` cannot repair it, so it is not "undescribed" either.
func TestABlobIsCheckedBySizeNotByStamp(t *testing.T) {
	s := newFS(t)
	putBlob(t, s, hubRef, layer, time.Now().Add(-time.Hour))
	putBlob(t, s, ghcrRef, layer, time.Now())
	path := s.BlobPath(digestOf(layer))
	elsewhen := time.Now().Add(-48 * time.Hour)
	must(t, os.Chtimes(path, elsewhen, elsewhen))
	for _, id := range []ID{hubRef, ghcrRef} {
		if _, err := s.Stat(ctx, id); err != nil {
			t.Errorf("Stat(%s) = %v", id, err)
		}
		if body, _ := read(t, s, id); body != layer {
			t.Errorf("Open(%s) = %q", id, body)
		}
	}

	must(t, os.Truncate(path, 3))
	for _, id := range []ID{hubRef, ghcrRef} {
		if _, err := s.Stat(ctx, id); !errors.Is(err, ErrNotFound) || errors.Is(err, ErrNotDescribed) {
			t.Errorf("Stat(%s) of a truncated blob = %v, want ErrNotFound and not ErrNotDescribed", id, err)
		}
		if _, _, err := s.Open(ctx, id); !errors.Is(err, ErrNotFound) || errors.Is(err, ErrNotDescribed) {
			t.Errorf("Open(%s) of a truncated blob = %v, want ErrNotFound and not ErrNotDescribed", id, err)
		}
	}
}

// Deleting a reference deletes the blob only with the last one (OCI spec
// §6.4).
func TestDeleteRemovesABlobWithItsLastReference(t *testing.T) {
	s := newFS(t)
	putBlob(t, s, hubRef, layer, time.Now())
	putBlob(t, s, ghcrRef, layer, time.Now())
	path := s.BlobPath(digestOf(layer))

	must(t, s.Delete(ctx, hubRef))
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("the blob went with a reference that was not the last: %v", err)
	}
	if _, err := s.Stat(ctx, hubRef); !errors.Is(err, ErrNotFound) {
		t.Errorf("the deleted reference is still cached: %v", err)
	}
	if body, _ := read(t, s, ghcrRef); body != layer {
		t.Errorf("the other reference: %q", body)
	}

	must(t, s.Delete(ctx, ghcrRef))
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the blob survived its last reference: %v", err)
	}
	if _, err := os.Stat(filepath.Dir(path)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("blobs/sha256 must be pruned once empty: %v", err)
	}
	if _, err := os.Stat(s.BlobRoot()); err != nil {
		t.Errorf("blobs/ itself must stay: %v", err)
	}
	for _, repo := range []string{"docker", "ghcr"} {
		if _, err := os.Stat(filepath.Join(s.MetaRoot(), repo)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("meta/%s must be pruned: %v", repo, err)
		}
	}
	if err := s.Delete(ctx, ghcrRef); err != nil {
		t.Errorf("deleting twice: %v", err)
	}
}

// A raw repo may hold a file whose path looks like a blob key. It is an
// ordinary object: its bytes stay in objects/, and they never reach the
// shared tree, where they would be served under a digest they do not have.
func TestAnObjectOfAnotherKindUnderABlobKeyStaysInObjects(t *testing.T) {
	s := newFS(t)
	id := ID{Repo: "tools", Upstream: "up", Key: "blobs/sha256/" + digestOf("the real layer")}
	put(t, s, id, "not the real layer")
	if _, err := os.Stat(s.ObjectPath(id)); err != nil {
		t.Fatalf("the raw file is not in objects/: %v", err)
	}
	if _, err := os.Stat(s.BlobPath(digestOf("the real layer"))); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a raw file reached blobs/: %v", err)
	}
	if body, _ := read(t, s, id); body != "not the real layer" {
		t.Errorf("body %q", body)
	}
	must(t, s.Delete(ctx, id))
	if _, err := os.Stat(s.ObjectPath(id)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Delete left the raw file: %v", err)
	}
}

// Walk yields references like any object: rebuild then has one row per
// (repo, upstream, key), and the per-repo figures count each (OCI spec §6.1).
func TestWalkYieldsEveryReference(t *testing.T) {
	s := newFS(t)
	putBlob(t, s, hubRef, layer, time.Now())
	putBlob(t, s, ghcrRef, layer, time.Now())
	put(t, s, wheel, "abc")
	gone := blobRef("docker", "docker.io", "a layer whose blob is gone")
	putBlob(t, s, gone, "a layer whose blob is gone", time.Now())
	must(t, os.Remove(s.BlobPath(digestOf("a layer whose blob is gone"))))

	sizes := map[string]int64{}
	must(t, s.Walk(ctx, func(m *Meta) error {
		sizes[m.ID().String()] = m.Size
		return nil
	}))
	want := map[string]int64{hubRef.String(): int64(len(layer)), ghcrRef.String(): int64(len(layer)), wheel.String(): 3}
	if len(sizes) != len(want) {
		t.Fatalf("walk = %v, want %v", sizes, want)
	}
	for id, size := range want {
		if sizes[id] != size {
			t.Errorf("%s: size %d, want %d", id, sizes[id], size)
		}
	}
}

func TestBlobReferences(t *testing.T) {
	s := newFS(t)
	hex := digestOf(layer)
	if n, err := s.BlobReferences(ctx, hex); err != nil || n != 0 {
		t.Fatalf("an empty store: %d, %v", n, err)
	}
	putBlob(t, s, hubRef, layer, time.Now())
	putBlob(t, s, ghcrRef, layer, time.Now())
	putBlob(t, s, blobRef("docker", "mirror", layer), layer, time.Now())
	putBlob(t, s, blobRef("docker", "docker.io", "another layer"), "another layer", time.Now())
	// A stray file where a repo directory belongs is not a reference.
	must(t, os.WriteFile(filepath.Join(s.MetaRoot(), "README"), []byte("x"), 0o600))
	if n, err := s.BlobReferences(ctx, hex); err != nil || n != 3 {
		t.Errorf("BlobReferences = %d, %v; want 3", n, err)
	}
	for _, bad := range []string{"", "abc", strings.ToUpper(hex), "../../etc/passwd"} {
		if _, err := s.BlobReferences(ctx, bad); err == nil {
			t.Errorf("BlobReferences(%q): want an error", bad)
		}
	}
}

// HasBlob is the cheap look the engine takes before it asks a registry to
// confirm a digest (auth spec §16, amendment C1): the file is there, whether
// or not a reference names it; a directory in its place is not a blob.
func TestHasBlob(t *testing.T) {
	s := newFS(t)
	hex := digestOf(layer)
	if ok, err := s.HasBlob(ctx, hex); err != nil || ok {
		t.Fatalf("an empty store: %v, %v", ok, err)
	}
	putBlob(t, s, hubRef, layer, time.Now())
	if ok, err := s.HasBlob(ctx, hex); err != nil || !ok {
		t.Errorf("a referenced blob: %v, %v", ok, err)
	}
	orphan := digestOf("an orphan")
	must(t, os.WriteFile(s.BlobPath(orphan), []byte("an orphan"), 0o600))
	if ok, err := s.HasBlob(ctx, orphan); err != nil || !ok {
		t.Errorf("an orphan: %v, %v", ok, err)
	}
	odd := digestOf("a directory")
	must(t, os.MkdirAll(s.BlobPath(odd), 0o700))
	if ok, err := s.HasBlob(ctx, odd); err != nil || ok {
		t.Errorf("a directory: %v, %v", ok, err)
	}
	for _, bad := range []string{"", "abc", strings.ToUpper(hex), "../../etc/passwd"} {
		if _, err := s.HasBlob(ctx, bad); err == nil {
			t.Errorf("HasBlob(%q): want an error", bad)
		}
	}
}

// The two rules of OCI spec §6.4, from the store's side: a blob without a
// reference is an orphan once it is older than the grace period (a younger
// one can be a commit between its two renames), and a reference whose blob is
// gone is an orphan sidecar.
func TestOrphanBlobsAndReferences(t *testing.T) {
	s := newFS(t)
	putBlob(t, s, hubRef, layer, time.Now())
	lonely := "a blob whose reference was never written"
	lonelyPath := s.BlobPath(digestOf(lonely))
	must(t, os.WriteFile(lonelyPath, []byte(lonely), 0o600))
	dangling := blobRef("ghcr", "ghcr.io", "a layer whose blob is gone")
	putBlob(t, s, dangling, "a layer whose blob is gone", time.Now())
	must(t, os.Remove(s.BlobPath(digestOf("a layer whose blob is gone"))))
	// What a later version may write beside sha256/ is not this version's to
	// remove.
	future := filepath.Join(s.BlobRoot(), "sha512", strings.Repeat("ab", 64))
	must(t, os.MkdirAll(filepath.Dir(future), 0o755))
	must(t, os.WriteFile(future, []byte("x"), 0o600))

	if found := orphans(t, s, OrphanGrace); len(found) != 0 {
		t.Fatalf("young orphans must be left alone: %v", found)
	}
	for _, path := range []string{lonelyPath, s.metaPath(dangling), future} {
		age(t, path)
	}
	want := map[string]string{
		"blobs/sha256/" + digestOf(lonely):            ReasonNoReference,
		"meta/ghcr/ghcr.io/" + dangling.Key + ".json": ReasonNoObject,
	}
	found := orphans(t, s, OrphanGrace)
	if len(found) != len(want) {
		t.Fatalf("orphans = %v, want %v", found, want)
	}
	for path, reason := range want {
		if found[path] != reason {
			t.Errorf("%s: %q, want %q", path, found[path], reason)
		}
	}
	_, err := s.Orphans(ctx, OrphanGrace, func(o Orphan) error { return s.RemoveOrphan(ctx, o) })
	must(t, err)
	if found := orphans(t, s, 0); len(found) != 0 {
		t.Fatalf("after removal: %v", found)
	}
	if _, err := os.Stat(future); err != nil {
		t.Errorf("a file of a later version was removed: %v", err)
	}
	if body, _ := read(t, s, hubRef); body != layer {
		t.Errorf("the healthy reference: %q", body)
	}
}

// Reconcile paces itself, so minutes pass between the report of an orphan
// blob and its removal. A commit that lands in between finds the blob there,
// keeps it, and writes its reference: the blob is no longer an orphan and
// must survive, although its own modification time did not change.
func TestRemoveOrphanLeavesABlobThatGainedAReference(t *testing.T) {
	s := newFS(t)
	path := s.BlobPath(digestOf(layer))
	must(t, os.MkdirAll(filepath.Dir(path), 0o755))
	must(t, os.WriteFile(path, []byte(layer), 0o600))
	age(t, path)
	var reported []Orphan
	_, err := s.Orphans(ctx, OrphanGrace, func(o Orphan) error {
		reported = append(reported, o)
		return nil
	})
	must(t, err)
	if len(reported) != 1 || reported[0].Reason != ReasonNoReference {
		t.Fatalf("reported %v", reported)
	}

	putBlob(t, s, hubRef, layer, time.Now())
	if err := s.RemoveOrphan(ctx, reported[0]); !errors.Is(err, ErrOrphanChanged) {
		t.Fatalf("RemoveOrphan = %v, want ErrOrphanChanged", err)
	}
	if body, _ := read(t, s, hubRef); body != layer {
		t.Errorf("the reference lost its blob: %q", body)
	}
}

// OCI spec §11: fifty concurrent fills of one digest through two repos
// produce one file and two references. The engine serializes by reference,
// not by digest, so the two repos' commits do meet here.
func TestConcurrentCommitsOfOneDigestKeepOneBlob(t *testing.T) {
	s := newFS(t)
	var wg sync.WaitGroup
	errs := make(chan error, 50)
	for i := range 50 {
		id := hubRef
		if i%2 == 1 {
			id = ghcrRef
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			tmp, err := s.TempFile()
			if err != nil {
				errs <- err
				return
			}
			tmp.WriteString(layer)
			errs <- s.Commit(ctx, id, tmp, metaFor(layer, KindBlob))
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		must(t, err)
	}
	if n, err := s.BlobReferences(ctx, digestOf(layer)); err != nil || n != 2 {
		t.Errorf("BlobReferences = %d, %v; want 2", n, err)
	}
	for _, id := range []ID{hubRef, ghcrRef} {
		if body, _ := read(t, s, id); body != layer {
			t.Errorf("%s: %q", id, body)
		}
	}
	if entries, _ := os.ReadDir(filepath.Join(s.Root(), "tmp")); len(entries) != 0 {
		t.Errorf("temporary files were left: %d", len(entries))
	}
}

// The last-reference check and the commit of another reference race unless
// the store orders them: a delete that counts no reference, while a commit
// has found the blob present and not yet written its sidecar, removes the
// blob under a reference that is about to exist. Each goroutine checks that
// the reference it has just committed opens.
func TestCommitAndDeleteOfOneDigestThroughTwoRepos(t *testing.T) {
	s := newFS(t)
	const rounds = 200
	churn := func(id ID) error {
		for i := 0; i < rounds; i++ {
			tmp, err := s.TempFile()
			if err != nil {
				return err
			}
			tmp.WriteString(layer)
			if err := s.Commit(ctx, id, tmp, metaFor(layer, KindBlob)); err != nil {
				return err
			}
			obj, _, err := s.Open(ctx, id)
			if err != nil {
				return fmt.Errorf("round %d: a reference just committed does not open: %w", i, err)
			}
			obj.Close()
			if err := s.Delete(ctx, id); err != nil {
				return err
			}
		}
		return nil
	}
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for _, id := range []ID{hubRef, ghcrRef} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- churn(id)
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		must(t, err)
	}
	if _, err := os.Stat(s.BlobPath(digestOf(layer))); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the blob outlived every reference: %v", err)
	}
}

// linkMeta is the sidecar a fill writes for a reference whose bytes another
// repo already brought in.
func linkMeta(body string) *Meta {
	m := metaFor(body, KindBlob)
	m.Name = "library/nginx"
	return m
}

// Spec §11: a request refills a reference without downloading when the blob
// is already held. LinkBlob writes the sidecar and nothing else.
func TestLinkBlobReferencesABlobAlreadyHeld(t *testing.T) {
	s := newFS(t)
	putBlob(t, s, hubRef, layer, time.Now())
	path := s.BlobPath(digestOf(layer))
	before, err := os.Stat(path)
	must(t, err)

	must(t, s.LinkBlob(ctx, ghcrRef, linkMeta(layer)))
	body, m := read(t, s, ghcrRef)
	if body != layer || m.ID() != ghcrRef || m.Kind != KindBlob || m.V != MetaVersion {
		t.Errorf("the linked reference: body %q, sidecar %+v", body, m)
	}
	if n, err := s.BlobReferences(ctx, digestOf(layer)); err != nil || n != 2 {
		t.Errorf("BlobReferences = %d, %v; want 2", n, err)
	}
	after, err := os.Stat(path)
	must(t, err)
	if !after.ModTime().Equal(before.ModTime()) || after.Size() != before.Size() {
		t.Error("linking touched the blob")
	}
	if entries, _ := os.ReadDir(filepath.Join(s.Root(), "tmp")); len(entries) != 0 {
		t.Errorf("a link left temporary files: %v", entries)
	}
}

// Without the bytes, or with bytes of another size, there is nothing to
// reference: ErrNotFound sends the caller to a fill, and the blob on disk is
// never touched.
func TestLinkBlobNeedsTheBlobWithItsSize(t *testing.T) {
	s := newFS(t)
	if err := s.LinkBlob(ctx, ghcrRef, linkMeta(layer)); !errors.Is(err, ErrNotFound) {
		t.Errorf("LinkBlob of an absent blob = %v, want ErrNotFound", err)
	}
	if _, err := os.Stat(s.metaPath(ghcrRef)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a reference was written without a blob: %v", err)
	}
	if entries, _ := os.ReadDir(s.MetaRoot()); len(entries) != 0 {
		t.Errorf("a refused link left directories: %v", entries)
	}

	path := s.BlobPath(digestOf(layer))
	must(t, os.MkdirAll(filepath.Dir(path), 0o755))
	must(t, os.WriteFile(path, []byte("short"), 0o600))
	if err := s.LinkBlob(ctx, ghcrRef, linkMeta(layer)); !errors.Is(err, ErrNotFound) {
		t.Errorf("LinkBlob to a blob of another size = %v, want ErrNotFound", err)
	}
	if b, _ := os.ReadFile(path); string(b) != "short" {
		t.Errorf("the blob was touched: %q", b)
	}
	if _, err := os.Stat(s.metaPath(ghcrRef)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a reference was written for bytes of another size: %v", err)
	}
}

// A link names its blob by its key, like a commit: anything else is refused
// before the store is looked at.
func TestLinkBlobRefusesWhatIsNotABlobReference(t *testing.T) {
	s := newFS(t)
	putBlob(t, s, hubRef, layer, time.Now())
	other := ID{Repo: "ghcr", Upstream: "ghcr.io", Key: "blobs/sha256/" + digestOf("other bytes")}
	if err := s.LinkBlob(ctx, other, linkMeta(layer)); !errors.Is(err, ErrConflict) {
		t.Errorf("a key of another digest: %v, want ErrConflict", err)
	}
	file := metaFor(layer, KindFile)
	if err := s.LinkBlob(ctx, ghcrRef, file); err == nil || errors.Is(err, ErrNotFound) {
		t.Errorf("a sidecar of kind file: %v, want a refusal", err)
	}
	if err := s.LinkBlob(ctx, ID{Repo: "Bad", Upstream: "x", Key: hubRef.Key}, linkMeta(layer)); !errors.Is(err, ErrInvalidKey) {
		t.Errorf("an invalid id: %v", err)
	}
	if n, _ := s.BlobReferences(ctx, digestOf(layer)); n != 1 {
		t.Errorf("a refused link was written: %d references", n)
	}
}

// The delete of a blob's last reference and a link to it race unless the
// store orders them. Either the link wins, and the blob stays with the new
// reference, or the delete wins, and the link is told the blob is gone; never
// a reference without a blob.
func TestLinkBlobAgainstTheDeleteOfTheLastReference(t *testing.T) {
	s := newFS(t)
	path := s.BlobPath(digestOf(layer))
	linked, refused := 0, 0
	for round := range 200 {
		putBlob(t, s, hubRef, layer, time.Now())
		var wg sync.WaitGroup
		var delErr, linkErr error
		wg.Add(2)
		go func() {
			defer wg.Done()
			delErr = s.Delete(ctx, hubRef)
		}()
		go func() {
			defer wg.Done()
			linkErr = s.LinkBlob(ctx, ghcrRef, linkMeta(layer))
		}()
		wg.Wait()
		must(t, delErr)
		_, blobErr := os.Stat(path)
		n, err := s.BlobReferences(ctx, digestOf(layer))
		must(t, err)
		switch {
		case linkErr == nil:
			linked++
			if blobErr != nil || n != 1 {
				t.Fatalf("round %d: the link won, but the blob is %v with %d references", round, blobErr, n)
			}
			if body, _ := read(t, s, ghcrRef); body != layer {
				t.Fatalf("round %d: the linked reference reads %q", round, body)
			}
		case errors.Is(linkErr, ErrNotFound):
			refused++
			if !errors.Is(blobErr, os.ErrNotExist) || n != 0 {
				t.Fatalf("round %d: the delete won, but the blob is %v with %d references", round, blobErr, n)
			}
		default:
			t.Fatalf("round %d: LinkBlob = %v", round, linkErr)
		}
		must(t, s.Delete(ctx, ghcrRef))
	}
	t.Logf("%d links won, %d deletes won", linked, refused)
}

// The engine asks for a blob by digest, before it knows the size: a link with
// m.Size zero takes the size from another reference of the blob, which the
// blob on disk must have, and the new reference records it.
func TestLinkBlobWithAnUnknownSizeTakesTheBlobs(t *testing.T) {
	s := newFS(t)
	putBlob(t, s, hubRef, layer, time.Now())
	m := linkMeta(layer)
	m.Size = 0
	must(t, s.LinkBlob(ctx, ghcrRef, m))
	if m.Size != int64(len(layer)) {
		t.Errorf("m.Size = %d, want the blob's %d", m.Size, len(layer))
	}
	b, err := os.ReadFile(s.metaPath(ghcrRef))
	must(t, err)
	written, err := DecodeMeta(b)
	must(t, err)
	if written.Size != int64(len(layer)) {
		t.Errorf("the sidecar says %d bytes, want %d", written.Size, len(layer))
	}
	if body, _ := read(t, s, ghcrRef); body != layer {
		t.Errorf("the linked reference reads %q", body)
	}

	// Unknown size or not, there must be a blob to link to.
	absent := blobRef("ghcr", "ghcr.io", "a layer nobody holds")
	unknown := linkMeta("a layer nobody holds")
	unknown.Size = 0
	if err := s.LinkBlob(ctx, absent, unknown); !errors.Is(err, ErrNotFound) {
		t.Errorf("LinkBlob of an absent blob with an unknown size = %v, want ErrNotFound", err)
	}
}

// writeOrphan puts body at the blob path of digest without any reference,
// which is what a crash between a blob's rename and its sidecar leaves, or a
// copy of the data directory that lost the meta/ tree.
func writeOrphan(t *testing.T, s *FS, digest, body string) string {
	t.Helper()
	path := s.BlobPath(digest)
	must(t, os.MkdirAll(filepath.Dir(path), 0o755))
	must(t, os.WriteFile(path, []byte(body), 0o644))
	return path
}

// A blob with no reference and an unknown size is only as good as its
// digest: a truncated orphan is not linked (review 1, F3), because its size
// would become the truth of every reference linked to it afterwards. The
// file is left alone for reconcile, and the caller downloads.
func TestLinkBlobRefusesATruncatedOrphan(t *testing.T) {
	s := newFS(t)
	path := writeOrphan(t, s, digestOf(layer), layer[:10])
	m := linkMeta(layer)
	m.Size = 0
	if err := s.LinkBlob(ctx, ghcrRef, m); !errors.Is(err, ErrNotFound) {
		t.Fatalf("LinkBlob of a truncated orphan = %v, want ErrNotFound", err)
	}
	if _, err := os.Stat(s.metaPath(ghcrRef)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a reference was written for a truncated blob: %v", err)
	}
	if b, _ := os.ReadFile(path); string(b) != layer[:10] {
		t.Errorf("the orphan was touched: %q", b)
	}
}

// With another reference to the blob, its sidecar says how many bytes the
// digest names: a blob truncated since is not linked, whatever it holds.
func TestLinkBlobRefusesATruncatedBlobThatASiblingDescribes(t *testing.T) {
	s := newFS(t)
	putBlob(t, s, hubRef, layer, time.Now())
	path := s.BlobPath(digestOf(layer))
	must(t, os.Truncate(path, 10))
	m := linkMeta(layer)
	m.Size = 0
	if err := s.LinkBlob(ctx, ghcrRef, m); !errors.Is(err, ErrNotFound) {
		t.Fatalf("LinkBlob of a truncated blob = %v, want ErrNotFound", err)
	}
	if n, err := s.BlobReferences(ctx, digestOf(layer)); err != nil || n != 1 {
		t.Errorf("BlobReferences = %d, %v; want the sibling alone", n, err)
	}
}

// An orphan whose bytes are the digest's is linked: it is hashed once, and
// the reference records the size of what was hashed.
func TestLinkBlobHashesAnIntactOrphan(t *testing.T) {
	s := newFS(t)
	writeOrphan(t, s, digestOf(layer), layer)
	m := linkMeta(layer)
	m.Size = 0
	must(t, s.LinkBlob(ctx, ghcrRef, m))
	if m.Size != int64(len(layer)) {
		t.Errorf("m.Size = %d, want %d", m.Size, len(layer))
	}
	if body, got := read(t, s, ghcrRef); body != layer || got.Size != int64(len(layer)) {
		t.Errorf("the linked reference reads %q, sidecar %+v", body, got)
	}

	// Bytes of the right length that are not the digest's are refused.
	forged := strings.Repeat("x", len(layer))
	other := blobRef("ghcr", "ghcr.io", "another layer")
	writeOrphan(t, s, digestOf("another layer"), forged)
	om := linkMeta("another layer")
	om.Size = 0
	if err := s.LinkBlob(ctx, other, om); !errors.Is(err, ErrNotFound) {
		t.Errorf("LinkBlob of an orphan that is not its digest = %v, want ErrNotFound", err)
	}
}

// A blob another reference describes is checked by size alone, like every
// read of a blob: hashing it on every link would cost a read of the whole
// layer for each repo that asks. The probe proves it: bytes of the right
// size that are not the digest's are linked all the same, which only a size
// check does.
func TestLinkBlobWithASiblingChecksTheSizeOnly(t *testing.T) {
	s := newFS(t)
	putBlob(t, s, hubRef, layer, time.Now())
	must(t, os.WriteFile(s.BlobPath(digestOf(layer)), []byte(strings.Repeat("y", len(layer))), 0o644))
	m := linkMeta(layer)
	m.Size = 0
	if err := s.LinkBlob(ctx, ghcrRef, m); err != nil {
		t.Fatalf("LinkBlob = %v, want the size check alone to pass", err)
	}
	if m.Size != int64(len(layer)) {
		t.Errorf("m.Size = %d, want the sibling's %d", m.Size, len(layer))
	}
}

// A sibling sidecar that cannot be read says nothing about the size: the
// link falls back to the hash, as for an orphan.
func TestLinkBlobIgnoresAnUnreadableSibling(t *testing.T) {
	s := newFS(t)
	putBlob(t, s, hubRef, layer, time.Now())
	must(t, os.WriteFile(s.metaPath(hubRef), []byte("{not json"), 0o644))
	must(t, os.Truncate(s.BlobPath(digestOf(layer)), 10))
	m := linkMeta(layer)
	m.Size = 0
	if err := s.LinkBlob(ctx, ghcrRef, m); !errors.Is(err, ErrNotFound) {
		t.Errorf("LinkBlob of a truncated blob beside an unreadable sidecar = %v, want ErrNotFound", err)
	}
}
