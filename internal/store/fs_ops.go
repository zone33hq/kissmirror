package store

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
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
	if err = s.writeSidecar(id, sidecar); err != nil {
		return err
	}
	if err = s.renameInto(name, object); err != nil {
		os.Remove(meta)
		return failed("commit", id, err)
	}
	return nil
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
	if err == nil {
		err = s.renameInto(tmp.Name(), s.metaPath(id))
	}
	if err != nil {
		os.Remove(tmp.Name())
		return failed("sidecar of", id, err)
	}
	return nil
}

// readMeta returns the sidecar of id, or ErrNotFound when it is missing,
// unreadable or names another object.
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
		return nil, ErrNotFound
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
		return nil, err
	}
	return m, nil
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
	if err := s.checkObject(m); err != nil {
		return err
	}
	return s.writeSidecar(id, sidecar)
}

// Delete removes the object, then its sidecar, then the directories that
// became empty.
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
	for _, p := range []struct{ path, root string }{
		{s.objectPath(id), s.objects},
		{s.metaPath(id), s.meta},
	} {
		if fi, err := os.Lstat(p.path); err != nil || fi.IsDir() {
			if err != nil && !absent(err) {
				return failed("delete", id, err)
			}
			continue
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
