package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// absent reports whether err means "there is nothing at this path": the
// path does not exist, a parent is a file, or the path is a directory.
func absent(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) || errors.Is(err, syscall.EISDIR)
}

// described reports whether the file is the one the sidecar describes: a
// regular file of the right size that carries the sidecar's stamp.
//
// A blob is checked by its size alone (OCI spec §6.1): one set of bytes has
// many references, each with its own fetched_at, and the file can carry only
// one of them.
func described(fi os.FileInfo, m *Meta) bool {
	if !fi.Mode().IsRegular() || fi.Size() != m.Size {
		return false
	}
	return m.Kind == KindBlob || fi.ModTime().Equal(m.FetchedAt)
}

// undescribed is the error for a file that is there and is not the one its
// sidecar describes. For an object it is ErrNotDescribed, which reconcile
// leaves alone because `index restamp` repairs it. A blob has no stamp to
// repair, so a blob of the wrong size is simply not cached: reconcile then
// removes its references, and the blob with the last of them.
func undescribed(m *Meta) error {
	if m.Kind == KindBlob {
		return ErrNotFound
	}
	return ErrNotDescribed
}

// failed wraps an error of an operation on id. A conflict keeps the bare
// sentinel in front, so that the package prefix appears once.
func failed(op string, id ID, err error) error {
	if errors.Is(err, ErrConflict) {
		return fmt.Errorf("%w: %s", ErrConflict, id)
	}
	return fmt.Errorf("store: %s %s: %w", op, id, err)
}

// TempFile creates a file in tmp/ for a download in progress. It has mode
// 0600 and keeps it once committed, like the sidecars: a cache can hold
// private packages, so only the service's user reads the data directory.
// The data root is created 0750 for the same reason, and OpenFS cleans tmp/
// by this "dl-" prefix, so a temporary file must keep the name it is given.
func (s *FS) TempFile() (*os.File, error) {
	f, err := os.CreateTemp(s.tmp, "dl-*")
	if err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}
	return f, nil
}

// Commit implements the protocol of spec §4.5: fsync the bytes, write the
// sidecar, rename the object into place. The rename is the commit point.
//
// A blob reference (kind blob) follows OCI spec §6.1 instead: its key must be
// blobs/sha256/<m.SHA256>, the bytes go to the shared tree first and the
// reference second (commitBlob).
//
// A hosted object reverses the proxy order (Plan P ruling R24): the object is
// renamed first and the sidecar second (commitHosted).
func (s *FS) Commit(ctx context.Context, id ID, tmp *os.File, m *Meta) (err error) {
	name := tmp.Name()
	defer func() {
		tmp.Close()
		if err != nil {
			os.Remove(name)
		}
	}()
	if err = id.Validate(); err != nil {
		return err
	}
	if m.FetchedAt.IsZero() {
		return fmt.Errorf("store: commit %s: fetched_at is not set", id)
	}
	if m.Kind == KindBlob {
		// Refused before anything is written, as a conflict: the engine then
		// serves the bytes without keeping them, which is right for bytes
		// that cannot be filed under the digest they were verified against.
		if hex, ok := IsBlobKey(id.Key); !ok || hex != m.SHA256 {
			return fmt.Errorf("%w: %s: a blob is stored under blobs/sha256/<its sha256>", ErrConflict, id)
		}
	}
	// The stamp: the object carries fetched_at as its modification time.
	// It is set before the fsync, which then makes it durable, and it is
	// read back, so that the sidecar records exactly what this filesystem
	// kept, whatever its timestamp precision.
	if err = os.Chtimes(name, m.FetchedAt, m.FetchedAt); err != nil {
		return failed("commit", id, err)
	}
	if err = tmp.Sync(); err != nil {
		return failed("commit", id, err)
	}
	fi, err := tmp.Stat()
	if err != nil {
		return failed("commit", id, err)
	}
	if fi.Size() != m.Size {
		return fmt.Errorf("store: commit %s: the file has %d bytes, the sidecar says %d", id, fi.Size(), m.Size)
	}
	if id.Hosted() {
		if fi, err = s.ownStamp(id, tmp, fi); err != nil {
			return failed("commit", id, err)
		}
	}
	m.V, m.Repo, m.Upstream, m.Key = MetaVersion, id.Repo, id.Upstream, id.Key
	m.FetchedAt = fi.ModTime().UTC()
	// The sidecar is validated before anything is created on disk.
	sidecar, err := m.Encode()
	if err != nil {
		return err
	}
	if m.Kind == KindBlob {
		return s.commitBlob(id, name, m, sidecar)
	}

	object, meta := s.objectPath(id), s.metaPath(id)
	// A failed commit leaves no directory behind. An empty directory is not
	// harmless: it turns a path into a directory, and a valid key of that
	// name would then be refused as a conflict (spec §4.3).
	defer func() {
		if err != nil {
			s.prune(filepath.Dir(object), s.objects)
			s.prune(filepath.Dir(meta), s.meta)
		}
	}()
	// A conflict in the objects tree is refused before the sidecar is written.
	if err = s.room(object); err != nil {
		return failed("commit", id, err)
	}
	if id.Hosted() {
		return s.commitHosted(id, name, object, sidecar)
	}
	if err = s.writeSidecar(id, sidecar); err != nil {
		return err
	}
	if err = s.renameInto(name, object); err != nil {
		os.Remove(meta)
		return failed("commit", id, err)
	}
	return nil
}

