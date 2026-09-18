package store

import (
	"errors"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"
)

var _ Store = (*FS)(nil)

func rawID(key string) ID { return ID{Repo: "tools", Upstream: "up", Key: key} }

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
	os.Remove(s.objectPath(rawID("gone")))
	old := time.Now().Add(-time.Hour)
	os.Chtimes(s.objectPath(rawID("restamped")), old, old)
	os.WriteFile(filepath.Join(s.Root(), "meta", "tools", "up", "junk.json"), []byte("{"), 0o644)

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
	os.Remove(s.objectPath(rawID("no-object")))
	os.Remove(s.metaPath(rawID("no-sidecar")))
	os.WriteFile(filepath.Join(s.Root(), "meta", "tools", "up", "junk.json"), []byte("{"), 0o644)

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
		if err := s.RemoveOrphan(Orphan{Path: filepath.Join(s.Root(), filepath.FromSlash(path))}); err != nil {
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
	os.WriteFile(outside, []byte("x"), 0o644)
	if err := s.RemoveOrphan(Orphan{Path: outside}); err == nil {
		t.Fatal("want an error")
	}
	if _, err := os.Stat(outside); err != nil {
		t.Fatalf("the file outside the store was touched: %v", err)
	}
	if err := s.RemoveOrphan(Orphan{Path: filepath.Join(s.Root(), "objects", "gone")}); err != nil {
		t.Errorf("a missing orphan is not an error: %v", err)
	}
}

func TestDiskUsage(t *testing.T) {
	s := newFS(t)
	free, total, err := s.DiskUsage()
	if err != nil || total == 0 || free > total {
		t.Fatalf("free %d, total %d, %v", free, total, err)
	}
}
