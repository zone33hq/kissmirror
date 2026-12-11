package store

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// The blobs/ tree of OCI spec §6.1: a layer or a config blob is stored once,
// under its digest, whatever repo, upstream or image it came through. What a
// repo holds of it is a reference: an ordinary sidecar under
// meta/<repo>/<upstream>/blobs/sha256/<hex>.json whose kind is blob. The
// sidecar says which bytes; the digest says where they are.
//
// Only sha256 is stored in this step (the drafting brief's amendment to OCI
// spec §6.1): the distribution spec requires it, makes sha512 optional, and no
// public registry serves the latter.

// blobPrefix is the key of a blob reference without its digest.
const blobPrefix = "blobs/sha256/"

// blobStripes is how many locks order the commits and deletes of blobs. A
// lock per digest would need a map that grows with every layer ever pulled
// and a way to shrink it; 256 stripes, picked by the digest's first byte, are
// a fixed cost, and two digests that share a stripe only wait for each other
// for the length of a rename and a sidecar write.
const blobStripes = 256

// IsBlobKey reports whether key is "blobs/sha256/<64 hex>" and returns the
// hex. The digest is lower case, like every sha256 of a sidecar: it is also
// the blob's file name, and a file system that folds case must not be offered
// two names for one blob.
func IsBlobKey(key string) (hex string, ok bool) {
	rest, found := strings.CutPrefix(key, blobPrefix)
	if !found || !sha256RE.MatchString(rest) {
		return "", false
	}
	return rest, true
}

// BlobRoot is the blobs/ tree; BlobPath is where the bytes of one digest
// live. The offline index commands need them for the same reason they need
// ObjectRoot: they name files that Walk skips.
func (s *FS) BlobRoot() string { return s.blobs }

func (s *FS) BlobPath(hex string) string {
	return filepath.Join(s.blobs, "sha256", hex)
}

// DataPath is where the bytes that m describes live: the shared tree for a
// blob reference, the objects tree for everything else. The kind decides,
// not the key: a raw repo may hold a file whose path looks like a blob key,
// and its bytes must never reach the tree that other repos read by digest.
// Meta.validate guarantees that a blob's key is blobs/sha256/<its sha256>.
func (s *FS) DataPath(m *Meta) string {
	if m.Kind == KindBlob {
		return s.BlobPath(m.SHA256)
	}
	return s.objectPath(m.ID())
}

// HasBlob reports whether blobs/sha256/<hex> is a regular file: one stat,
// which is all the engine needs before it asks a registry about the digest.
func (s *FS) HasBlob(ctx context.Context, hex string) (bool, error) {
	if !sha256RE.MatchString(hex) {
		return false, fmt.Errorf("store: %.80q is not a sha256 digest", hex)
	}
	fi, err := os.Lstat(s.BlobPath(hex))
	switch {
	case err != nil && absent(err):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("store: blob %s: %w", hex, err)
	}
	return fi.Mode().IsRegular(), nil
}

// BlobReferences counts the reference sidecars of a blob across every repo
// and upstream: meta/*/*/blobs/sha256/<hex>.json, at most repos × upstreams
// stats (the drafting brief's amendment to OCI spec §6.4). The store answers
// it, never the index: the store is the truth, and a question that decides
// whether bytes are deleted must not depend on a cache of it.
//
// Any regular file at that path counts, whatever it holds: a sidecar that is
// unreadable, or written by a raw repo whose path happens to look like a blob
// key, keeps the blob a little longer than necessary, which costs room and
// never a download.
func (s *FS) BlobReferences(ctx context.Context, hex string) (int, error) {
	n := 0
	err := s.eachBlobReference(ctx, hex, func(string) bool {
		n++
		return true
	})
	if err != nil {
		return 0, err
	}
	return n, nil
}

