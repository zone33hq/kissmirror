package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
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
// meta/<repo>/<upstream>/<key>.json and tmp/ under one data directory.
type FS struct {
	root, objects, meta, tmp string
	lock                     *os.File
	// mu orders the renames into the trees (read side) against the pruning
	// of empty directories (write side), so that a directory cannot vanish
	// between its creation and the rename that fills it. One process owns
	// the data directory, so a lock inside the process is enough.
	mu sync.RWMutex
}

// OpenFS prepares the data directory and takes its lock.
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
	}
	for _, d := range []string{s.root, s.objects, s.meta, s.tmp} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return nil, fmt.Errorf("store: %w", err)
		}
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
	if err := checkFormat(filepath.Join(s.root, formatFile)); err != nil {
		return err
	}
	entries, err := os.ReadDir(s.tmp)
	if err != nil {
		return fmt.Errorf("store: %w", err)
	}
	for _, e := range entries {
		if err := os.RemoveAll(filepath.Join(s.tmp, e.Name())); err != nil {
			return fmt.Errorf("store: %w", err)
		}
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

// checkFormat writes the format file of a new data directory, and checks
// the one of an existing directory.
func checkFormat(path string) error {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return os.WriteFile(path, []byte(fmt.Sprintf("{\"format\": %d}\n", FormatVersion)), 0o644)
	}
	if err != nil {
		return fmt.Errorf("store: %w", err)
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
