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
func described(fi os.FileInfo, m *Meta) bool {
	return fi.Mode().IsRegular() && fi.Size() == m.Size && fi.ModTime().Equal(m.FetchedAt)
}

// TempFile creates a file in tmp/ for a download in progress.
func (s *FS) TempFile() (*os.File, error) {
	f, err := os.CreateTemp(s.tmp, "dl-*")
	if err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}
	return f, nil
}

// Commit implements the protocol of spec §4.5: fsync the bytes, write the
// sidecar, rename the object into place. The rename is the commit point.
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
	// The stamp: the object carries fetched_at as its modification time.
	// The value is read back, so that the sidecar records exactly what this
	// filesystem kept, whatever its timestamp precision.
	if err = os.Chtimes(name, m.FetchedAt, m.FetchedAt); err != nil {
		return fmt.Errorf("store: commit %s: %w", id, err)
	}
	if err = tmp.Sync(); err != nil {
		return fmt.Errorf("store: commit %s: %w", id, err)
	}
	fi, err := tmp.Stat()
	if err != nil {
		return fmt.Errorf("store: commit %s: %w", id, err)
	}
	if fi.Size() != m.Size {
		return fmt.Errorf("store: commit %s: the file has %d bytes, the sidecar says %d", id, fi.Size(), m.Size)
	}
	m.V, m.Repo, m.Upstream, m.Key = MetaVersion, id.Repo, id.Upstream, id.Key
	m.FetchedAt = fi.ModTime().UTC()

	object := s.objectPath(id)
	if err = makeRoom(object); err != nil {
		return fmt.Errorf("store: commit %s: %w", id, err)
	}
	if err = s.writeMeta(id, m); err != nil {
		return err
	}
	if err = os.Rename(name, object); err != nil && absent(err) {
		// A concurrent Delete pruned the directory after makeRoom.
		if err = makeRoom(object); err == nil {
			err = os.Rename(name, object)
		}
	}
	if err != nil {
		os.Remove(s.metaPath(id))
		return fmt.Errorf("store: commit %s: %w", id, err)
	}
	return nil
}

// makeRoom creates the parent directory of path and checks that path itself
// is not a directory. A path that is both a file and a directory gives
// ErrConflict.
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

// writeMeta writes the sidecar: temporary file, fsync, rename.
func (s *FS) writeMeta(id ID, m *Meta) error {
	b, err := m.Encode()
	if err != nil {
		return err
	}
	path := s.metaPath(id)
	if err := makeRoom(path); err != nil {
		return fmt.Errorf("store: sidecar of %s: %w", id, err)
	}
	tmp, err := os.CreateTemp(s.tmp, "meta-*")
	if err != nil {
		return fmt.Errorf("store: sidecar of %s: %w", id, err)
	}
	_, err = tmp.Write(b)
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		os.Remove(tmp.Name())
		return fmt.Errorf("store: sidecar of %s: %w", id, err)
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
		return nil, fmt.Errorf("store: sidecar of %s: %w", id, err)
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
	f, err := os.Open(s.objectPath(id))
	if err != nil {
		if absent(err) {
			return nil, nil, ErrNotFound
		}
		return nil, nil, fmt.Errorf("store: open %s: %w", id, err)
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, nil, fmt.Errorf("store: open %s: %w", id, err)
	}
	if !described(fi, m) {
		f.Close()
		return nil, nil, ErrNotFound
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
	if err := s.checkObject(id, m); err != nil {
		return nil, err
	}
	return m, nil
}

// checkObject returns ErrNotFound unless the object of id is described by m.
func (s *FS) checkObject(id ID, m *Meta) error {
	fi, err := os.Stat(s.objectPath(id))
	if err != nil {
		if absent(err) {
			return ErrNotFound
		}
		return fmt.Errorf("store: stat %s: %w", id, err)
	}
	if !described(fi, m) {
		return ErrNotFound
	}
	return nil
}

// PutMeta rewrites the sidecar of a cached object.
func (s *FS) PutMeta(ctx context.Context, id ID, m *Meta) error {
	if err := id.Validate(); err != nil {
		return err
	}
	m.V, m.Repo, m.Upstream, m.Key = MetaVersion, id.Repo, id.Upstream, id.Key
	if err := s.checkObject(id, m); err != nil {
		return err
	}
	return s.writeMeta(id, m)
}

// Delete removes the object, then its sidecar, then the directories that
// became empty.
func (s *FS) Delete(ctx context.Context, id ID) error {
	if err := id.Validate(); err != nil {
		return err
	}
	for _, p := range []struct{ path, root string }{
		{s.objectPath(id), s.objects},
		{s.metaPath(id), s.meta},
	} {
		if fi, err := os.Lstat(p.path); err != nil || fi.IsDir() {
			if err != nil && !absent(err) {
				return fmt.Errorf("store: delete %s: %w", id, err)
			}
			continue
		}
		if err := os.Remove(p.path); err != nil && !absent(err) {
			return fmt.Errorf("store: delete %s: %w", id, err)
		}
		prune(filepath.Dir(p.path), p.root)
	}
	return nil
}

// prune removes dir and its parents while they are empty, up to root.
func prune(dir, root string) {
	for dir != root && strings.HasPrefix(dir, root+string(filepath.Separator)) {
		if os.Remove(dir) != nil {
			return
		}
		dir = filepath.Dir(dir)
	}
}