// eachBlobReference calls fn with the path of every regular file at
// meta/*/*/blobs/sha256/<hex>.json, until fn returns false. The directories
// are read by hand rather than globbed, because the data directory's own
// name may hold a glob's metacharacters.
func (s *FS) eachBlobReference(ctx context.Context, hex string, fn func(path string) bool) error {
	if !sha256RE.MatchString(hex) {
		return fmt.Errorf("store: %.80q is not a sha256 digest", hex)
	}
	repos, err := os.ReadDir(s.meta)
	if err != nil {
		return fmt.Errorf("store: blob references: %w", err)
	}
	for _, repo := range repos {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !repo.IsDir() {
			continue
		}
		upstreams, err := os.ReadDir(filepath.Join(s.meta, repo.Name()))
		if err != nil {
			if absent(err) {
				continue
			}
			return fmt.Errorf("store: blob references: %w", err)
		}
		for _, up := range upstreams {
			if !up.IsDir() {
				continue
			}
			path := filepath.Join(s.meta, repo.Name(), up.Name(), "blobs", "sha256", hex+".json")
			fi, err := os.Lstat(path)
			switch {
			case err == nil && fi.Mode().IsRegular():
				if !fn(path) {
					return nil
				}
			case err != nil && !absent(err):
				return fmt.Errorf("store: blob references: %w", err)
			}
		}
	}
	return nil
}

// referencedSize returns the size that a readable reference of the blob
// records, and false when no reference can say: none exists, or none decodes
// as a blob sidecar of that digest. Every reference was written for the same
// digest, from bytes that were verified against it or linked to bytes that
// were, so the first one that reads is as good as any.
func (s *FS) referencedSize(ctx context.Context, hex string) (int64, bool, error) {
	var size int64
	found := false
	err := s.eachBlobReference(ctx, hex, func(path string) bool {
		b, err := os.ReadFile(path)
		if err != nil {
			return true
		}
		m, err := DecodeMeta(b)
		if err != nil || m.Kind != KindBlob || m.SHA256 != hex {
			return true
		}
		size, found = m.Size, true
		return false
	})
	return size, found, err
}

// lockBlob takes the stripe of a digest and returns its release. It orders
// the three operations that decide whether a blob exists: a commit (blob in
// place, then its reference written), a delete (reference removed, then the
// blob if it was the last) and the removal of an orphan. Without it a delete
// in one repo can count no reference while a commit in another has found the
// blob present and not yet written its sidecar, and remove the blob under a
// reference that is about to exist. The engine cannot order them: it locks by
// reference, and the two references differ.
func (s *FS) lockBlob(hex string) func() {
	b, _ := strconv.ParseUint(hex[:2], 16, 8)
	mu := &s.blobLocks[b]
	mu.Lock()
	return mu.Unlock
}

// commitBlob is the commit point of OCI spec §6.1: the finished temporary
// file becomes blobs/sha256/<hex> when that path is free and is discarded when
// it is not, since the bytes are the same by digest; then the reference
// sidecar is written. Blob first, reference second, so that a crash between
// the two leaves an orphan blob, which reconcile removes, and never a
// reference without bytes.
//
// A blob already there with another size is not the one its digest names.
// It is never overwritten in silence: the commit fails, the engine serves the
// verified download without keeping it, and the damaged file is not
// "cached" either (checkObject), so reconcile removes its references and
// then the file itself.
func (s *FS) commitBlob(id ID, tmp string, m *Meta, sidecar []byte) error {
	defer s.lockBlob(m.SHA256)()
	blob := s.BlobPath(m.SHA256)
	placed := false
	switch fi, err := os.Lstat(blob); {
	case err == nil && !fi.Mode().IsRegular():
		return failed("commit", id, ErrConflict)
	case err == nil && fi.Size() != m.Size:
		return fmt.Errorf("store: commit %s: the blob already stored under this digest holds %d bytes, the sidecar says %d", id, fi.Size(), m.Size)
	case err == nil:
		if err := os.Remove(tmp); err != nil && !absent(err) {
			return failed("commit", id, err)
		}
	case absent(err):
		if err := s.renameInto(tmp, blob); err != nil {
			s.prune(filepath.Dir(blob), s.blobs)
			return failed("commit", id, err)
		}
		placed = true
	default:
		return failed("commit", id, err)
	}
	// A hosted reference is an original's (Plan S ruling S3): nothing can
	// fetch the layer again, so the blob's rename, whether this commit made
	// it or a proxy's fill did, is durable before the reference is written,
	// as commitHosted makes an object's, and the reference's after.
	if id.Hosted() {
		if err := s.syncDirs(filepath.Dir(blob), s.blobs); err != nil {
			if placed {
				_ = s.dropUnreferenced(context.Background(), m.SHA256) // an orphan the collection removes
			}
			return failed("commit", id, err)
		}
	}
	if err := s.writeSidecar(id, sidecar); err != nil {
		s.prune(filepath.Dir(s.metaPath(id)), s.meta)
		if placed {
			// The blob this commit placed would otherwise wait an hour as an
			// orphan. It stays only when another repo's reference was already
			// waiting for exactly these bytes, which the count finds.
			_ = s.dropUnreferenced(context.Background(), m.SHA256)
		}
		return err
	}
	if id.Hosted() {
		if err := s.syncDirs(filepath.Dir(s.metaPath(id)), s.meta); err != nil {
			return failed("commit", id, err)
		}
	}
	return nil
}

