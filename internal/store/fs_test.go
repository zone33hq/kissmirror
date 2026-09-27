package store

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// newFS opens a store in a fresh directory. macOS is case-insensitive by
// default, so every test allows it.
func newFS(t *testing.T) *FS {
	t.Helper()
	s, err := OpenFS(t.TempDir(), FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestOpenFSCreatesTheLayout(t *testing.T) {
	s := newFS(t)
	for _, name := range []string{"objects", "meta", "tmp", "blobs", "records"} {
		fi, err := os.Stat(filepath.Join(s.Root(), name))
		if err != nil || !fi.IsDir() {
			t.Errorf("%s: %v", name, err)
		}
	}
	b, err := os.ReadFile(filepath.Join(s.Root(), "kissmirror.json"))
	if err != nil || string(b) != "{\"format\": 4}\n" {
		t.Fatalf("format file: %q, %v", b, err)
	}
	if _, err := os.Stat(filepath.Join(s.Root(), ".lock")); err != nil {
		t.Error(err)
	}
}

func TestOpenFSRejectsAnotherFormat(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "kissmirror.json"), []byte(`{"format": 5}`), 0o644)
	_, err := OpenFS(dir, FSOptions{AllowCaseInsensitive: true})
	if err == nil || !strings.Contains(err.Error(), "data directory format 5 is not supported by this version (want 4)") {
		t.Fatalf("got %v, want the newer-format refusal", err)
	}
	// The refused marker is left as it was.
	if b, _ := os.ReadFile(filepath.Join(dir, "kissmirror.json")); string(b) != `{"format": 5}` {
		t.Fatalf("the refused marker was rewritten: %q", b)
	}
	// The failed open must have released the lock.
	os.WriteFile(filepath.Join(dir, "kissmirror.json"), []byte(`{"format": 4}`), 0o644)
	s, err := OpenFS(dir, FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
}

// A step-2 data directory (format 2) is adopted and its marker rewritten to
// the current format at open (auth spec §5.5), so that a step-2 binary started on it
// afterwards refuses it rather than serving a directory that holds
// identities with no authentication at all. The objects and blobs it holds
// are kept.
func TestOpenFSUpgradesAFormatTwoDirectory(t *testing.T) {
	dir := t.TempDir()
	must(t, os.WriteFile(filepath.Join(dir, "kissmirror.json"), []byte(`{"format": 2}`), 0o644))
	kept := filepath.Join(dir, "blobs", "sha256", "ab", "abcd")
	must(t, os.MkdirAll(filepath.Dir(kept), 0o755))
	must(t, os.WriteFile(kept, []byte("layer"), 0o644))
	s, err := OpenFS(dir, FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	b, err := os.ReadFile(filepath.Join(dir, "kissmirror.json"))
	if err != nil || string(b) != "{\"format\": 4}\n" {
		t.Fatalf("format file: %q, %v", b, err)
	}
	if b, err := os.ReadFile(kept); err != nil || string(b) != "layer" {
		t.Fatalf("a step-2 blob was touched: %q, %v", b, err)
	}
	s, err = OpenFS(dir, FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
}

// A step-1 data directory (format 1) is adopted and its marker rewritten
// to the current format at open (OCI spec §6.1), so that a step-1 binary started on it
// afterwards refuses it rather than reconciling the blob references away.
// The objects it holds are kept.
func TestOpenFSUpgradesAFormatOneDirectory(t *testing.T) {
	dir := t.TempDir()
	must(t, os.WriteFile(filepath.Join(dir, "kissmirror.json"), []byte(`{"format": 1}`), 0o644))
	kept := filepath.Join(dir, "objects", "pypi", "pypi.org", "files", "a", "a-1.whl")
	must(t, os.MkdirAll(filepath.Dir(kept), 0o755))
	must(t, os.WriteFile(kept, []byte("wheel"), 0o644))
	s, err := OpenFS(dir, FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	b, err := os.ReadFile(filepath.Join(dir, "kissmirror.json"))
	if err != nil || string(b) != "{\"format\": 4}\n" {
		t.Fatalf("format file: %q, %v", b, err)
	}
	if b, err := os.ReadFile(kept); err != nil || string(b) != "wheel" {
		t.Fatalf("a step-1 object was touched: %q, %v", b, err)
	}
	// And the upgraded directory opens again as it is.
	s, err = OpenFS(dir, FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
}

// An auth-step data directory (format 3) is adopted and its marker rewritten
// to 4 at open (hosted spec §5.1), so that a format-3 binary started on it
// afterwards refuses it rather than deleting hosted sidecars as unreadable.
// What it holds is kept, and records/ is created beside it.
func TestOpenFSUpgradesAFormatThreeDirectory(t *testing.T) {
	dir := t.TempDir()
	must(t, os.WriteFile(filepath.Join(dir, "kissmirror.json"), []byte(`{"format": 3}`), 0o644))
	kept := filepath.Join(dir, "objects", "raw", "files", "a.txt")
	must(t, os.MkdirAll(filepath.Dir(kept), 0o755))
	must(t, os.WriteFile(kept, []byte("file"), 0o644))
	for _, d := range []string{"auth", "audit"} {
		must(t, os.MkdirAll(filepath.Join(dir, d), 0o700))
	}
	s, err := OpenFS(dir, FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	b, err := os.ReadFile(filepath.Join(dir, "kissmirror.json"))
	if err != nil || string(b) != "{\"format\": 4}\n" {
		t.Fatalf("format file: %q, %v", b, err)
	}
	if b, err := os.ReadFile(kept); err != nil || string(b) != "file" {
		t.Fatalf("a format-3 object was touched: %q, %v", b, err)
	}
	if fi, err := os.Stat(filepath.Join(dir, "records")); err != nil || !fi.IsDir() {
		t.Fatalf("records/: %v", err)
	}
	s, err = OpenFS(dir, FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
}

func TestOpenFSLocksTheDirectory(t *testing.T) {
	dir := t.TempDir()
	first, err := OpenFS(dir, FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := OpenFS(dir, FSOptions{AllowCaseInsensitive: true}); !errors.Is(err, ErrLocked) {
		t.Fatalf("second open: %v, want ErrLocked", err)
	}
	first.Close()
	second, err := OpenFS(dir, FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatalf("open after close: %v", err)
	}
	second.Close()
}

func TestOpenFSEmptiesTmp(t *testing.T) {
	dir := t.TempDir()
	s, err := OpenFS(dir, FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	leftover := filepath.Join(dir, "tmp", "dl-123")
	os.WriteFile(leftover, []byte("half a download"), 0o644)
	s.Close()
	s, err = OpenFS(dir, FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := os.Stat(leftover); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("leftover still there: %v", err)
	}
}

// A directory that holds somebody else's files is not adopted: `--data /`
// used to create objects/ there and empty whatever tmp/ it found.
func TestOpenFSRefusesAForeignDirectory(t *testing.T) {
	dir := t.TempDir()
	must(t, os.Mkdir(filepath.Join(dir, "tmp"), 0o755))
	must(t, os.WriteFile(filepath.Join(dir, "tmp", "somebody-elses-file"), []byte("precious"), 0o644))
	_, err := OpenFS(dir, FSOptions{AllowCaseInsensitive: true})
	if err == nil || !strings.Contains(err.Error(), "not empty and not a KissMirror data directory") {
		t.Fatalf("got %v", err)
	}
	for _, name := range []string{"objects", "meta", formatFile} {
		if _, statErr := os.Stat(filepath.Join(dir, name)); !errors.Is(statErr, os.ErrNotExist) {
			t.Errorf("%s was created in a foreign directory: %v", name, statErr)
		}
	}
	if b, readErr := os.ReadFile(filepath.Join(dir, "tmp", "somebody-elses-file")); readErr != nil || string(b) != "precious" {
		t.Fatalf("a foreign file was touched: %q, %v", b, readErr)
	}
}

// A freshly formatted volume holds lost+found and nothing else.
func TestOpenFSAcceptsAFreshVolume(t *testing.T) {
	dir := t.TempDir()
	must(t, os.Mkdir(filepath.Join(dir, "lost+found"), 0o700))
	s, err := OpenFS(dir, FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	if _, err := os.Stat(filepath.Join(dir, formatFile)); err != nil {
		t.Errorf("the format file was not written: %v", err)
	}
}

// An empty format file is a write that never finished: it is rewritten,
// and the directory is still checked as a new one.
func TestOpenFSTreatsAnEmptyFormatFileAsMissing(t *testing.T) {
	dir := t.TempDir()
	must(t, os.WriteFile(filepath.Join(dir, formatFile), nil, 0o644))
	s, err := OpenFS(dir, FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	b, err := os.ReadFile(filepath.Join(dir, formatFile))
	if err != nil || string(b) != "{\"format\": 4}\n" {
		t.Fatalf("format file: %q, %v", b, err)
	}
}

// Only what the store itself leaves in tmp/ is cleaned, and only files.
func TestOpenFSCleansOnlyItsOwnTemporaries(t *testing.T) {
	dir := t.TempDir()
	s, err := OpenFS(dir, FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	tmp := filepath.Join(dir, "tmp")
	gone := []string{"dl-123", "meta-456", "rec-789"}
	kept := []string{"somebody-elses-file", ".hidden"}
	for _, name := range append(append([]string{}, gone...), kept...) {
		must(t, os.WriteFile(filepath.Join(tmp, name), []byte("x"), 0o600))
	}
	must(t, os.Mkdir(filepath.Join(tmp, "dl-directory"), 0o700))
	must(t, os.WriteFile(filepath.Join(tmp, "dl-directory", "inside"), []byte("x"), 0o600))
	s.Close()

	s, err = OpenFS(dir, FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, name := range gone {
		if _, err := os.Stat(filepath.Join(tmp, name)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s survived: %v", name, err)
		}
	}
	for _, name := range append(kept, "dl-directory/inside") {
		if _, err := os.Stat(filepath.Join(tmp, filepath.FromSlash(name))); err != nil {
			t.Errorf("%s was removed: %v", name, err)
		}
	}
}

// A symlinked tmp/ would let a crafted data directory point the cleaning at
// somebody else's files.
func TestOpenFSRefusesASymlinkedTmp(t *testing.T) {
	dir := t.TempDir()
	s, err := OpenFS(dir, FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	target := t.TempDir()
	precious := filepath.Join(target, "dl-precious")
	must(t, os.WriteFile(precious, []byte("x"), 0o600))
	must(t, os.Remove(filepath.Join(dir, "tmp")))
	must(t, os.Symlink(target, filepath.Join(dir, "tmp")))

	if _, err := OpenFS(dir, FSOptions{AllowCaseInsensitive: true}); err == nil {
		t.Fatal("want an error")
	}
	if _, err := os.Stat(precious); err != nil {
		t.Fatalf("the target of the symlink was emptied: %v", err)
	}
	// The failed open released the lock.
	must(t, os.Remove(filepath.Join(dir, "tmp")))
	s, err = OpenFS(dir, FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
}

// The root is created without access for anybody else; an existing
// directory keeps the mode its owner chose.
func TestOpenFSCreatesTheRootPrivately(t *testing.T) {
	parent := t.TempDir()
	fresh := filepath.Join(parent, "data")
	s, err := OpenFS(fresh, FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	fi, err := os.Stat(fresh)
	if err != nil || fi.Mode().Perm()&0o007 != 0 {
		t.Fatalf("mode %v, %v", fi.Mode().Perm(), err)
	}
	existing := filepath.Join(parent, "existing")
	must(t, os.Mkdir(existing, 0o755))
	s, err = OpenFS(existing, FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	fi, err = os.Stat(existing)
	if err != nil || fi.Mode().Perm() != 0o755 {
		t.Fatalf("an existing directory was chmodded: %v, %v", fi.Mode().Perm(), err)
	}
}

func TestCaseProbe(t *testing.T) {
	dir := t.TempDir()
	insensitive, err := caseInsensitive(dir)
	if err != nil {
		t.Fatal(err)
	}
	s, err := OpenFS(dir, FSOptions{})
	if err == nil {
		s.Close()
	}
	if insensitive == (err == nil) {
		t.Fatalf("case-insensitive %v, but OpenFS without the option returned %v", insensitive, err)
	}
}

func TestPaths(t *testing.T) {
	s := newFS(t)
	id := ID{Repo: "pypi", Upstream: "pypi.org", Key: "files/requests/requests-2.32.3.tar.gz"}
	wantObject := filepath.Join(s.Root(), "objects", "pypi", "pypi.org", "files", "requests", "requests-2.32.3.tar.gz")
	wantMeta := filepath.Join(s.Root(), "meta", "pypi", "pypi.org", "files", "requests", "requests-2.32.3.tar.gz.json")
	if got := s.objectPath(id); got != wantObject {
		t.Errorf("objectPath = %q", got)
	}
	if got := s.metaPath(id); got != wantMeta {
		t.Errorf("metaPath = %q", got)
	}
}

func TestDiscard(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "x")
	if err != nil {
		t.Fatal(err)
	}
	Discard(f)
	if _, err := os.Stat(f.Name()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("still there: %v", err)
	}
}
