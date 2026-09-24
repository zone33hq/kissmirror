package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

const (
	// FormatVersion is the version of the data directory layout.
	FormatVersion = 1
	formatFile    = "kissmirror.json"
	lockName      = ".lock"
)

// FSOptions tunes OpenFS.
type FSOptions struct {
	// AllowCaseInsensitive accepts a case-insensitive filesystem. It is
	// for development on macOS only.
	AllowCaseInsensitive bool
}

// FS is the filesystem backend (spec §4): objects/<repo>/<upstream>/<key>,
// meta/<repo>/<upstream>/<key>.json and tmp/ under one data directory, plus
// the blobs/sha256/<hex> tree of OCI spec §6.1.
type FS struct {
	root, objects, meta, tmp, blobs string
	lock                            *os.File
	// mu orders the renames into the trees (read side) against the pruning
	// of empty directories (write side), so that a directory cannot vanish
	// between its creation and the rename that fills it. One process owns
	// the data directory, so a lock inside the process is enough.
	mu sync.RWMutex
	// blobLocks order what decides whether a blob exists: see lockBlob.
	blobLocks [blobStripes]sync.Mutex
}

// OpenFS prepares the data directory and takes its lock. Nothing but the
// root itself is created before the format check has said that this
// directory is ours: `--data /` must not turn the root of the filesystem
// into a cache.
func OpenFS(dir string, opts FSOptions) (*FS, error) {
	root, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}
	s := &FS{
		root:    root,
		objects: filepath.Join(root, "objects"),
		meta:    filepath.Join(root, "meta"),
		tmp:     filepath.Join(root, "tmp"),
		blobs:   filepath.Join(root, "blobs"),
	}
	// 0750 applies to a directory this call creates; an existing one keeps
	// the mode its owner chose, so MkdirAll and never a chmod.
	if err := os.MkdirAll(root, 0o750); err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}
	// The lock comes before anything that writes, so that a second process
	// never empties the tmp/ of the first.
	if s.lock, err = lockFile(filepath.Join(root, lockName)); err != nil {
		return nil, err
	}
	if err := s.prepare(opts); err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

func (s *FS) prepare(opts FSOptions) error {
	if err := s.checkFormat(); err != nil {
		return err
	}
	// The four trees keep the 0755 of every directory inside the store;
	// the root above them is what keeps other users out. blobs/ is created
	// here for a data directory of step 1 too: the layout only grows.
	for _, d := range []string{s.objects, s.meta, s.tmp, s.blobs} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return fmt.Errorf("store: %w", err)
		}
	}
	if err := s.cleanTmp(); err != nil {
		return err
	}
	insensitive, err := caseInsensitive(s.tmp)
	if err != nil {
		return fmt.Errorf("store: %w", err)
	}
	if insensitive && !opts.AllowCaseInsensitive {
		return errors.New("store: the data directory is on a case-insensitive filesystem; use a case-sensitive one (--allow-case-insensitive-fs is for development only)")
	}
	return nil
}

// cleanTmp removes the temporary files of an interrupted run: regular files
// named as TempFile and writeSidecar name theirs, and nothing else. A
// symlinked tmp/ is refused rather than followed, and RemoveAll is never
// used: whatever else lives here belongs to somebody.
func (s *FS) cleanTmp() error {
	fi, err := os.Lstat(s.tmp)
	if err != nil {
		return fmt.Errorf("store: %w", err)
	}
	if !fi.IsDir() {
		return fmt.Errorf("store: %s is not a directory", s.tmp)
	}
	entries, err := os.ReadDir(s.tmp)
	if err != nil {
		return fmt.Errorf("store: %w", err)
	}
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, "dl-") && !strings.HasPrefix(name, "meta-") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			if absent(err) {
				continue
			}
			return fmt.Errorf("store: %w", err)
		}
		if !info.Mode().IsRegular() {
			continue
		}
		if err := os.Remove(filepath.Join(s.tmp, name)); err != nil && !absent(err) {
			return fmt.Errorf("store: %w", err)
		}
	}
	return nil
}

