package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

var ctx = context.Background()

func metaFor(body string, kind Kind) *Meta {
	sum := sha256.Sum256([]byte(body))
	return &Meta{
		Kind: kind, Name: "pkg", URL: "https://up.example/x",
		Size: int64(len(body)), SHA256: hex.EncodeToString(sum[:]),
		ContentType: "application/octet-stream",
		FetchedAt:   time.Now(), CheckedAt: time.Now(),
	}
}

// put commits body under id and returns the sidecar as committed.
func put(t *testing.T, s *FS, id ID, body string) *Meta {
	t.Helper()
	tmp, err := s.TempFile()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tmp.WriteString(body); err != nil {
		t.Fatal(err)
	}
	m := metaFor(body, KindFile)
	if err := s.Commit(ctx, id, tmp, m); err != nil {
		t.Fatal(err)
	}
	return m
}

func read(t *testing.T, s *FS, id ID) (string, *Meta) {
	t.Helper()
	obj, m, err := s.Open(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	defer obj.Close()
	b, err := io.ReadAll(obj)
	if err != nil {
		t.Fatal(err)
	}
	return string(b), m
}

var wheel = ID{Repo: "pypi", Upstream: "pypi.org", Key: "files/pkg/pkg-1.0-py3-none-any.whl"}

func TestCommitThenOpen(t *testing.T) {
	s := newFS(t)
	committed := put(t, s, wheel, "wheel bytes")
	body, m := read(t, s, wheel)
	if body != "wheel bytes" {
		t.Fatalf("body %q", body)
	}
	if m.V != MetaVersion || m.ID() != wheel || m.Size != 11 || m.Kind != KindFile {
		t.Errorf("sidecar: %+v", m)
	}
	// The stamp: the object's modification time is the sidecar's fetched_at.
	fi, err := os.Stat(s.objectPath(wheel))
	if err != nil {
		t.Fatal(err)
	}
	if !fi.ModTime().Equal(m.FetchedAt) || !m.FetchedAt.Equal(committed.FetchedAt) {
		t.Errorf("stamp: file %v, sidecar %v, committed %v", fi.ModTime(), m.FetchedAt, committed.FetchedAt)
	}
	if time.Since(m.FetchedAt) > time.Minute {
		t.Errorf("fetched_at drifted: %v", m.FetchedAt)
	}
	entries, _ := os.ReadDir(filepath.Join(s.Root(), "tmp"))
	if len(entries) != 0 {
		t.Errorf("tmp is not empty: %v", entries)
	}
	obj, _, err := s.Open(ctx, wheel)
	if err != nil {
		t.Fatal(err)
	}
	defer obj.Close()
	if _, ok := obj.(*os.File); !ok {
		t.Errorf("Open must return an *os.File for sendfile, got %T", obj)
	}
}

func TestStat(t *testing.T) {
	s := newFS(t)
	put(t, s, wheel, "abc")
	m, err := s.Stat(ctx, wheel)
	if err != nil || m.Size != 3 {
		t.Fatalf("%+v, %v", m, err)
	}
}

func TestNotFound(t *testing.T) {
	s := newFS(t)
	damage := map[string]func(){
		"never stored":    func() {},
		"sidecar removed": func() { os.Remove(s.metaPath(wheel)) },
		"object removed":  func() { os.Remove(s.objectPath(wheel)) },
		"size differs": func() {
			// Truncating also changes the modification time: the stamp is
			// put back, so that the size check alone refuses the object.
			m, _ := s.Stat(ctx, wheel)
			os.Truncate(s.objectPath(wheel), 2)
			os.Chtimes(s.objectPath(wheel), m.FetchedAt, m.FetchedAt)
		},
		"stamp differs": func() {
			other := time.Now().Add(-time.Hour)
			os.Chtimes(s.objectPath(wheel), other, other)
		},
		"sidecar unreadable": func() { os.WriteFile(s.metaPath(wheel), []byte("{"), 0o644) },
		"sidecar of another object": func() {
			b, _ := os.ReadFile(s.metaPath(ID{Repo: "pypi", Upstream: "pypi.org", Key: "files/pkg/other"}))
			os.WriteFile(s.metaPath(wheel), b, 0o644)
		},
	}
	for name, do := range damage {
		t.Run(name, func(t *testing.T) {
			if name != "never stored" {
				put(t, s, wheel, "abc")
				put(t, s, ID{Repo: "pypi", Upstream: "pypi.org", Key: "files/pkg/other"}, "abc")
			} else {
				s.Delete(ctx, wheel)
			}
			do()
			if _, _, err := s.Open(ctx, wheel); !errors.Is(err, ErrNotFound) {
				t.Errorf("Open: %v, want ErrNotFound", err)
			}
			if _, err := s.Stat(ctx, wheel); !errors.Is(err, ErrNotFound) {
				t.Errorf("Stat: %v, want ErrNotFound", err)
			}
		})
	}
}

func TestInvalidID(t *testing.T) {
	s := newFS(t)
	bad := ID{Repo: "pypi", Upstream: "pypi.org", Key: "../../etc/passwd"}
	if _, _, err := s.Open(ctx, bad); !errors.Is(err, ErrInvalidKey) {
		t.Errorf("Open: %v", err)
	}
	if err := s.Delete(ctx, bad); !errors.Is(err, ErrInvalidKey) {
		t.Errorf("Delete: %v", err)
	}
	tmp, _ := s.TempFile()
	if err := s.Commit(ctx, bad, tmp, metaFor("", KindRaw)); !errors.Is(err, ErrInvalidKey) {
		t.Errorf("Commit: %v", err)
	}
	if _, err := os.Stat(tmp.Name()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a failed Commit must remove the temporary file: %v", err)
	}
}

func TestCommitReplaces(t *testing.T) {
	s := newFS(t)
	put(t, s, wheel, "first")
	put(t, s, wheel, "second version")
	if body, m := read(t, s, wheel); body != "second version" || m.Size != 14 {
		t.Fatalf("body %q, size %d", body, m.Size)
	}
}

func TestCommitRejectsAWrongSize(t *testing.T) {
	s := newFS(t)
	tmp, _ := s.TempFile()
	tmp.WriteString("abc")
	m := metaFor("abc", KindFile)
	m.Size = 99
	if err := s.Commit(ctx, wheel, tmp, m); err == nil {
		t.Fatal("want an error")
	}
	if _, err := s.Stat(ctx, wheel); !errors.Is(err, ErrNotFound) {
		t.Errorf("nothing must be committed: %v", err)
	}
}

func TestCommitConflicts(t *testing.T) {
	s := newFS(t)
	raw := func(key string) ID { return ID{Repo: "tools", Upstream: "up", Key: key} }
	put(t, s, raw("a"), "file a")
	put(t, s, raw("x/y"), "file x/y")
	for _, key := range []string{"a/b", "x"} {
		tmp, _ := s.TempFile()
		tmp.WriteString("z")
		err := s.Commit(ctx, raw(key), tmp, metaFor("z", KindRaw))
		if !errors.Is(err, ErrConflict) {
			t.Errorf("Commit(%q): %v, want ErrConflict", key, err)
		}
		if _, err := s.Stat(ctx, raw(key)); !errors.Is(err, ErrNotFound) {
			t.Errorf("Stat(%q) after a conflict: %v", key, err)
		}
	}
	// The objects that were there are untouched.
	if body, _ := read(t, s, raw("a")); body != "file a" {
		t.Errorf("a: %q", body)
	}
	if body, _ := read(t, s, raw("x/y")); body != "file x/y" {
		t.Errorf("x/y: %q", body)
	}
	// The same conflict in the meta tree: the sidecar of "k" is the file
	// k.json, and "k.json/z" needs a directory of that name.
	put(t, s, raw("k"), "k")
	tmp, _ := s.TempFile()
	tmp.WriteString("z")
	if err := s.Commit(ctx, raw("k.json/z"), tmp, metaFor("z", KindRaw)); !errors.Is(err, ErrConflict) {
		t.Errorf("meta-tree conflict: %v", err)
	}
}

func TestPutMeta(t *testing.T) {
	s := newFS(t)
	put(t, s, wheel, "abc")
	m, _ := s.Stat(ctx, wheel)
	later := m.CheckedAt.Add(2 * time.Hour)
	m.CheckedAt = later
	if err := s.PutMeta(ctx, wheel, m); err != nil {
		t.Fatal(err)
	}
	body, got := read(t, s, wheel)
	if body != "abc" || !got.CheckedAt.Equal(later.Truncate(time.Second)) {
		t.Fatalf("body %q, checked_at %v", body, got.CheckedAt)
	}
	absentID := ID{Repo: "pypi", Upstream: "pypi.org", Key: "files/pkg/absent"}
	if err := s.PutMeta(ctx, absentID, m); !errors.Is(err, ErrNotFound) {
		t.Errorf("PutMeta of an absent object: %v", err)
	}
	// A sidecar that no longer describes the object is refused.
	m.FetchedAt = m.FetchedAt.Add(time.Second)
	if err := s.PutMeta(ctx, wheel, m); !errors.Is(err, ErrNotFound) {
		t.Errorf("PutMeta with another stamp: %v", err)
	}
}

func TestDelete(t *testing.T) {
	s := newFS(t)
	put(t, s, wheel, "abc")
	if err := s.Delete(ctx, wheel); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Stat(ctx, wheel); !errors.Is(err, ErrNotFound) {
		t.Fatalf("after delete: %v", err)
	}
	for _, dir := range []string{"objects", "meta"} {
		if _, err := os.Stat(filepath.Join(s.Root(), dir, "pypi")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s/pypi must be pruned: %v", dir, err)
		}
		if _, err := os.Stat(filepath.Join(s.Root(), dir)); err != nil {
			t.Errorf("%s itself must stay: %v", dir, err)
		}
	}
	if err := s.Delete(ctx, wheel); err != nil {
		t.Errorf("deleting twice: %v", err)
	}
	// Deleting a key that is a directory of other objects leaves them alone.
	put(t, s, ID{Repo: "tools", Upstream: "up", Key: "d/file"}, "abc")
	if err := s.Delete(ctx, ID{Repo: "tools", Upstream: "up", Key: "d"}); err != nil {
		t.Errorf("deleting a directory key: %v", err)
	}
	if _, err := s.Stat(ctx, ID{Repo: "tools", Upstream: "up", Key: "d/file"}); err != nil {
		t.Errorf("d/file must survive: %v", err)
	}
}

func TestFailedCommitLeavesNoDirectory(t *testing.T) {
	s := newFS(t)
	raw := func(key string) ID { return ID{Repo: "tools", Upstream: "up", Key: key} }

	// An invalid sidecar is refused before anything is created on disk.
	tmp, _ := s.TempFile()
	tmp.WriteString("z")
	bad := metaFor("z", KindRaw)
	bad.SHA256 = "abc"
	if err := s.Commit(ctx, raw("deep/nest/obj"), tmp, bad); err == nil {
		t.Fatal("want an error")
	}
	for _, tree := range []string{"objects", "meta"} {
		if _, err := os.Stat(filepath.Join(s.Root(), tree, "tools")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s/tools was left behind: %v", tree, err)
		}
	}

	// A refused conflict must not turn a valid sibling key into a conflict:
	// "k.json/z" is refused because the sidecar of "k" is the file k.json,
	// and the directory objects/…/k.json must not survive the refusal.
	put(t, s, raw("k"), "k")
	tmp, _ = s.TempFile()
	tmp.WriteString("z")
	if err := s.Commit(ctx, raw("k.json/z"), tmp, metaFor("z", KindRaw)); !errors.Is(err, ErrConflict) {
		t.Fatalf("got %v, want ErrConflict", err)
	}
	put(t, s, raw("k.json"), "valid")
	if body, _ := read(t, s, raw("k.json")); body != "valid" {
		t.Errorf("k.json: %q", body)
	}
	if body, _ := read(t, s, raw("k")); body != "k" {
		t.Errorf("k: %q", body)
	}
}

func TestConflictErrorHasOnePrefix(t *testing.T) {
	s := newFS(t)
	put(t, s, ID{Repo: "tools", Upstream: "up", Key: "a"}, "file a")
	tmp, _ := s.TempFile()
	tmp.WriteString("z")
	err := s.Commit(ctx, ID{Repo: "tools", Upstream: "up", Key: "a/b"}, tmp, metaFor("z", KindRaw))
	want := "store: the path is both a file and a directory: tools/up/a/b"
	if err == nil || err.Error() != want {
		t.Fatalf("got %v, want %q", err, want)
	}
}

// TestCommitWhileASiblingIsDeleted commits and deletes two keys of the same
// directory from two goroutines. Every time both are gone the directory is
// pruned, which used to race with the other goroutine's renames.
func TestCommitWhileASiblingIsDeleted(t *testing.T) {
	s := newFS(t)
	const rounds = 200
	churn := func(id ID) error {
		for i := 0; i < rounds; i++ {
			tmp, err := s.TempFile()
			if err != nil {
				return err
			}
			if _, err := tmp.WriteString("abc"); err != nil {
				return err
			}
			if err := s.Commit(ctx, id, tmp, metaFor("abc", KindRaw)); err != nil {
				return err
			}
			if err := s.Delete(ctx, id); err != nil {
				return err
			}
		}
		return nil
	}
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for _, key := range []string{"dir/sub/victim", "dir/sub/other"} {
		wg.Add(1)
		go func(id ID) {
			defer wg.Done()
			errs <- churn(id)
		}(ID{Repo: "tools", Upstream: "up", Key: key})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
}
