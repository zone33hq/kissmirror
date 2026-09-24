package index

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/store"
)

// hexOf is a fake digest made of one repeated byte, which sorts the way the
// test reads: hexOf("aa") < hexOf("bb").
func hexOf(b string) string { return strings.Repeat(b, 32) }

// digest is the sha256 hex of a body.
func digest(body string) string {
	sum := sha256.Sum256([]byte(body))
	return hex.EncodeToString(sum[:])
}

// ref is one reference row of a blob.
func ref(repo, upstream, hex string, size int64, lastAccess time.Time) Row {
	r := row(repo, upstream, "blobs/sha256/"+hex, "blob", "library/nginx", size, lastAccess)
	r.SHA256 = hex
	return r
}

// manifest is one manifest row, with the platform the index that named it
// gave.
func manifest(repo, name, hex, platform string) Row {
	r := row(repo, "up", "manifests/"+name+"/-/sha256/"+hex, "manifest", name, 1000, t0)
	r.SHA256, r.Platform = hex, platform
	return r
}

// seedBlobs is one layer shared by three references, one by a single
// reference, a manifest and a file: the dedup figures have to count the blobs
// and nothing else.
func seedBlobs(t *testing.T) *Index {
	t.Helper()
	ix := newIndex(t)
	mustUpsert(t, ix,
		ref("docker", "docker.io", hexOf("aa"), 1000, t0),
		ref("ghcr", "ghcr.io", hexOf("aa"), 1000, t0.Add(2*time.Hour)),
		ref("docker", "mirror", hexOf("aa"), 1000, t0.Add(time.Hour)),
		ref("docker", "docker.io", hexOf("bb"), 300, t0.Add(time.Hour)),
		manifest("docker", "library/nginx", hexOf("cc"), "linux/amd64"),
		row("pypi", "pypi.org", "files/pkg/pkg-1.0.whl", "file", "pkg", 50, t0),
	)
	return ix
}

func TestBlobsGroupsTheReferencesOfEachBlob(t *testing.T) {
	ix := seedBlobs(t)
	got, err := ix.Blobs("", 0)
	if err != nil {
		t.Fatal(err)
	}
	want := []BlobRow{
		{Hex: hexOf("aa"), Size: 1000, References: 3, LastAccess: t0.Add(2 * time.Hour)},
		{Hex: hexOf("bb"), Size: 300, References: 1, LastAccess: t0.Add(time.Hour)},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Blobs = %+v\nwant %+v", got, want)
	}
	// Paging is by digest: the caller passes the last one it saw.
	page, err := ix.Blobs("", 1)
	if err != nil || len(page) != 1 || page[0].Hex != hexOf("aa") {
		t.Fatalf("first page: %+v, %v", page, err)
	}
	page, err = ix.Blobs(page[0].Hex, 1)
	if err != nil || len(page) != 1 || page[0].Hex != hexOf("bb") {
		t.Fatalf("second page: %+v, %v", page, err)
	}
	if page, _ := ix.Blobs(hexOf("bb"), 1); len(page) != 0 {
		t.Errorf("after the last blob: %+v", page)
	}
}

// Saved bytes are what dedup bought: every reference beyond the first of a
// blob would have been a copy of its own (OCI spec §9).
func TestBlobFigures(t *testing.T) {
	ix := seedBlobs(t)
	got, err := ix.BlobFigures()
	if err != nil {
		t.Fatal(err)
	}
	want := BlobFigures{Blobs: 2, Bytes: 1300, References: 4, SavedBytes: 2000}
	if got != want {
		t.Fatalf("BlobFigures = %+v, want %+v", got, want)
	}
	if empty, err := newIndex(t).BlobFigures(); err != nil || empty != (BlobFigures{}) {
		t.Errorf("an empty index: %+v, %v", empty, err)
	}
}

