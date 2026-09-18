package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

func rawID(key string) ID { return ID{Repo: "tools", Upstream: "up", Key: key} }

// must fails the test when a step of its setup fails.
func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// age sets the modification time of a file two hours back, past OrphanGrace.
func age(t *testing.T, path string) {
	t.Helper()
	old := time.Now().Add(-2 * time.Hour)
	must(t, os.Chtimes(path, old, old))
}

func walkKeys(t *testing.T, s *FS) []string {
	t.Helper()
	var keys []string
	err := s.Walk(ctx, func(m *Meta) error {
		keys = append(keys, m.ID().String())
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(keys)
	return keys
}

func TestWalk(t *testing.T) {
	s := newFS(t)
	if keys := walkKeys(t, s); len(keys) != 0 {
		t.Fatalf("empty store: %v", keys)
	}
	put(t, s, wheel, "abc")
	put(t, s, rawID("a/b.tar.gz"), "abc")
	put(t, s, rawID("gone"), "abc")
	put(t, s, rawID("restamped"), "abc")
	must(t, os.Remove(s.objectPath(rawID("gone"))))
	old := time.Now().Add(-time.Hour)
	must(t, os.Chtimes(s.objectPath(rawID("restamped")), old, old))
	must(t, os.WriteFile(filepath.Join(s.Root(), "meta", "tools", "up", "junk.json"), []byte("{"), 0o644))
	must(t, os.WriteFile(filepath.Join(s.Root(), "meta", "tools", "up", "README"), []byte("stray"), 0o644))

	want := []string{wheel.String(), "tools/up/a/b.tar.gz"}
	sort.Strings(want)
	got := walkKeys(t, s)
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("walk: %v, want %v", got, want)
	}
}

func TestWalkStops(t *testing.T) {
	s := newFS(t)
	put(t, s, rawID("a"), "abc")
	put(t, s, rawID("b"), "abc")
	stop := errors.New("stop")
	if err := s.Walk(ctx, func(*Meta) error { return stop }); !errors.Is(err, stop) {
		t.Fatalf("got %v", err)
	}
}

func orphans(t *testing.T, s *FS, olderThan time.Duration) map[string]string {
	t.Helper()
	found := map[string]string{}
	err := s.Orphans(ctx, olderThan, func(o Orphan) error {
		rel, _ := filepath.Rel(s.Root(), o.Path)
		found[filepath.ToSlash(rel)] = o.Reason
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func TestOrphans(t *testing.T) {
	s := newFS(t)
	put(t, s, rawID("healthy"), "abc")
	put(t, s, rawID("no-object"), "abc")
	put(t, s, rawID("no-sidecar"), "abc")
	must(t, os.Remove(s.objectPath(rawID("no-object"))))
	must(t, os.Remove(s.metaPath(rawID("no-sidecar"))))
	must(t, os.WriteFile(filepath.Join(s.Root(), "meta", "tools", "up", "junk.json"), []byte("{"), 0o644))

	// Everything is young: a commit may be in progress.
	if found := orphans(t, s, OrphanGrace); len(found) != 0 {
		t.Fatalf("young orphans must be left alone: %v", found)
	}
	want := map[string]string{
		"meta/tools/up/no-object.json": ReasonNoObject,
		"meta/tools/up/junk.json":      ReasonUnreadable,
		"objects/tools/up/no-sidecar":  ReasonNoSidecar,
	}
	found := orphans(t, s, 0)
	if len(found) != len(want) {
		t.Fatalf("orphans: %v, want %v", found, want)
	}
	for path, reason := range want {
		if found[path] != reason {
			t.Errorf("%s: %q, want %q", path, found[path], reason)
		}
	}
	for path := range found {
		if err := s.RemoveOrphan(ctx, Orphan{Path: filepath.Join(s.Root(), filepath.FromSlash(path))}); err != nil {
			t.Fatal(err)
		}
	}
	if found := orphans(t, s, 0); len(found) != 0 {
		t.Fatalf("after removal: %v", found)
	}
	if _, err := s.Stat(ctx, rawID("healthy")); err != nil {
		t.Errorf("the healthy object must survive: %v", err)
	}
}

func TestRemoveOrphanStaysInside(t *testing.T) {
	s := newFS(t)
	outside := filepath.Join(t.TempDir(), "precious")
	must(t, os.WriteFile(outside, []byte("x"), 0o644))
	format := filepath.Join(s.Root(), "kissmirror.json")
	put(t, s, rawID("dir/file"), "abc")
	for _, path := range []string{
		outside,
		format,
		filepath.Join(s.Root(), "objects", "..", "kissmirror.json"),
		filepath.Join(s.Root(), "objects") + "/../kissmirror.json",
		filepath.Join(s.Root(), "objects", "tools", "up", "dir"), // a directory
	} {
		if err := s.RemoveOrphan(ctx, Orphan{Path: path}); err == nil {
			t.Errorf("RemoveOrphan(%q): want an error", path)
		}
	}
	for _, path := range []string{outside, format} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("a file outside the trees was touched: %v", err)
		}
	}
	if _, err := s.Stat(ctx, rawID("dir/file")); err != nil {
		t.Errorf("dir/file must survive: %v", err)
	}
	if err := s.RemoveOrphan(ctx, Orphan{Path: filepath.Join(s.Root(), "objects", "gone")}); err != nil {
		t.Errorf("a missing orphan is not an error: %v", err)
	}
}

func TestDiskUsage(t *testing.T) {
	s := newFS(t)
	u, err := s.DiskUsage(ctx)
	if err != nil || u.TotalBytes == 0 || u.FreeBytes > u.TotalBytes {
		t.Fatalf("%+v, %v", u, err)
	}
	// A cache of many small files can run out of inodes while the bytes
	// still look healthy. Some filesystems (btrfs) report no inode count at
	// all, and report 0 for both.
	if u.FreeInodes > u.TotalInodes {
		t.Fatalf("inodes: %+v", u)
	}
}

// A sidecar that cannot be examined is never an orphan: what Orphans
// reports gets deleted.
func TestOrphansNeverReportWhatTheyCannotExamine(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads every file")
	}
	s := newFS(t)
	put(t, s, rawID("locked"), "abc")
	sidecar := s.metaPath(rawID("locked"))
	age(t, sidecar)
	must(t, os.Chmod(sidecar, 0o000))
	t.Cleanup(func() { os.Chmod(sidecar, 0o600) })

	var reported []Orphan
	err := s.Orphans(ctx, OrphanGrace, func(o Orphan) error {
		reported = append(reported, o)
		return nil
	})
	if len(reported) != 0 {
		t.Fatalf("reported %v", reported)
	}
	if err == nil || !strings.Contains(err.Error(), "1 entries could not be examined") {
		t.Fatalf("got %v, want an error that counts the entry", err)
	}
	if keys := walkKeys(t, s); len(keys) != 0 {
		t.Errorf("Walk must skip what it cannot examine: %v", keys)
	}
}

// A sidecar written by a later version of the format is not garbage.
func TestNewerSidecarsAreLeftAlone(t *testing.T) {
	s := newFS(t)
	put(t, s, rawID("future"), "abc")
	sidecar := s.metaPath(rawID("future"))
	b, err := os.ReadFile(sidecar)
	must(t, err)
	newer := strings.Replace(string(b), `"v": 1`, `"v": 2`, 1)
	if newer == string(b) {
		t.Fatal("the sidecar does not hold \"v\": 1")
	}
	must(t, os.WriteFile(sidecar, []byte(newer), 0o600))
	age(t, sidecar)
	age(t, s.objectPath(rawID("future")))

	if found := orphans(t, s, OrphanGrace); len(found) != 0 {
		t.Fatalf("a newer sidecar or its object was reported: %v", found)
	}
	if keys := walkKeys(t, s); len(keys) != 0 {
		t.Errorf("this version cannot describe it, so Walk skips it: %v", keys)
	}
	if _, err := s.Stat(ctx, rawID("future")); !errors.Is(err, ErrNotFound) {
		t.Errorf("Stat: %v, want ErrNotFound", err)
	}
}

// An object whose kind a later version introduced is a normal object here:
// it is walked, it opens, and reconcile must not report it as an orphan.
func TestUnknownKindIsAFullObject(t *testing.T) {
	s := newFS(t)
	id := rawID("blob")
	put(t, s, id, "abc")
	sidecar := s.metaPath(id)
	b, err := os.ReadFile(sidecar)
	must(t, err)
	unknown := strings.Replace(string(b), `"kind": "file"`, `"kind": "blob"`, 1)
	if unknown == string(b) {
		t.Fatal("the sidecar does not hold \"kind\": \"file\"")
	}
	must(t, os.WriteFile(sidecar, []byte(unknown), 0o600))

	if found := orphans(t, s, 0); len(found) != 0 {
		t.Fatalf("an unknown kind was reported as an orphan: %v", found)
	}
	if keys := walkKeys(t, s); len(keys) != 1 || keys[0] != id.String() {
		t.Fatalf("Walk: %v", keys)
	}
	obj, m, err := s.Open(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	defer obj.Close()
	if m.Kind != "blob" {
		t.Errorf("kind: %q", m.Kind)
	}
}

func TestWalkAndOrphansStopWhenCancelled(t *testing.T) {
	s := newFS(t)
	put(t, s, rawID("a"), "abc")
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := s.Walk(cancelled, func(*Meta) error { return nil }); !errors.Is(err, context.Canceled) {
		t.Errorf("Walk: %v", err)
	}
	if err := s.Orphans(cancelled, 0, func(Orphan) error { return nil }); !errors.Is(err, context.Canceled) {
		t.Errorf("Orphans: %v", err)
	}
}
