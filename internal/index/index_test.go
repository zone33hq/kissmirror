package index

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/jonhicks/kissmirror/internal/store"
)

func newIndex(t *testing.T) *Index {
	t.Helper()
	ix, err := Open(filepath.Join(t.TempDir(), FileName))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ix.Close() })
	return ix
}

func tableCount(t *testing.T, ix *Index, table string) int {
	t.Helper()
	var n int
	if err := ix.r.QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestOpenCreatesTheSchema(t *testing.T) {
	ix := newIndex(t)
	if ix.Ready() {
		t.Error("a new index has no rows yet: it must not be ready before a rebuild")
	}
	for _, table := range []string{"objects", "stats"} {
		if n := tableCount(t, ix, table); n != 0 {
			t.Errorf("%s has %d rows", table, n)
		}
	}
	var mode string
	if err := ix.w.QueryRow(`PRAGMA journal_mode`).Scan(&mode); err != nil || mode != "wal" {
		t.Errorf("journal_mode = %q, %v", mode, err)
	}
}

func reopen(t *testing.T, path string, between func(ix *Index)) *Index {
	t.Helper()
	ix, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	ix.w.Exec(`INSERT INTO objects (repo, upstream, key, kind, size, sha256, fetched_at, last_access) VALUES ('r', 'u', 'k', 'raw', 1, 'x', 1, 1)`)
	ix.w.Exec(`INSERT INTO stats (repo, hour, hits) VALUES ('r', 1, 5)`)
	// Readiness goes through the database, the way a finished rebuild
	// records it; the point of the test is what survives a reopen.
	if err := setComplete(ix.w, 1); err != nil {
		t.Fatal(err)
	}
	between(ix)
	ix.Close()
	ix, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ix.Close() })
	return ix
}

func TestReopenKeepsEverything(t *testing.T) {
	ix := reopen(t, filepath.Join(t.TempDir(), FileName), func(*Index) {})
	if !ix.Ready() || tableCount(t, ix, "objects") != 1 || tableCount(t, ix, "stats") != 1 {
		t.Fatalf("ready %v, objects %d, stats %d", ix.Ready(), tableCount(t, ix, "objects"), tableCount(t, ix, "stats"))
	}
}

func TestAnotherObjectsVersionDropsObjectsOnly(t *testing.T) {
	ix := reopen(t, filepath.Join(t.TempDir(), FileName), func(ix *Index) {
		ix.w.Exec(`UPDATE schema SET version = 0 WHERE name = 'objects'`)
	})
	if ix.Ready() || tableCount(t, ix, "objects") != 0 {
		t.Errorf("objects must be dropped and the index not ready: ready %v, rows %d", ix.Ready(), tableCount(t, ix, "objects"))
	}
	if tableCount(t, ix, "stats") != 1 {
		t.Error("the statistics must survive")
	}
}

func TestAnotherStatsVersionDropsStatsOnly(t *testing.T) {
	ix := reopen(t, filepath.Join(t.TempDir(), FileName), func(ix *Index) {
		ix.w.Exec(`UPDATE schema SET version = 99 WHERE name = 'stats'`)
	})
	if !ix.Ready() || tableCount(t, ix, "objects") != 1 || tableCount(t, ix, "stats") != 0 {
		t.Fatalf("ready %v, objects %d, stats %d", ix.Ready(), tableCount(t, ix, "objects"), tableCount(t, ix, "stats"))
	}
}

func TestMissingTableIsRecreated(t *testing.T) {
	ix := reopen(t, filepath.Join(t.TempDir(), FileName), func(ix *Index) {
		ix.w.Exec(`DROP TABLE objects`)
	})
	if ix.Ready() || tableCount(t, ix, "objects") != 0 {
		t.Fatal("a missing objects table must be recreated, not ready")
	}
}

func TestUnusableFileIsReplaced(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	if err := os.WriteFile(path, []byte("this is not a database, it is a sentence that is long enough to look like one"), 0o644); err != nil {
		t.Fatal(err)
	}
	ix, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer ix.Close()
	if ix.Ready() || tableCount(t, ix, "objects") != 0 {
		t.Fatal("want a fresh, not ready index")
	}
	if ix.Replaced() == nil {
		t.Error("Replaced must tell the caller that a file was replaced")
	}
	if fresh := newIndex(t); fresh.Replaced() != nil {
		t.Errorf("a new index replaced nothing: %v", fresh.Replaced())
	}
}