// The store total counts a blob once; each repo's figure counts it once per
// reference (OCI spec §6.1). max_size is held against the first.
func TestTotalSizeCountsABlobOnce(t *testing.T) {
	ix := seedBlobs(t)
	total, err := ix.TotalSize()
	if err != nil || total != 1000+300+1000+50 {
		t.Fatalf("TotalSize = %d, %v; want 2350", total, err)
	}
	aggregates, err := ix.Aggregates()
	if err != nil {
		t.Fatal(err)
	}
	bytes := map[string]int64{}
	for _, a := range aggregates {
		bytes[a.Repo] = a.Bytes
	}
	if bytes["docker"] != 1000+1000+300+1000 || bytes["ghcr"] != 1000 {
		t.Errorf("per-repo bytes = %v: each reference counts in its repo", bytes)
	}
}

func TestPlatforms(t *testing.T) {
	ix := newIndex(t)
	mustUpsert(t, ix,
		manifest("docker", "library/nginx", hexOf("01"), "linux/amd64"),
		manifest("docker", "library/nginx", hexOf("02"), "linux/arm64/v8"),
		manifest("docker", "library/redis", hexOf("03"), "linux/amd64"),
		// An index, or a manifest asked for by a client that never saw its
		// index: no platform, and not counted.
		manifest("docker", "library/nginx", hexOf("04"), ""),
		manifest("ghcr", "owner/tool", hexOf("05"), "linux/arm64/v8"),
	)
	got, err := ix.Platforms("docker")
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]int64{"linux/amd64": 2, "linux/arm64/v8": 1}; !reflect.DeepEqual(got, want) {
		t.Errorf("Platforms(docker) = %v, want %v", got, want)
	}
	if got, err := ix.Platforms("pypi"); err != nil || len(got) != 0 {
		t.Errorf("a repo without manifests: %v, %v", got, err)
	}
}

// The platform travels from the sidecar to the row, and back out of it.
func TestUpsertKeepsThePlatform(t *testing.T) {
	ix := newIndex(t)
	m := manifest("docker", "library/nginx", hexOf("01"), "linux/arm64/v8")
	mustUpsert(t, ix, m)
	got, ok, err := ix.Get(m.Repo, m.Upstream, m.Key)
	if err != nil || !ok || got != m {
		t.Fatalf("Get = %+v, %v, %v; want %+v", got, ok, err, m)
	}
}

