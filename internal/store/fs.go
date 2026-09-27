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
	// FormatVersion is the version of the data directory layout. Version 2
	// adds the blobs/sha256/<hex> tree and the blob reference sidecars of
	// OCI spec §6.1. A step-1 binary (version 1) would classify those
	// sidecars as objects with no object and remove them in its reconcile,
	// and it neither walks, counts nor cleans blobs/, so the marker is
	// raised to make it refuse a step-2 directory with its "not supported"
	// message instead of damaging it slowly. A version-1 directory is
	// upgraded at open (see checkFormat).
	//
	// Version 3 adds auth/ and audit/ beside the trees (auth spec §5.5):
	// identities and the audit trail. A step-2 binary would serve such a
	// directory with no authentication at all, so the marker is raised again
	// to make it refuse. A version-2 directory is upgraded at open, like a
	// version-1 one: the store's own layout did not change.
	//
	// Version 4 adds hosted repositories (hosted spec §5.1): the _hosted
	// objects and their sidecars' records, and the records/ tree of tags,
	// dist-tags and tombstones. A format-3 binary would find the _hosted
	// sidecars unreadable and remove them in its reconcile, evict hosted
	// objects in its cleanup, drop the records on a rewrite and widen scoped
	// tokens; the marker is raised so that it refuses the directory instead.
	// A version-3 directory is upgraded at open, like the earlier ones.
	FormatVersion = 4
	// formatStep1, formatStep2 and formatStep3 are the versions of a step-1,
	// a step-2 and an auth-step data directory, whose layouts are subsets of
	// this one's.
	formatStep1 = 1
	formatStep2 = 2
	formatStep3 = 3
	formatFile  = "kissmirror.json"
	lockName    = ".lock"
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
	// records is the records/ tree of hosted spec §5.1 (records.go).
	records string
	lock    *os.File
	// mu orders the renames into the trees (read side) against the pruning
	// of empty directories (write side), so that a directory cannot vanish
	// between its creation and the rename that fills it. One process owns
	// the data directory, so a lock inside the process is enough.
	mu sync.RWMutex
	// blobLocks order what decides whether a blob exists: see lockBlob.
	blobLocks [blobStripes]sync.Mutex
	// fault, set by tests only, makes a step of a hosted commit or delete
	// fail ("sidecar": the sidecar's rename, "remove": a file's removal):
	// permissions cannot, since root ignores them. nil in every FS that
	// OpenFS returns.
	fault func(op, path string) error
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
		records: filepath.Join(root, "records"),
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
	// The five trees keep the 0755 of every directory inside the store;
	// the root above them is what keeps other users out. blobs/ is created
	// here for a data directory of step 1 too, and records/ for every
	// earlier one: the layout only grows.
	for _, d := range []string{s.objects, s.meta, s.tmp, s.blobs, s.records} {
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
// named as TempFile, writeSidecar and PutRecord name theirs, and nothing
// else. A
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
		if !strings.HasPrefix(name, "dl-") && !strings.HasPrefix(name, "meta-") && !strings.HasPrefix(name, recordTempPrefix) {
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
//
// A step-1 directory (format 1) is adopted as it is, because its layout is
// a subset of format 2's (spec §4.1, OCI spec §6.1), and its marker is
// rewritten before anything else is written, so that a step-1 binary
// refuses the directory from then on. A rollback to step 1 therefore needs
// the marker put back to 1 by hand; step 1's reconcile then removes every
// blob reference sidecar after its grace hour, and leaves blobs/ on disk,
// unwalked, uncounted and never cleaned, until a step-2 binary reconciles it.
//
// A step-2 directory (format 2) is adopted the same way (auth spec §5.5):
// format 3 only adds auth/ and audit/, which the auth and audit packages
// create. A rollback to step 2 needs the marker put back to 2 by hand, and
// the operator then knowingly runs without authentication.
//
// A format-3 directory is adopted the same way (hosted spec §5.1): format 4
// only adds the _hosted slot, the records of its sidecars and records/. A
// rollback to format 3 needs the marker put back to 3 by hand, and only
// before anything was published: the older binary deletes hosted sidecars as
// unreadable, evicts hosted objects and ignores the repos scope of tokens.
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
	if doc.Format == formatStep1 || doc.Format == formatStep2 || doc.Format == formatStep3 {
		return s.writeFormat(path)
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
