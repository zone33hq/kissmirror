package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/store"
)

func seedDataDir(t *testing.T, keys ...string) string {
	t.Helper()
	dir := t.TempDir()
	st, err := store.OpenFS(dir, store.FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for _, key := range keys {
		tmp, _ := st.TempFile()
		tmp.WriteString("abc")
		sum := sha256.Sum256([]byte("abc"))
		m := &store.Meta{
			Kind: store.KindRaw, URL: "https://up.example/" + key, Size: 3, SHA256: hex.EncodeToString(sum[:]),
			ContentType: "text/plain", FetchedAt: time.Now(), CheckedAt: time.Now(),
		}
		if err := st.Commit(context.Background(), store.ID{Repo: "tools", Upstream: "up", Key: key}, tmp, m); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestIndexRebuild(t *testing.T) {
	dir := seedDataDir(t, "a", "b/c")
	// History must survive an offline rebuild.
	ix, err := index.Open(filepath.Join(dir, index.FileName))
	if err != nil {
		t.Fatal(err)
	}
	ix.AddStats(500, map[string]index.Counters{"tools": {Hits: 9}})
	ix.Close()

	code, out, errs := runCLI("index", "rebuild", "--data", dir, "--allow-case-insensitive-fs")
	if code != 0 || out != "indexed 2 objects\n" {
		t.Fatalf("code %d, out %q, stderr %q", code, out, errs)
	}
	ix, err = index.Open(filepath.Join(dir, index.FileName))
	if err != nil {
		t.Fatal(err)
	}
	defer ix.Close()
	if !ix.Ready() {
		t.Error("the rebuilt index must be ready when it is opened again")
	}
	if _, ok, _ := ix.Get("tools", "up", "b/c"); !ok {
		t.Error("b/c is not indexed")
	}
	if total, _ := ix.Totals("tools"); total.Hits != 9 {
		t.Errorf("the statistics were lost: %+v", total)
	}
}

func TestIndexRebuildReportsAReplacedIndex(t *testing.T) {
	dir := seedDataDir(t, "a")
	garbage := []byte("this is not a database, it is a sentence that is long enough to look like one")
	if err := os.WriteFile(filepath.Join(dir, index.FileName), garbage, 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, errs := runCLI("index", "rebuild", "--data", dir, "--allow-case-insensitive-fs")
	if code != 0 || out != "indexed 1 objects\n" || !strings.Contains(errs, "was replaced") {
		t.Fatalf("code %d, out %q, stderr %q", code, out, errs)
	}
}

func TestIndexRebuildRefusesARunningStore(t *testing.T) {
	dir := seedDataDir(t, "a")
	st, err := store.OpenFS(dir, store.FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	code, _, errs := runCLI("index", "rebuild", "--data", dir, "--allow-case-insensitive-fs")
	if code != 1 || !strings.Contains(errs, "in use") {
		t.Fatalf("code %d, stderr %q", code, errs)
	}
}

func TestIndexRebuildRefusesAnotherDirectory(t *testing.T) {
	code, _, errs := runCLI("index", "rebuild", "--data", t.TempDir())
	if code != 1 || !strings.Contains(errs, "not a KissMirror data directory") {
		t.Fatalf("code %d, stderr %q", code, errs)
	}
}

func TestIndexUsage(t *testing.T) {
	for _, args := range [][]string{{"index"}, {"index", "frob"}, {"index", "rebuild"}, {"index", "rebuild", "--data", "x", "extra"}} {
		if code, _, _ := runCLI(args...); code != 2 {
			t.Errorf("%v: code %d, want 2", args, code)
		}
	}
}