// Only a file that SQLite cannot read as a database is replaced. Any other
// failure leaves the file alone: a good index must survive a bad moment,
// here a file that lost its permissions (a restore made as another user).
func TestOpenLeavesAGoodFileAlone(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root opens every file")
	}
	path := filepath.Join(t.TempDir(), FileName)
	ix, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ix.w.Exec(`INSERT INTO stats (repo, hour, hits) VALUES ('r', 1, 5)`); err != nil {
		t.Fatal(err)
	}
	ix.Close()

	if err := os.Chmod(path, 0o000); err != nil {
		t.Fatal(err)
	}
	ix, err = Open(path)
	if err == nil {
		ix.Close()
	}
	if chmodErr := os.Chmod(path, 0o600); chmodErr != nil {
		t.Fatalf("the file is gone: %v", chmodErr)
	}
	if err == nil {
		t.Fatal("opening a file that cannot be opened: want an error")
	}
	ix, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer ix.Close()
	if ix.Replaced() != nil || tableCount(t, ix, "stats") != 1 {
		t.Fatalf("the good file was destroyed: replaced %v, stats rows %d", ix.Replaced(), tableCount(t, ix, "stats"))
	}
}

// Ready promises that the objects table describes the store, and only a
// rebuild that ran to its end can promise it. Completion therefore lives in
// the database, not in memory: an interrupted rebuild used to leave an
// index that looked ready for good.
func TestReadyIsPersisted(t *testing.T) {
	st := newStore(t)
	putObject(t, st, store.ID{Repo: "tools", Upstream: "up", Key: "f"}, store.KindRaw, "", "abc")
	path := filepath.Join(t.TempDir(), FileName)
	ix, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	again := func() {
		t.Helper()
		if err := ix.Close(); err != nil {
			t.Fatal(err)
		}
		if ix, err = Open(path); err != nil {
			t.Fatal(err)
		}
	}
	defer func() { ix.Close() }()

	mustUpsert(t, ix, row("tools", "up", "f", "raw", "", 3, t0))
	again()
	if ix.Ready() {
		t.Error("an upsert does not describe the store: reopening must not be ready")
	}
	if n := tableCount(t, ix, "objects"); n != 1 {
		t.Errorf("the rows of an unfinished rebuild must be kept: %d", n)
	}

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := ix.Rebuild(cancelled, st, t0); err == nil {
		t.Fatal("want an error from a cancelled rebuild")
	}
	again()
	if ix.Ready() {
		t.Error("a cancelled rebuild must not leave a ready index")
	}

	if _, err := ix.Rebuild(context.Background(), st, t0); err != nil {
		t.Fatal(err)
	}
	if !ix.Ready() {
		t.Fatal("a finished rebuild makes the index ready")
	}
	again()
	if !ix.Ready() {
		t.Error("reopening after a rebuild must stay ready")
	}

	if err := ix.Reset(); err != nil {
		t.Fatal(err)
	}
	again()
	if ix.Ready() {
		t.Error("reopening after Reset must not be ready")
	}
}

// One long Each cursor whose callback writes grew the WAL past a gigabyte;
// SQLite never shrinks a WAL file without this limit.
func TestWALHasASizeLimit(t *testing.T) {
	ix := newIndex(t)
	for _, db := range []*sql.DB{ix.w, ix.r} {
		var limit int64
		if err := db.QueryRow(`PRAGMA journal_size_limit`).Scan(&limit); err != nil || limit != 64<<20 {
			t.Errorf("journal_size_limit = %d, %v", limit, err)
		}
	}
}

// '%', '?' and '#' are delimiters and escapes in the URI of the DSN: a data
// directory whose name holds them must still open.
func TestOpenInAnAwkwardDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "kiss #1? 50% off")
	if err := os.Mkdir(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, FileName)
	ix, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	mustUpsert(t, ix, row("tools", "up", "f", "raw", "", 3, t0))
	if err := ix.Close(); err != nil {
		t.Fatal(err)
	}
	ix, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer ix.Close()
	if _, ok, err := ix.Get("tools", "up", "f"); !ok || err != nil {
		t.Fatalf("the row did not survive: %v, %v", ok, err)
	}
	if ix.Replaced() != nil {
		t.Errorf("the file was replaced: %v", ix.Replaced())
	}
}

func TestOpenInAMissingDirectory(t *testing.T) {
	if _, err := Open(filepath.Join(t.TempDir(), "missing", FileName)); err == nil {
		t.Fatal("want an error")
	}
}