// checkFormat checks the format file of an existing data directory, and
// writes one for a new directory. A directory without a format file is
// adopted only when it holds nothing but the lock and the lost+found of a
// freshly formatted volume: anything else is somebody's data.
func (s *FS) checkFormat() error {
	path := filepath.Join(s.root, formatFile)
	b, err := os.ReadFile(path)
	switch {
	case err != nil && !errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("store: %w", err)
	// An empty file is a write that never finished; it is not a format.
	case err != nil || len(bytes.TrimSpace(b)) == 0:
		if err := s.checkEmpty(); err != nil {
			return err
		}
		return s.writeFormat(path)
	}
	var doc struct {
		Format int `json:"format"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		return fmt.Errorf("store: %s: %w", path, err)
	}
	if doc.Format != FormatVersion {
		return fmt.Errorf("store: %s: data directory format %d is not supported by this version (want %d)", path, doc.Format, FormatVersion)
	}
	return nil
}

// checkEmpty reports whether the root can be adopted as a new data
// directory: the lock this process just took, the lost+found of a fresh
// volume and the empty format file are all it may hold.
func (s *FS) checkEmpty() error {
	entries, err := os.ReadDir(s.root)
	if err != nil {
		return fmt.Errorf("store: %w", err)
	}
	for _, e := range entries {
		switch e.Name() {
		case lockName, "lost+found", formatFile:
		default:
			return fmt.Errorf("store: %s is not empty and not a KissMirror data directory (it holds %q)", s.root, e.Name())
		}
	}
	return nil
}

// writeFormat writes the format file through a temporary file in the root
// and a rename, so that a reader never sees half of it.
func (s *FS) writeFormat(path string) error {
	tmp, err := os.CreateTemp(s.root, "format-*")
	if err != nil {
		return fmt.Errorf("store: %w", err)
	}
	_, err = fmt.Fprintf(tmp, "{\"format\": %d}\n", FormatVersion)
	if err == nil {
		err = tmp.Chmod(0o644)
	}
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
		return fmt.Errorf("store: %w", err)
	}
	return nil
}

// caseInsensitive reports whether dir is on a case-insensitive filesystem.
func caseInsensitive(dir string) (bool, error) {
	probe := filepath.Join(dir, ".CaseProbe")
	if err := os.WriteFile(probe, nil, 0o600); err != nil {
		return false, err
	}
	defer os.Remove(probe)
	_, err := os.Lstat(filepath.Join(dir, ".caseprobe"))
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	}
	return false, err
}

// Root returns the absolute data directory.
func (s *FS) Root() string { return s.root }

// MetaRoot and ObjectRoot are the two trees of spec §4.1, and ObjectPath is
// where the object of an id lives. The offline `index verify` and `index
// restamp` commands need them: the fault they repair — an object whose
// modification time is no longer its sidecar's fetched_at, after a restore
// by a backup tool that rounds timestamps — is invisible to Walk, which
// skips such a pair, and Orphans only counts it in its Notices, because
// neither file is garbage. Nothing else walks the trees by hand.
func (s *FS) MetaRoot() string   { return s.meta }
func (s *FS) ObjectRoot() string { return s.objects }

func (s *FS) ObjectPath(id ID) string { return s.objectPath(id) }

// Close releases the lock.
func (s *FS) Close() error {
	if s.lock == nil {
		return nil
	}
	err := s.lock.Close()
	s.lock = nil
	return err
}

func (s *FS) objectPath(id ID) string {
	return filepath.Join(s.objects, id.Repo, id.Upstream, filepath.FromSlash(id.Key))
}

func (s *FS) metaPath(id ID) string {
	return filepath.Join(s.meta, id.Repo, id.Upstream, filepath.FromSlash(id.Key)) + ".json"
}