// Rebuild counts references from the sidecars (OCI spec §6.4), so the index
// stays disposable: deleting it loses no reference count.
func TestRebuildCountsBlobReferences(t *testing.T) {
	st := newStore(t)
	ix := newIndex(t)
	body := "a layer two registries serve"
	for _, id := range []store.ID{
		{Repo: "docker", Upstream: "docker.io"},
		{Repo: "ghcr", Upstream: "ghcr.io"},
	} {
		tmp, err := st.TempFile()
		if err != nil {
			t.Fatal(err)
		}
		tmp.WriteString(body)
		m := &store.Meta{
			Kind: store.KindBlob, Name: "library/nginx", Size: int64(len(body)),
			SHA256: digest(body), ContentType: "application/octet-stream",
			FetchedAt: time.Now(), CheckedAt: time.Now(),
		}
		id.Key = "blobs/sha256/" + m.SHA256
		if err := st.Commit(context.Background(), id, tmp, m); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := ix.Rebuild(context.Background(), st, t0); err != nil || n != 2 {
		t.Fatalf("Rebuild = %d, %v; want two rows, one per reference", n, err)
	}
	blobs, err := ix.Blobs("", 0)
	if err != nil || len(blobs) != 1 || blobs[0].References != 2 || blobs[0].Hex != digest(body) {
		t.Fatalf("Blobs = %+v, %v", blobs, err)
	}
	if figures, _ := ix.BlobFigures(); figures.SavedBytes != int64(len(body)) {
		t.Errorf("saved bytes = %d, want %d", figures.SavedBytes, len(body))
	}
}

// An index written by step 1 has no platform column. Its objects table is
// dropped and rebuilt, the statistics are kept, and the index says it no
// longer describes the store until the rebuild has run.
func TestAStepOneIndexIsRebuilt(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	db, err := sql.Open("sqlite", dsn(path))
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`CREATE TABLE schema (name TEXT PRIMARY KEY, version INTEGER NOT NULL)`,
		`CREATE TABLE objects (repo TEXT NOT NULL, upstream TEXT NOT NULL, key TEXT NOT NULL,
		  kind TEXT NOT NULL, name TEXT NOT NULL DEFAULT '', size INTEGER NOT NULL, sha256 TEXT NOT NULL,
		  fetched_at INTEGER NOT NULL, last_access INTEGER NOT NULL, hits INTEGER NOT NULL DEFAULT 0,
		  PRIMARY KEY (repo, upstream, key)) WITHOUT ROWID`,
		`INSERT INTO objects (repo, upstream, key, kind, size, sha256, fetched_at, last_access) VALUES ('r', 'u', 'k', 'raw', 1, 'x', 1, 1)`,
		createStats,
		`INSERT INTO stats (repo, hour, hits) VALUES ('r', 1, 5)`,
		`INSERT INTO schema (name, version) VALUES ('objects', 1), ('stats', 1), ('objects_complete', 1)`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	db.Close()

	ix, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer ix.Close()
	if ix.Ready() || tableCount(t, ix, "objects") != 0 || tableCount(t, ix, "stats") != 1 {
		t.Fatalf("ready %v, objects %d, stats %d", ix.Ready(), tableCount(t, ix, "objects"), tableCount(t, ix, "stats"))
	}
	mustUpsert(t, ix, manifest("docker", "library/nginx", hexOf("01"), "linux/amd64"))
	if got, err := ix.Platforms("docker"); err != nil || got["linux/amd64"] != 1 {
		t.Errorf("the new table has no platform column: %v, %v", got, err)
	}
}

// Without an index the dedup figures are nothing, not an error: the callers
// ask Ready first (Late's rule for every query).
func TestLateAnswersNoBlobsWithoutAnIndex(t *testing.T) {
	st := newStore(t)
	dir := filepath.Join(t.TempDir(), "index.sqlite")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	l, _ := newLate(t, dir, st)
	l.Start(context.Background())
	blobs, err := l.Blobs("", 0)
	if err != nil || len(blobs) != 0 {
		t.Errorf("Blobs = %v, %v", blobs, err)
	}
	if figures, err := l.BlobFigures(); err != nil || figures != (BlobFigures{}) {
		t.Errorf("BlobFigures = %+v, %v", figures, err)
	}
	if platforms, err := l.Platforms("docker"); err != nil || len(platforms) != 0 {
		t.Errorf("Platforms = %v, %v", platforms, err)
	}
}

// Late hands the three queries to the index it holds.
func TestLateForwardsTheBlobQueries(t *testing.T) {
	st := newStore(t)
	l, _ := newLate(t, filepath.Join(t.TempDir(), FileName), st)
	l.Start(context.Background())
	eventually(t, "the index to open", func() bool { return l.get() != nil })
	if err := l.Upsert(ref("docker", "docker.io", hexOf("aa"), 10, t0)); err != nil {
		t.Fatal(err)
	}
	if err := l.Upsert(manifest("docker", "library/nginx", hexOf("01"), "linux/amd64")); err != nil {
		t.Fatal(err)
	}
	if blobs, err := l.Blobs("", 0); err != nil || len(blobs) != 1 {
		t.Errorf("Blobs = %v, %v", blobs, err)
	}
	if figures, err := l.BlobFigures(); err != nil || figures.Blobs != 1 {
		t.Errorf("BlobFigures = %+v, %v", figures, err)
	}
	if platforms, err := l.Platforms("docker"); err != nil || platforms["linux/amd64"] != 1 {
		t.Errorf("Platforms = %v, %v", platforms, err)
	}
}
