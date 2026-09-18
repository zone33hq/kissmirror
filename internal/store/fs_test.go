package store

import (
	"errors"
	"os"
	"path/filepath"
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
	for _, name := range []string{"objects", "meta", "tmp"} {
		fi, err := os.Stat(filepath.Join(s.Root(), name))
		if err != nil || !fi.IsDir() {
			t.Errorf("%s: %v", name, err)
		}
	}
	b, err := os.ReadFile(filepath.Join(s.Root(), "kissmirror.json"))
	if err != nil || string(b) != "{\"format\": 1}\n" {
		t.Fatalf("format file: %q, %v", b, err)
	}
	if _, err := os.Stat(filepath.Join(s.Root(), ".lock")); err != nil {
		t.Error(err)
	}
}

func TestOpenFSRejectsAnotherFormat(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "kissmirror.json"), []byte(`{"format": 2}`), 0o644)
	if _, err := OpenFS(dir, FSOptions{AllowCaseInsensitive: true}); err == nil {
		t.Fatal("want an error")
	}
	// The failed open must have released the lock.
	os.WriteFile(filepath.Join(dir, "kissmirror.json"), []byte(`{"format": 1}`), 0o644)
	s, err := OpenFS(dir, FSOptions{AllowCaseInsensitive: true})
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