// commitHosted is the end of a hosted object's commit (Plan P ruling R24):
// the object is renamed into place first, the sidecar second, the reverse
// of a proxy fill's order. A crash in between then leaves an object without
// a sidecar, which reconcile removes after the grace as an upload that was
// never answered (hosted spec §11), where the proxy order would leave a
// sidecar without its object, which reconcile must report as data loss. In an
// overwrite the same crash leaves the new bytes under the old sidecar: they
// do not carry its stamp (ownStamp sees to it), so they are not served, and
// never under the old sha256.
//
// A hosted object is an original (hosted spec §2): nothing can fetch it
// again, so each rename is made durable, with the directories it created,
// before the next step. The object's is durable before the sidecar is
// written, so that no power cut can keep the sidecar and lose the object.
func (s *FS) commitHosted(id ID, name, object string, sidecar []byte) (err error) {
	_, serr := os.Lstat(object)
	replaced := serr == nil
	if err = s.renameInto(name, object); err != nil {
		return failed("commit", id, err)
	}
	if err = s.syncDirs(filepath.Dir(object), s.objects); err != nil {
		return failed("commit", id, err)
	}
	if err = s.writeSidecar(id, sidecar); err != nil {
		// A first publish goes back to nothing. The bytes of an overwrite
		// have already replaced the old ones: they stay, undescribed and
		// not served, until the client's retry replaces them (Plan P
		// ruling R25) or reconcile's report names them.
		if !replaced {
			os.Remove(object)
		}
		return err
	}
	if err = s.syncDirs(filepath.Dir(s.metaPath(id)), s.meta); err != nil {
		return failed("commit", id, err)
	}
	return nil
}

// ownStamp makes sure that a hosted object about to replace another does not
// carry the stamp of the sidecar it replaces (Plan P ruling R24): the new
// bytes are renamed before the new sidecar, and between the two only a stamp
// of their own keeps the old sidecar from describing them. Two uploads of one
// size within the timestamp precision of the filesystem would share it, so
// the new file's time is moved one second on, and made durable again. It
// returns the file's information as it now is.
func (s *FS) ownStamp(id ID, tmp *os.File, fi os.FileInfo) (os.FileInfo, error) {
	old, err := s.readMeta(id)
	if err != nil || old.Size != fi.Size() || !old.FetchedAt.Equal(fi.ModTime().UTC()) {
		return fi, nil
	}
	t := fi.ModTime().Add(time.Second)
	if err := os.Chtimes(tmp.Name(), t, t); err != nil {
		return nil, err
	}
	if err := tmp.Sync(); err != nil {
		return nil, err
	}
	return tmp.Stat()
}

