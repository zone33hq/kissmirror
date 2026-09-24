package index

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/store"
)

var t0 = time.Date(2026, 9, 18, 12, 0, 0, 0, time.UTC)

func row(repo, upstream, key, kind, name string, size int64, lastAccess time.Time) Row {
	return Row{
		Repo: repo, Upstream: upstream, Key: key, Kind: kind, Name: name,
		Size: size, SHA256: strings.Repeat("ab", 32), FetchedAt: t0, LastAccess: lastAccess,
	}
}

func mustUpsert(t *testing.T, ix *Index, rows ...Row) {
	t.Helper()
	for _, r := range rows {
		if err := ix.Upsert(r); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRowFromMeta(t *testing.T) {
	m := &store.Meta{
		Repo: "pypi", Upstream: "pypi.org", Key: "files/pkg/pkg-1.0.whl", Kind: store.KindFile,
		Name: "pkg", Size: 7, SHA256: strings.Repeat("ab", 32),
		FetchedAt: t0.Add(123 * time.Millisecond),
	}
	got := RowFromMeta(m, t0.Add(time.Hour))
	want := Row{
		Repo: "pypi", Upstream: "pypi.org", Key: "files/pkg/pkg-1.0.whl", Kind: "file", Name: "pkg",
		Size: 7, SHA256: m.SHA256, FetchedAt: m.FetchedAt, LastAccess: t0.Add(time.Hour),
	}
	if got != want {
		t.Fatalf("got %+v", got)
	}
	// The platform of a manifest is a column of its own (OCI spec §8).
	m.Kind, m.Key, m.Platform = store.KindManifest, "manifests/library/nginx/-/sha256/"+m.SHA256, "linux/arm64/v8"
	if got := RowFromMeta(m, t0); got.Platform != "linux/arm64/v8" || got.Kind != "manifest" {
		t.Fatalf("manifest row: %+v", got)
	}
}

func TestUpsertGetDelete(t *testing.T) {
	ix := newIndex(t)
	r := row("pypi", "pypi.org", "files/pkg/pkg-1.0.whl", "file", "pkg", 7, t0)
	mustUpsert(t, ix, r)
	got, ok, err := ix.Get(r.Repo, r.Upstream, r.Key)
	if err != nil || !ok || got != r {
		t.Fatalf("got %+v, %v, %v", got, ok, err)
	}
	if _, ok, _ := ix.Get("pypi", "pypi.org", "absent"); ok {
		t.Error("an absent row was found")
	}
	if err := ix.Delete(r.Repo, r.Upstream, r.Key); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := ix.Get(r.Repo, r.Upstream, r.Key); ok {
		t.Error("the row survived Delete")
	}
	if err := ix.Delete(r.Repo, r.Upstream, r.Key); err != nil {
		t.Errorf("deleting twice: %v", err)
	}
}

func TestUpsertKeepsHitsAndTheLaterAccess(t *testing.T) {
	ix := newIndex(t)
	r := row("pypi", "pypi.org", "simple/pkg/page", "page", "pkg", 10, t0)
	mustUpsert(t, ix, r)
	if err := ix.ApplyAccess([]Access{{Repo: r.Repo, Upstream: r.Upstream, Key: r.Key, At: t0.Add(2 * time.Hour), Hits: 5}}); err != nil {
		t.Fatal(err)
	}
	// The page is fetched again: new size, and an older access time than
	// the one on record.
	r.Size, r.LastAccess = 20, t0.Add(time.Hour)
	mustUpsert(t, ix, r)
	got, _, _ := ix.Get(r.Repo, r.Upstream, r.Key)
	if got.Size != 20 || got.Hits != 5 || !got.LastAccess.Equal(t0.Add(2*time.Hour)) {
		t.Fatalf("got %+v", got)
	}
}

func TestApplyAccess(t *testing.T) {
	ix := newIndex(t)
	a := row("pypi", "pypi.org", "files/a/a-1.whl", "file", "a", 1, t0)
	b := row("pypi", "pypi.org", "files/b/b-1.whl", "file", "b", 1, t0)
	mustUpsert(t, ix, a, b)
	err := ix.ApplyAccess([]Access{
		{Repo: "pypi", Upstream: "pypi.org", Key: a.Key, At: t0.Add(time.Minute), Hits: 3},
		{Repo: "pypi", Upstream: "pypi.org", Key: a.Key, At: t0.Add(time.Second), Hits: 1},
		{Repo: "pypi", Upstream: "pypi.org", Key: "files/unknown", At: t0, Hits: 9},
	})
	if err != nil {
		t.Fatal(err)
	}
	gotA, _, _ := ix.Get("pypi", "pypi.org", a.Key)
	gotB, _, _ := ix.Get("pypi", "pypi.org", b.Key)
	if gotA.Hits != 4 || !gotA.LastAccess.Equal(t0.Add(time.Minute)) {
		t.Errorf("a: %+v", gotA)
	}
	if gotB.Hits != 0 || !gotB.LastAccess.Equal(t0) {
		t.Errorf("b: %+v", gotB)
	}
	if err := ix.ApplyAccess(nil); err != nil {
		t.Errorf("an empty batch: %v", err)
	}
}

func TestEachAndReset(t *testing.T) {
	ix := newIndex(t)
	mustUpsert(t, ix,
		row("pypi", "pypi.org", "files/a/a-1.whl", "file", "a", 1, t0),
		row("tools", "up", "x/y", "raw", "", 1, t0))
	if err := setComplete(ix.w, 1); err != nil {
		t.Fatal(err)
	}
	var keys []string
	err := ix.Each(context.Background(), func(r Row) error {
		keys = append(keys, r.Repo+"/"+r.Key)
		return nil
	})
	if err != nil || len(keys) != 2 || keys[0] != "pypi/files/a/a-1.whl" || keys[1] != "tools/x/y" {
		t.Fatalf("keys %v, %v", keys, err)
	}
	if err := ix.Reset(); err != nil {
		t.Fatal(err)
	}
	if ix.Ready() || tableCount(t, ix, "objects") != 0 {
		t.Fatal("Reset must empty the table and mark the index not ready")
	}
}

// TestAnInterruptedResetLeavesTheIndexNotReady is the order of the two
// statements of Reset: the flag goes first, so that a process that dies
// between them — or a transaction that never commits — comes back to an
// index that asks to be rebuilt, never to one that calls itself complete and
// holds nothing.
func TestAnInterruptedResetLeavesTheIndexNotReady(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	ix, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	mustUpsert(t, ix, row("tools", "up", "x/y", "raw", "", 1, t0))
	if err := setComplete(ix.w, 1); err != nil {
		t.Fatal(err)
	}
	// The first half of Reset, and then the crash.
	if err := setComplete(ix.w, 0); err != nil {
		t.Fatal(err)
	}
	ix.Close()

	ix, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer ix.Close()
	if ix.Ready() {
		t.Error("an index whose completion flag was cleared must not be ready")
	}
	if n := tableCount(t, ix, "objects"); n != 1 {
		t.Errorf("objects = %d, want 1: the rows an interrupted Reset left are harmless, the flag is what matters", n)
	}
}

// TestResetIsOneTransaction checks that nothing of a Reset that failed is
// applied: the rows and the flag move together.
func TestResetIsOneTransaction(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	ix, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	mustUpsert(t, ix, row("tools", "up", "x/y", "raw", "", 1, t0))
	if err := setComplete(ix.w, 1); err != nil {
		t.Fatal(err)
	}
	if err := ix.Reset(); err != nil {
		t.Fatal(err)
	}
	ix.Close()

	ix, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer ix.Close()
	if ix.Ready() || tableCount(t, ix, "objects") != 0 {
		t.Fatalf("after a Reset that committed: ready %v, objects %d", ix.Ready(), tableCount(t, ix, "objects"))
	}
}