// LinkBlob writes the reference sidecar of id for a blob the store already
// holds: blobs/sha256/<m.SHA256> with exactly m.Size bytes. It is how a
// request "refills the reference without downloading" (OCI spec §11): a
// layer that another repo, another upstream, or a commit whose reference
// never got written brought in is referenced again without its bytes
// crossing the network.
//
// m.Size zero means "unknown": the engine asks for a blob by digest and does
// not know its size before talking to the upstream, which is the request a
// link exists to avoid. The size of the file on disk is not evidence of
// anything by itself: a truncated blob would become the truth of every
// reference linked to it (review 1, F3). So the size comes from another
// reference of the blob when one can be read, and the file must have exactly
// that size, which is the check every read of a blob makes (OCI spec §6.1);
// when no reference exists, the blob is an orphan that nothing vouches for,
// and it is hashed once and linked only when it is its digest. A non-zero
// m.Size must match the blob exactly. The size is recorded in m and in the
// sidecar.
//
// It returns ErrNotFound when the blob is absent or not the one the digest
// names, and then writes nothing and never touches the blob: the caller fills
// as for any miss, and reconcile removes an orphan that stays unreferenced.
// It returns ErrConflict when id is not the blob key of m.SHA256, like
// Commit. The link happens under the digest's stripe, so a delete of the
// blob's last reference either sees the new reference and keeps the blob, or
// removes the blob first and the link finds nothing to link to; a reference
// without a blob never results. It fills the identifier fields of m.
func (s *FS) LinkBlob(ctx context.Context, id ID, m *Meta) error {
	if err := id.Validate(); err != nil {
		return err
	}
	if m.Kind != KindBlob {
		return fmt.Errorf("store: link %s: only a blob reference can be linked, not kind %q", id, m.Kind)
	}
	if hex, ok := IsBlobKey(id.Key); !ok || hex != m.SHA256 {
		return fmt.Errorf("%w: %s: a blob is referenced under blobs/sha256/<its sha256>", ErrConflict, id)
	}
	m.V, m.Repo, m.Upstream, m.Key = MetaVersion, id.Repo, id.Upstream, id.Key
	// Validated before the lock is taken, so that a malformed sidecar is
	// refused without waiting on anybody; encoded again once the size is
	// known.
	if _, err := m.Encode(); err != nil {
		return err
	}
	defer s.lockBlob(m.SHA256)()
	path := s.BlobPath(m.SHA256)
	fi, err := os.Lstat(path)
	switch {
	case err != nil && absent(err):
		return ErrNotFound
	case err != nil:
		return failed("link", id, err)
	case !fi.Mode().IsRegular() || (m.Size != 0 && fi.Size() != m.Size):
		return ErrNotFound
	}
	if m.Size == 0 {
		size, err := s.vouchedSize(ctx, m.SHA256, path, fi.Size())
		if err != nil {
			if !errors.Is(err, ErrNotFound) {
				err = failed("link", id, err)
			}
			return err
		}
		m.Size = size
	}
	sidecar, err := m.Encode()
	if err != nil {
		return err
	}
	if id.Hosted() {
		// A hosted mount (Plan S ruling S3): the blob is made durable before
		// the reference that vouches for it, the reference after, as a
		// hosted commit does.
		if err := s.syncDirs(filepath.Dir(path), s.blobs); err != nil {
			return failed("link", id, err)
		}
	}
	if err := s.writeSidecar(id, sidecar); err != nil {
		s.prune(filepath.Dir(s.metaPath(id)), s.meta)
		return err
	}
	if id.Hosted() {
		if err := s.syncDirs(filepath.Dir(s.metaPath(id)), s.meta); err != nil {
			return failed("link", id, err)
		}
	}
	return nil
}