// makeRoom creates the parent directory of path and checks that path itself
// is not a directory. A path that is both a file and a directory gives
// ErrConflict. The caller holds the read side of s.mu: creating directories
// while prune removes their parents fails in ways that depend on the system.
func makeRoom(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		if errors.Is(err, syscall.ENOTDIR) || errors.Is(err, fs.ErrExist) {
			return ErrConflict
		}
		return err
	}
	if fi, err := os.Lstat(path); err == nil && fi.IsDir() {
		return ErrConflict
	}
	return nil
}

// room is makeRoom under the read side of s.mu.
func (s *FS) room(path string) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return makeRoom(path)
}

// renameInto moves a finished temporary file to its place in a tree. It
// holds the read side of s.mu from the creation of the directory to the
// rename, so that prune, the write side, cannot remove the directory in
// between. Once the rename is done the directory is not empty, and prune
// leaves it alone.
func (s *FS) renameInto(from, to string) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if err := makeRoom(to); err != nil {
		return err
	}
	return os.Rename(from, to)
}

// writeSidecar writes an encoded sidecar: temporary file, fsync, rename.
func (s *FS) writeSidecar(id ID, sidecar []byte) error {
	tmp, err := os.CreateTemp(s.tmp, "meta-*")
	if err != nil {
		return failed("sidecar of", id, err)
	}
	_, err = tmp.Write(sidecar)
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil && s.fault != nil {
		err = s.fault("sidecar", s.metaPath(id))
	}
	if err == nil {
		err = s.renameInto(tmp.Name(), s.metaPath(id))
	}
	if err != nil {
		os.Remove(tmp.Name())
		return failed("sidecar of", id, err)
	}
	return nil
}

// readMeta returns the sidecar of id, ErrNotFound when it is missing, or
// ErrUnreadable (an ErrNotFound) when it cannot be decoded or names another
// object.
func (s *FS) readMeta(id ID) (*Meta, error) {
	b, err := os.ReadFile(s.metaPath(id))
	if err != nil {
		if absent(err) {
			return nil, ErrNotFound
		}
		return nil, failed("sidecar of", id, err)
	}
	m, err := DecodeMeta(b)
	if err != nil || m.ID() != id {
		return nil, ErrUnreadable
	}
	return m, nil
}

// Open returns the object and its sidecar. The checks are made on the open
// file, so that they hold for the bytes that are served.
func (s *FS) Open(ctx context.Context, id ID) (Object, *Meta, error) {
	if err := id.Validate(); err != nil {
		return nil, nil, err
	}
	m, err := s.readMeta(id)
	if err != nil {
		return nil, nil, err
	}
	f, err := os.Open(s.DataPath(m))
	if err != nil {
		if absent(err) {
			return nil, nil, ErrNotFound
		}
		return nil, nil, failed("open", id, err)
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, nil, failed("open", id, err)
	}
	if !described(fi, m) {
		f.Close()
		return nil, nil, undescribed(m)
	}
	return f, m, nil
}

// Stat returns the sidecar of a cached object.
func (s *FS) Stat(ctx context.Context, id ID) (*Meta, error) {
	if err := id.Validate(); err != nil {
		return nil, err
	}
	m, err := s.readMeta(id)
	if err != nil {
		return nil, err
	}
	if err := s.checkObject(m); err != nil {
		if errors.Is(err, ErrNotDescribed) {
			// The sidecar is still the truth about what was stored: an
			// overwrite of a hosted object replaces such a pair and audits
			// the sha256 it describes (Plan P ruling R25).
			return m, err
		}
		return nil, err
	}
	return m, nil
}

// Sidecar returns the sidecar of id whether its object is there or not,
// ErrNotFound when there is none, or ErrUnreadable when it is there but
// cannot be decoded or names another object. It is what a hosted upload
// reads to tell a lost original from a free key (review I4): Stat answers
// ErrNotFound for both. Stat answers ErrUnreadable too, whatever the object
// (Plan P re-review N1).
func (s *FS) Sidecar(ctx context.Context, id ID) (*Meta, error) {
	if err := id.Validate(); err != nil {
		return nil, err
	}
	return s.readMeta(id)
}

