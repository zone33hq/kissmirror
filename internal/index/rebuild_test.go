package index

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/store"
)

func newStore(t *testing.T) *store.FS {
	t.Helper()
	st, err := store.OpenFS(t.TempDir(), store.FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func putObject(t *testing.T, st *store.FS, id store.ID, kind store.Kind, name, body string) {
	t.Helper()
	tmp, err := st.TempFile()
	if err != nil {
		t.Fatal(err)
	}
	tmp.WriteString(body)
	sum := sha256.Sum256([]byte(body))
	m := &store.Meta{
		Kind: kind, Name: name, URL: "https://up.example/" + id.Key, Size: int64(len(body)),
		SHA256: hex.EncodeToString(sum[:]), ContentType: "application/octet-stream",
		FetchedAt: time.Now(), CheckedAt: time.Now(),
	}
	if err := st.Commit(context.Background(), id, tmp, m); err != nil {
		t.Fatal(err)
	}
}

func TestRebuild(t *testing.T) {
	st := newStore(t)
	ix := newIndex(t)
	file := store.ID{Repo: "pypi", Upstream: "pypi.org", Key: "files/pkg/pkg-1.0.whl"}
	putObject(t, st, file, store.KindFile, "pkg", "wheel")
	putObject(t, st, store.ID{Repo: "pypi", Upstream: "pypi.org", Key: "simple/pkg/page"}, store.KindPage, "pkg", "<html>")
	broken := store.ID{Repo: "tools", Upstream: "up", Key: "broken"}
	putObject(t, st, broken, store.KindRaw, "", "abc")
	os.Remove(filepath.Join(st.Root(), "objects", "tools", "up", "broken"))

	// A row that is already there keeps its hits.
	mustUpsert(t, ix, row(file.Repo, file.Upstream, file.Key, "file", "pkg", 5, t0))
	ix.ApplyAccess([]Access{{Repo: file.Repo, Upstream: file.Upstream, Key: file.Key, At: t0, Hits: 7}})

	now := t0.Add(24 * time.Hour)
	n, err := ix.Rebuild(context.Background(), st, now)
	if err != nil || n != 2 {
		t.Fatalf("Rebuild = %d, %v", n, err)
	}
	if !ix.Ready() {
		t.Error("the index must be ready after a rebuild")
	}
	got, ok, _ := ix.Get(file.Repo, file.Upstream, file.Key)
	if !ok || got.Hits != 7 || !got.LastAccess.Equal(now) || got.Kind != "file" || got.Name != "pkg" || got.Size != 5 {
		t.Errorf("file row: %+v", got)
	}
	if _, ok, _ := ix.Get(broken.Repo, broken.Upstream, broken.Key); ok {
		t.Error("an object without bytes must not be indexed")
	}
}

func TestRebuildInBatches(t *testing.T) {
	old := rebuildBatch
	rebuildBatch = 2
	t.Cleanup(func() { rebuildBatch = old })

	st := newStore(t)
	ix := newIndex(t)
	for i := 0; i < 5; i++ {
		putObject(t, st, store.ID{Repo: "tools", Upstream: "up", Key: fmt.Sprintf("f%d", i)}, store.KindRaw, "", "abc")
	}
	n, err := ix.Rebuild(context.Background(), st, t0)
	if err != nil || n != 5 || tableCount(t, ix, "objects") != 5 {
		t.Fatalf("Rebuild = %d, %v, rows %d", n, err, tableCount(t, ix, "objects"))
	}
}

func TestRebuildCancelled(t *testing.T) {
	st := newStore(t)
	ix := newIndex(t)
	putObject(t, st, store.ID{Repo: "tools", Upstream: "up", Key: "f"}, store.KindRaw, "", "abc")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := ix.Rebuild(ctx, st, t0); err == nil {
		t.Fatal("want an error")
	}
	if ix.Ready() {
		t.Error("a cancelled rebuild must leave the index not ready")
	}
}
