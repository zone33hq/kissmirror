package store

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// A hosted OCI layer is a blob reference in the repo's _hosted slot (Plan S
// ruling S1): its bytes are in the shared tree.
func putHostedBlob(t *testing.T, s *FS, repo, body string) ID {
	t.Helper()
	id := ID{Repo: repo, Upstream: HostedUpstream, Key: "blobs/sha256/" + digestOf(body)}
	tmp, err := s.TempFile()
	must(t, err)
	_, err = tmp.WriteString(body)
	must(t, err)
	m := metaFor(body, KindBlob)
	m.Name = ""
	m.Record = sampleRecord()
	must(t, s.Commit(ctx, id, tmp, m))
	return id
}

// HasObject and HashObject look at a blob reference's bytes where they are,
// the shared tree (Plan S ruling S3): at the object path a hosted layer is
// never there, and accept-missing would take every layer of a hosted oci
// repo for lost and remove its reference, and the layer with it.
func TestHasObjectFindsAHostedBlobInTheSharedTree(t *testing.T) {
	s := newFS(t)
	id := putHostedBlob(t, s, "apps", layer)
	if _, err := os.Lstat(s.objectPath(id)); !os.IsNotExist(err) {
		t.Fatalf("a blob's bytes are not in objects/: %v", err)
	}
	there, err := s.HasObject(ctx, id)
	if err != nil || !there {
		t.Fatalf("HasObject of a hosted blob: %v %v", there, err)
	}
	sum, _, err := s.HashObject(ctx, id)
	if err != nil || sum != digestOf(layer) {
		t.Fatalf("HashObject of a hosted blob: %q %v", sum, err)
	}

	// Bytes of another size are not the blob (OCI spec §6.1): they are
	// lost, and reconcile says so, as a read does.
	must(t, os.WriteFile(s.BlobPath(digestOf(layer)), []byte("short"), 0o600))
	if there, err := s.HasObject(ctx, id); err != nil || there {
		t.Fatalf("a damaged blob: %v %v", there, err)
	}
	if _, _, err := s.HashObject(ctx, id); err != ErrNotFound {
		t.Fatalf("HashObject of a damaged blob: %v", err)
	}

	// A sidecar that cannot be read says nothing of where the bytes are:
	// a blob of the digest in the shared tree keeps them.
	must(t, os.WriteFile(s.metaPath(id), []byte("{not json"), 0o600))
	if there, err := s.HasObject(ctx, id); err != nil || !there {
		t.Fatalf("a blob under an unreadable sidecar: %v %v", there, err)
	}

	// Without a sidecar, a blob of the digest in the shared tree still
	// counts (Plan S ruling S105): the reference may be what was lost, and
	// a stored manifest may still name the bytes. Once the blob is gone
	// too, nothing is there.
	must(t, os.Remove(s.metaPath(id)))
	if there, err := s.HasObject(ctx, id); err != nil || !there {
		t.Fatalf("a blob without its reference: %v %v", there, err)
	}
	must(t, os.Remove(s.BlobPath(digestOf(layer))))
	if there, err := s.HasObject(ctx, id); err != nil || there {
		t.Fatalf("a reference and a blob both gone: %v %v", there, err)
	}
	raw := ID{Repo: "tools", Upstream: HostedUpstream, Key: "blobs/sha256/" + digestOf("raw")}
	putHosted(t, s, raw, "raw", sampleRecord())
	if there, err := s.HasObject(ctx, raw); err != nil || !there {
		t.Fatalf("a raw file under a blob-like key: %v %v", there, err)
	}
	if sum, _, err := s.HashObject(ctx, raw); err != nil || sum != digestOf("raw") {
		t.Fatalf("HashObject of a raw file under a blob-like key: %q %v", sum, err)
	}
}

// A hosted blob commit makes the blob's rename durable before its reference
// is written, and the reference after (Plan S ruling S3), as a hosted
// object's commit does; a proxy's does neither.
func TestAHostedBlobCommitSyncsItsDirectories(t *testing.T) {
	s := newFS(t)
	var synced []string
	s.fault = func(op, path string) error {
		if op == "sync" {
			synced = append(synced, path)
		}
		return nil
	}
	id := putHostedBlob(t, s, "apps", layer)
	blobDir := filepath.Dir(s.BlobPath(digestOf(layer)))
	metaDir := filepath.Dir(s.metaPath(id))
	if len(synced) == 0 || synced[0] != blobDir || !slices.Contains(synced, metaDir) {
		t.Fatalf("synced %q, want %s first, then %s", synced, blobDir, metaDir)
	}
	if i, j := slices.Index(synced, s.blobs), slices.Index(synced, metaDir); i < 0 || i > j {
		t.Fatalf("the blob tree's root is made durable before the reference: %q", synced)
	}

	synced = nil
	putBlob(t, s, blobRef("docker", "docker.io", "proxy layer"), "proxy layer", time.Now())
	if len(synced) != 0 {
		t.Fatalf("a proxy blob commit synced %q", synced)
	}

	// A mount of a blob already held into another hosted repo does the same.
	synced = nil
	other := ID{Repo: "apps2", Upstream: HostedUpstream, Key: id.Key}
	lm := linkMeta(layer)
	lm.Name, lm.Record = "", sampleRecord()
	must(t, s.LinkBlob(ctx, other, lm))
	if len(synced) == 0 || synced[0] != blobDir || !slices.Contains(synced, filepath.Dir(s.metaPath(other))) {
		t.Fatalf("a hosted link synced %q", synced)
	}
}

// A hosted blob and its reference are never orphans (Plan S ruling S3): the
// walk finds the bytes where the reference says, and the reference counts
// for the shared blob.
func TestAHostedBlobIsNoOrphan(t *testing.T) {
	s := newFS(t)
	putHostedBlob(t, s, "apps", layer)
	var found []Orphan
	_, err := s.Orphans(ctx, 0, func(o Orphan) error { found = append(found, o); return nil })
	must(t, err)
	if len(found) != 0 {
		t.Fatalf("orphans: %+v", found)
	}
	if n, err := s.BlobReferences(ctx, digestOf(layer)); err != nil || n != 1 {
		t.Fatalf("references: %d %v", n, err)
	}
}