// HasObject reports whether a file is at the object path of id, whatever its
// sidecar says or whether there is one: the look that decides that a hosted
// original's bytes are gone before what is left of it is removed (Plan P
// re-review N2). Stat cannot decide it, since it answers ErrNotFound for a
// sidecar it cannot read over bytes that are there. A directory at the path
// is not the object's bytes.
//
// A blob reference's bytes are in the shared tree, not at its object path
// (Plan S ruling S3): a hosted OCI layer, whose sidecar is a blob reference,
// is there when blobs/sha256/<hex> is a regular file of the size its
// sidecar records, the check every read of a blob makes (OCI spec §6.1); a
// file of another size is not its bytes, and reconcile reports it lost. A
// sidecar that cannot be read over a blob key says nothing of where its
// bytes are, so either place counts, which keeps them. Nor does a sidecar
// that is gone: a layer whose reference was lost (a partial restore of
// meta/, a damaged directory) while a stored manifest still names it has
// its bytes in the shared tree, and reconcile must not finish a delete
// that never happened and remove them (Plan S ruling S105, re-review 1
// I-new-1). So either place counts there too; a raw repo's file whose key
// looks like a blob's is still found at its object path.
func (s *FS) HasObject(ctx context.Context, id ID) (bool, error) {
	if err := id.Validate(); err != nil {
		return false, err
	}
	paths, size, err := s.bytesPaths(id)
	if err != nil {
		return false, err
	}
	for _, p := range paths {
		fi, err := os.Lstat(p)
		switch {
		case err == nil && size >= 0 && (!fi.Mode().IsRegular() || fi.Size() != size):
		case err == nil && !fi.IsDir():
			return true, nil
		case err != nil && !absent(err):
			return false, failed("stat", id, err)
		}
	}
	return false, nil
}

// bytesPaths are where HasObject and HashObject look for the bytes of id: its
// object path, or for a blob reference the blob's path in the shared tree
// (Plan S ruling S3). size is the size a blob reference's sidecar records,
// which its bytes must have, and -1 when any file counts.
func (s *FS) bytesPaths(id ID) (paths []string, size int64, err error) {
	digest, blob := IsBlobKey(id.Key)
	if !blob {
		return []string{s.objectPath(id)}, -1, nil
	}
	m, err := s.readMeta(id)
	switch {
	case err == nil && m.Kind == KindBlob:
		return []string{s.BlobPath(m.SHA256)}, m.Size, nil
	case errors.Is(err, ErrUnreadable), errors.Is(err, ErrNotFound):
		// ErrUnreadable wraps ErrNotFound: both keep the bytes wherever
		// they are (Plan S ruling S105).
		return []string{s.objectPath(id), s.BlobPath(digest)}, -1, nil
	case err == nil:
		return []string{s.objectPath(id)}, -1, nil
	}
	return nil, 0, err
}

// HashObject returns the sha256 and the modification time of the file at
// the object path of id, whatever its sidecar says or whether there is one,
// ErrNotFound when there is none. It is what reconcile hashes a hosted
// object without a sidecar and without a row by, to tell the bytes of a
// delete a crash cut short, which its tombstone names, from an original
// (Plan P final review I1). The time is the open file's, read before the
// bytes. A blob reference's bytes are read where HasObject looks for them
// (Plan S ruling S3).
func (s *FS) HashObject(ctx context.Context, id ID) (string, time.Time, error) {
	if err := id.Validate(); err != nil {
		return "", time.Time{}, err
	}
	paths, size, err := s.bytesPaths(id)
	if err != nil {
		return "", time.Time{}, err
	}
	for _, p := range paths {
		sum, mod, err := hashFile(p, size)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return "", time.Time{}, failed("read", id, err)
		}
		return sum, mod, nil
	}
	return "", time.Time{}, ErrNotFound
}

// hashFile hashes the regular file at path, ErrNotFound when there is none,
// or when size is not -1 and the file does not have it.
func hashFile(path string, size int64) (string, time.Time, error) {
	f, err := os.Open(path)
	if err != nil {
		if absent(err) {
			return "", time.Time{}, ErrNotFound
		}
		return "", time.Time{}, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return "", time.Time{}, err
	}
	if !fi.Mode().IsRegular() || size >= 0 && fi.Size() != size {
		return "", time.Time{}, ErrNotFound
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", time.Time{}, err
	}
	return hex.EncodeToString(h.Sum(nil)), fi.ModTime(), nil
}