// vouchedSize returns the size of the blob at path, whose file holds size
// bytes, once something vouches for it: a reference of the blob that records
// that very size, or, with no readable reference, the file's own sha256. It
// returns ErrNotFound when the bytes are not the ones the digest names. The
// caller holds the digest's stripe, so nothing replaces the file meanwhile.
//
// Hashing reads the whole blob under the stripe, which holds up the commits
// of the digests that share it for as long. It only happens for an orphan,
// which a crash or a restore without meta/ leaves and a link consumes, so
// it is paid once per orphan; the caller's context stops it.
func (s *FS) vouchedSize(ctx context.Context, hex, path string, size int64) (int64, error) {
	want, found, err := s.referencedSize(ctx, hex)
	switch {
	case err != nil:
		return 0, err
	case found && want == size:
		return size, nil
	case found:
		return 0, ErrNotFound
	}
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, ctxReader{ctx, f})
	if err != nil {
		return 0, err
	}
	if n != size || fmt.Sprintf("%x", h.Sum(nil)) != hex {
		return 0, ErrNotFound
	}
	return size, nil
}

// ctxReader stops a long read when its context ends.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

// dropUnreferenced removes a blob that no sidecar references any more, and
// the directory it leaves empty. The caller holds the digest's stripe.
func (s *FS) dropUnreferenced(ctx context.Context, hex string) error {
	n, err := s.BlobReferences(ctx, hex)
	if err != nil || n > 0 {
		return err
	}
	blob := s.BlobPath(hex)
	if fi, err := os.Lstat(blob); err != nil || !fi.Mode().IsRegular() {
		if err != nil && !absent(err) {
			return err
		}
		return nil
	}
	if err := os.Remove(blob); err != nil && !absent(err) {
		return err
	}
	s.prune(filepath.Dir(blob), s.blobs)
	return nil
}

// blobOrphan examines a file of the blobs/ tree for Orphans: a blob that no
// sidecar references is one. Anything that is not sha256/<hex> is left
// alone: it is what a later version keeps beside this one's digests.
func (s *FS) blobOrphan(ctx context.Context, path string) (string, error) {
	hex, ok := s.blobHexOf(path)
	if !ok {
		return "", nil
	}
	n, err := s.BlobReferences(ctx, hex)
	if err != nil || n > 0 {
		return "", err
	}
	return ReasonNoReference, nil
}

// blobHexOf returns the digest a path of the blobs/ tree names, when it is
// one this version writes.
func (s *FS) blobHexOf(path string) (string, bool) {
	rel, err := filepath.Rel(s.blobs, path)
	if err != nil {
		return "", false
	}
	return IsBlobKey("blobs/" + filepath.ToSlash(rel))
}

// removeOrphanBlob removes an orphan blob under its digest's stripe, after
// counting its references again: reconcile paces itself, and a commit in
// another repo may have found the blob and written its reference since the
// report, without touching the blob's own modification time.
func (s *FS) removeOrphanBlob(ctx context.Context, o Orphan) error {
	hex, ok := s.blobHexOf(o.Path)
	if !ok {
		return fmt.Errorf("store: remove orphan: %s is not a blob of this version", o.Path)
	}
	defer s.lockBlob(hex)()
	n, err := s.BlobReferences(ctx, hex)
	if err != nil {
		return fmt.Errorf("store: remove orphan: %w", err)
	}
	if n > 0 {
		return fmt.Errorf("%w: %s is referenced again", ErrOrphanChanged, o.Path)
	}
	return s.removeFile(o, s.blobs)
}