// checkObject returns nil when the object m names is described by m. It
// tells the two halves of "not cached" apart: ErrNotFound when the file is
// not there at all, ErrNotDescribed when it is there but does not carry the
// sidecar's size and modification time. ErrNotDescribed wraps ErrNotFound, so
// every caller that only asks "is this cached?" is unaffected; the one that
// must not delete such a pair is reconcile. A blob is never "undescribed":
// see undescribed.
func (s *FS) checkObject(m *Meta) error {
	fi, err := os.Stat(s.DataPath(m))
	if err != nil {
		if absent(err) {
			return ErrNotFound
		}
		return failed("stat", m.ID(), err)
	}
	if !described(fi, m) {
		return undescribed(m)
	}
	return nil
}

// PutMeta rewrites the sidecar of a cached object.
func (s *FS) PutMeta(ctx context.Context, id ID, m *Meta) error {
	if err := id.Validate(); err != nil {
		return err
	}
	m.V, m.Repo, m.Upstream, m.Key = MetaVersion, id.Repo, id.Upstream, id.Key
	sidecar, err := m.Encode()
	if err != nil {
		return err
	}
	// A hosted object that does not carry its sidecar's stamp still gets its
	// record rewritten, a hold or a release (Plan P re-review N4): the stamp
	// written is the one the sidecar had, so the pair stays undescribed.
	if err := s.checkObject(m); err != nil && !(id.Hosted() && errors.Is(err, ErrNotDescribed)) {
		return err
	}
	if err := s.writeSidecar(id, sidecar); err != nil {
		return err
	}
	// A hosted sidecar's record changes by a yank, a deprecation or a
	// hold, each audited as done: it is made durable like the commit.
	if id.Hosted() {
		if err := s.syncDirs(filepath.Dir(s.metaPath(id)), s.meta); err != nil {
			return failed("sidecar of", id, err)
		}
	}
	return nil
}

// Delete removes the object, then its sidecar, then the directories that
// became empty; a hosted object's sidecar goes first.
//
// For a blob key it then removes the blob when that sidecar was its last
// reference (OCI spec §6.4), under the digest's stripe, so that no commit in
// another repo can find the blob present and reference it in between. The
// object path is tried for such a key too: a raw repo may hold a file whose
// path looks like a blob key, and it lives in objects/.
func (s *FS) Delete(ctx context.Context, id ID) error {
	if err := id.Validate(); err != nil {
		return err
	}
	hex, blob := IsBlobKey(id.Key)
	if blob {
		defer s.lockBlob(hex)()
	}
	files := []struct{ path, root string }{
		{s.objectPath(id), s.objects},
		{s.metaPath(id), s.meta},
	}
	// A hosted object loses its sidecar first (Plan P ruling R24, the
	// commit's order reversed): a crash in between leaves an object without
	// a sidecar, which reconcile removes after the grace, and never a
	// sidecar without its object, which it would report as data loss.
	if id.Hosted() {
		files[0], files[1] = files[1], files[0]
	}
	for _, p := range files {
		if fi, err := os.Lstat(p.path); err != nil || fi.IsDir() {
			if err != nil && !absent(err) {
				return failed("delete", id, err)
			}
			continue
		}
		if s.fault != nil {
			if err := s.fault("remove", p.path); err != nil {
				return failed("delete", id, err)
			}
		}
		if err := os.Remove(p.path); err != nil && !absent(err) {
			return failed("delete", id, err)
		}
		s.prune(filepath.Dir(p.path), p.root)
	}
	if blob {
		if err := s.dropUnreferenced(ctx, hex); err != nil {
			return failed("delete", id, err)
		}
	}
	return nil
}

// prune removes dir and its parents while they are empty, up to root. It
// holds the write side of s.mu: see renameInto.
func (s *FS) prune(dir, root string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for dir != root && strings.HasPrefix(dir, root+string(filepath.Separator)) {
		// Rmdir, not os.Remove: dir can be a regular file when a commit was
		// refused as a conflict, and that file is somebody's object.
		if syscall.Rmdir(dir) != nil {
			return
		}
		dir = filepath.Dir(dir)
	}
}
