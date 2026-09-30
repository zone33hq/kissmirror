package index

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/store"
)

const hosted = store.HostedUpstream

// The literal the eviction queries spell out is the store's slot.
func TestHostedLiteralIsTheStoresSlot(t *testing.T) {
	if hostedUpstream != "'"+store.HostedUpstream+"'" {
		t.Fatalf("hostedUpstream = %s, store.HostedUpstream = %s", hostedUpstream, store.HostedUpstream)
	}
}

// seedHosted adds to seed's rows a hosted repo whose objects are the least
// recently read of the whole index, and a hosted object in a repo that also
// has proxy rows (a repo that was hosted and is now configured as a proxy).
func seedHosted(t *testing.T) *Index {
	t.Helper()
	ix := seed(t)
	old := t0.Add(-1000 * time.Hour)
	mustUpsert(t, ix,
		row("releases", hosted, "app/app-1.0.tgz", "raw", "", 7000, old),
		row("releases", hosted, "app/app-2.0.tgz", "raw", "", 9000, old.Add(time.Hour)),
		row("tools", hosted, "left-behind.bin", "raw", "", 11, old),
	)
	return ix
}

// No query cleanup evicts by returns a hosted row, however old (hosted spec
// §6.2): Unused for any repo, ProxyLRU over all of them.
func TestEvictionQueriesNeverReturnHostedRows(t *testing.T) {
	ix := seedHosted(t)
	for _, repo := range []string{"releases", "tools", "pypi"} {
		rows, err := ix.Unused(repo, t0.Add(1000*time.Hour), 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			if r.Hosted() {
				t.Errorf("Unused(%s) returned the hosted row %s", repo, r.Key)
			}
		}
	}
	lru, err := ix.ProxyLRU(0)
	if err != nil {
		t.Fatal(err)
	}
	if len(lru) != 5 {
		t.Fatalf("ProxyLRU: %v", keysOf(lru))
	}
	for _, r := range lru {
		if r.Hosted() {
			t.Errorf("ProxyLRU returned the hosted row %s", r.Key)
		}
	}
}

// ProxyLRU is served by the partial index, so that a store holding many
// hosted rows does not make every cleanup batch scan past them.
func TestProxyLRUUsesThePartialIndex(t *testing.T) {
	ix := seedHosted(t)
	rows, err := ix.r.Query(`EXPLAIN QUERY PLAN SELECT ` + rowColumns + ` FROM objects WHERE upstream <> ` + hostedUpstream + `
		ORDER BY last_access, repo, upstream, key LIMIT 10`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	if !strings.Contains(strings.Join(plan, "\n"), "objects_proxy_lru") {
		t.Fatalf("the plan does not use objects_proxy_lru:\n%s", strings.Join(plan, "\n"))
	}
}

// max_size is held against proxy bytes alone (Plan P ruling R4); the hosted
// bytes are counted per repo for their own gauge.
func TestProxyTotalSizeAndHostedTotals(t *testing.T) {
	ix := seedHosted(t)
	blob := "blobs/sha256/" + strings.Repeat("cd", 32)
	shared := "blobs/sha256/" + strings.Repeat("ef", 32)
	mustUpsert(t, ix,
		// A layer only proxies reference: counted once.
		row("docker", "hub", blob, "blob", "", 500, t0), row("ghcr", "ghcr", blob, "blob", "", 500, t0),
		// A layer a hosted repo references too: evicting the proxy's
		// reference frees nothing, so it is not counted.
		row("docker", "hub", shared, "blob", "", 800, t0), row("apps", hosted, shared, "blob", "", 800, t0),
	)
	proxy, err := ix.ProxyTotalSize()
	if err != nil || proxy != 53400+500 {
		t.Fatalf("ProxyTotalSize = %d, %v", proxy, err)
	}
	all, err := ix.TotalSize()
	if err != nil || all != 53400+500+800+7000+9000+11 {
		t.Fatalf("TotalSize = %d, %v", all, err)
	}
	totals, err := ix.HostedTotals()
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]int64{"releases": 16000, "tools": 11, "apps": 800}; !reflect.DeepEqual(totals, want) {
		t.Fatalf("HostedTotals = %v, want %v", totals, want)
	}
	if totals, err := newIndex(t).HostedTotals(); err != nil || len(totals) != 0 {
		t.Fatalf("an empty index: %v, %v", totals, err)
	}
}

// A hosted row carries its record's version, publication time, state and
// hold, and upserting it again replaces them whole (a yank, a release).
func TestRowFromMetaCarriesTheRecord(t *testing.T) {
	// Nanoseconds: keep_last ranks by it, and many files share a second.
	published := time.Date(2026, 9, 26, 10, 0, 0, 123456789, time.FixedZone("CEST", 7200))
	m := &store.Meta{Repo: "libs", Upstream: hosted, Key: "a/a-1.0.whl", Kind: store.KindFile, Name: "a", Size: 3,
		SHA256: strings.Repeat("ab", 32), FetchedAt: t0, Record: &store.Record{
			Version: "1.0", PublishedAt: published, PublishedBy: store.Publisher{Actor: "ci"},
			State: store.StateYanked, Hold: &store.Hold{By: "admin", At: t0, Reason: "incident 12"},
		}}
	r := RowFromMeta(m, t0)
	if r.Version != "1.0" || !r.PublishedAt.Equal(published) || r.PublishedAt.Location() != time.UTC ||
		r.State != store.StateYanked || r.Hold != "incident 12" || !r.Hosted() {
		t.Fatalf("row: %+v", r)
	}
	ix := newIndex(t)
	mustUpsert(t, ix, r)
	got, ok, err := ix.Get("libs", hosted, "a/a-1.0.whl")
	if err != nil || !ok || got.Version != "1.0" || !got.PublishedAt.Equal(published) || got.State != store.StateYanked || got.Hold != "incident 12" {
		t.Fatalf("Get: %+v, %v, %v", got, ok, err)
	}
	m.Record.State, m.Record.Hold = "", nil
	mustUpsert(t, ix, RowFromMeta(m, t0))
	if got, _, _ := ix.Get("libs", hosted, "a/a-1.0.whl"); got.State != "" || got.Hold != "" {
		t.Fatalf("after unyank and release: %+v", got)
	}
	// A proxy row has no record: its published_at reads back as zero.
	mustUpsert(t, ix, row("pypi", "pypi.org", "f", "file", "f", 1, t0))
	if got, _, _ := ix.Get("pypi", "pypi.org", "f"); !got.PublishedAt.IsZero() || got.Hosted() {
		t.Fatalf("proxy row: %+v", got)
	}
	rows, err := ix.HostedRows("libs", "", 0)
	if err != nil || len(rows) != 1 || rows[0].Key != "a/a-1.0.whl" {
		t.Fatalf("HostedRows: %+v, %v", rows, err)
	}
}

func TestPointersAndTombstones(t *testing.T) {
	ix := newIndex(t)
	at := t0.Add(time.Hour)
	for _, p := range []Pointer{
		{Repo: "apps", Kind: store.RecordTags, Scope: "web", Name: "v1", Target: "sha256:aa", SetAt: at, SetBy: "ci"},
		{Repo: "apps", Kind: store.RecordTags, Scope: "web", Name: "latest", Target: "sha256:aa", SetAt: at, SetBy: "ci"},
		{Repo: "apps", Kind: store.RecordTags, Scope: "api", Name: "v1", Target: "sha256:bb", SetAt: at, SetBy: "ci"},
		{Repo: "js", Kind: store.RecordDistTags, Scope: "@corp/lib", Name: "latest", Target: "1.0.0", SetAt: at, SetBy: "alice"},
	} {
		if err := ix.PutPointer(p); err != nil {
			t.Fatal(err)
		}
	}
	// Moving a tag replaces its row; its time keeps its nanoseconds.
	if err := ix.PutPointer(Pointer{Repo: "apps", Kind: store.RecordTags, Scope: "web", Name: "latest", Target: "sha256:cc", SetAt: at.Add(time.Hour + 7), SetBy: "bob"}); err != nil {
		t.Fatal(err)
	}
	names := func(ps []Pointer) []string {
		var out []string
		for _, p := range ps {
			out = append(out, p.Scope+":"+p.Name+"="+p.Target)
		}
		return out
	}
	all, err := ix.Pointers("apps", store.RecordTags, "")
	if err != nil || !reflect.DeepEqual(names(all), []string{"api:v1=sha256:bb", "web:latest=sha256:cc", "web:v1=sha256:aa"}) {
		t.Fatalf("Pointers: %v, %v", names(all), err)
	}
	web, _ := ix.Pointers("apps", store.RecordTags, "web")
	if len(web) != 2 || web[0].SetBy != "bob" || !web[0].SetAt.Equal(at.Add(time.Hour+7)) {
		t.Fatalf("web: %+v", web)
	}
	// A package's pointers are read bounded (Plan R final review I1): the
	// first limit by name.
	if one, err := ix.PackagePointers("apps", store.RecordTags, "web", 1); err != nil || !reflect.DeepEqual(names(one), []string{"web:latest=sha256:cc"}) {
		t.Fatalf("PackagePointers 1: %v, %v", names(one), err)
	}
	if many, err := ix.PackagePointers("apps", store.RecordTags, "web", 10); err != nil || !reflect.DeepEqual(names(many), []string{"web:latest=sha256:cc", "web:v1=sha256:aa"}) {
		t.Fatalf("PackagePointers 10: %v, %v", names(many), err)
	}
	to, err := ix.PointersTo("apps", store.RecordTags, "sha256:aa")
	if err != nil || !reflect.DeepEqual(names(to), []string{"web:v1=sha256:aa"}) {
		t.Fatalf("PointersTo: %v, %v", names(to), err)
	}
	if err := ix.DeletePointer("apps", store.RecordTags, "web", "v1"); err != nil {
		t.Fatal(err)
	}
	if err := ix.DeletePointer("apps", store.RecordTags, "web", "v1"); err != nil {
		t.Fatalf("a second delete: %v", err)
	}
	if to, _ := ix.PointersTo("apps", store.RecordTags, "sha256:aa"); len(to) != 0 {
		t.Fatalf("after delete: %v", names(to))
	}

	ts := Tombstone{Repo: "tools", Key: "dir/f.txt", DeletedAt: at, DeletedBy: "alice", SHA256: strings.Repeat("ab", 32), Reason: store.TombstoneDelete}
	if err := ix.PutTombstone(ts); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"a", "b", "c"} {
		if err := ix.PutTombstone(Tombstone{Repo: "tools", Key: k, DeletedAt: at, SHA256: ts.SHA256, Reason: store.TombstoneRetention}); err != nil {
			t.Fatal(err)
		}
	}
	got, ok, err := ix.GetTombstone("tools", "dir/f.txt")
	if err != nil || !ok || !reflect.DeepEqual(got, ts) {
		t.Fatalf("GetTombstone: %+v, %v, %v", got, ok, err)
	}
	if _, ok, _ := ix.GetTombstone("other", "dir/f.txt"); ok {
		t.Fatal("a tombstone of another repo")
	}
	page, err := ix.Tombstones("tools", "a", 2)
	if err != nil || len(page) != 2 || page[0].Key != "b" || page[1].Key != "c" {
		t.Fatalf("Tombstones: %+v, %v", page, err)
	}
	if err := ix.DeleteTombstone("tools", "dir/f.txt"); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := ix.GetTombstone("tools", "dir/f.txt"); ok {
		t.Fatal("DeleteTombstone left the row")
	}
}

// A pointers or tombstones table that is recreated makes the index
// incomplete, like the objects table: an empty table beside a complete flag
// would read as "no tags" or "every name is free" (Plan P ruling R12).
func TestARecreatedRecordsTableMakesTheIndexIncomplete(t *testing.T) {
	for _, change := range []string{
		`UPDATE schema SET version = 0 WHERE name = 'pointers'`,
		`UPDATE schema SET version = 0 WHERE name = 'tombstones'`,
		`DROP TABLE pointers`,
		`DROP TABLE tombstones`,
	} {
		ix := reopen(t, filepath.Join(t.TempDir(), FileName), func(ix *Index) {
			if _, err := ix.w.Exec(change); err != nil {
				t.Fatal(err)
			}
		})
		if ix.Ready() {
			t.Errorf("%s: the index is still ready", change)
		}
		if tableCount(t, ix, "objects") != 1 || tableCount(t, ix, "stats") != 1 {
			t.Errorf("%s: the other tables must survive", change)
		}
	}
	// And an objects table of step 2, or of Plan P (without state_reason
	// and summary), is dropped: objectsVersion is 4 (Plan Q ruling Q20).
	for _, v := range []int{2, 3} {
		ix := reopen(t, filepath.Join(t.TempDir(), FileName), func(ix *Index) {
			mustUpsert(t, ix, row("tools", hosted, "f", "raw", "", 1, t0))
			ix.w.Exec(`UPDATE schema SET version = ? WHERE name = 'objects'`, v)
		})
		if ix.Ready() || tableCount(t, ix, "objects") != 0 {
			t.Fatalf("an objects table of version %d must be rebuilt", v)
		}
	}
}

// Reset clears the three tables a rebuild fills.
func TestResetClearsRecords(t *testing.T) {
	ix := newIndex(t)
	mustUpsert(t, ix, row("tools", hosted, "f", "raw", "", 1, t0))
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(ix.PutPointer(Pointer{Repo: "apps", Kind: store.RecordTags, Scope: "web", Name: "v1", Target: "x", SetAt: t0}))
	must(ix.PutTombstone(Tombstone{Repo: "tools", Key: "g", DeletedAt: t0, SHA256: "x", Reason: "delete"}))
	must(ix.Reset())
	for _, table := range []string{"objects", "pointers", "tombstones"} {
		if n := tableCount(t, ix, table); n != 0 {
			t.Errorf("%s: %d rows after Reset", table, n)
		}
	}
}

func putHosted(t *testing.T, st *store.FS, id store.ID, body string, rec *store.Record) {
	t.Helper()
	tmp, err := st.TempFile()
	if err != nil {
		t.Fatal(err)
	}
	tmp.WriteString(body)
	sum := sha256.Sum256([]byte(body))
	m := &store.Meta{Kind: store.KindRaw, Size: int64(len(body)), SHA256: hex.EncodeToString(sum[:]),
		ContentType: "application/octet-stream", FetchedAt: time.Now(), Record: rec}
	if err := st.Commit(context.Background(), id, tmp, m); err != nil {
		t.Fatal(err)
	}
}

// Rebuild reads the hosted sidecars with their records, and records/ into
// the pointers and tombstones tables (hosted spec §11). A record that does
// not decode, or is filed under another key, is skipped.
func TestRebuildReadsHostedRecords(t *testing.T) {
	st := newStore(t)
	ctx := context.Background()
	putHosted(t, st, store.ID{Repo: "tools", Upstream: hosted, Key: "dir/f.txt"}, "hello",
		&store.Record{Package: "dir", PublishedAt: t0, PublishedBy: store.Publisher{Actor: "ci"}, Hold: &store.Hold{By: "a", At: t0, Reason: "keep"},
			State: store.StateYanked, StateReason: "broken build", StateAt: t0, StateBy: "admin",
			Summary: json.RawMessage(`{"requires_python": ">=3.9", "metadata_sha256": "ab"}`)})
	ts := &store.Tombstone{Repo: "tools", Key: "dir/old.txt", DeletedAt: t0, DeletedBy: store.Publisher{Actor: "alice"},
		SHA256: strings.Repeat("ab", 32), Reason: store.TombstoneDelete}
	p := &store.Pointer{Repo: "apps", Kind: store.RecordTags, Scope: "library/web", Name: "v1", Target: "sha256:aa", SetAt: t0, SetBy: store.Publisher{Actor: "ci"}}
	for _, rec := range []interface {
		Encode() ([]byte, error)
		RecordKey() string
	}{ts, p} {
		b, err := rec.Encode()
		if err != nil {
			t.Fatal(err)
		}
		if err := st.PutRecord(ctx, rec.RecordKey(), b); err != nil {
			t.Fatal(err)
		}
	}
	// A tombstone document filed under another key, and one that is no
	// tombstone at all.
	b, _ := ts.Encode()
	if err := st.PutRecord(ctx, store.TombstoneKey("tools", "elsewhere"), b); err != nil {
		t.Fatal(err)
	}
	if err := st.PutRecord(ctx, store.TombstoneKey("tools", "junk"), []byte(`{"repo":"tools"}`)); err != nil {
		t.Fatal(err)
	}
	ix := newIndex(t)
	n, err := ix.Rebuild(ctx, st, t0.Add(time.Hour))
	if err != nil || n != 1 || !ix.Ready() {
		t.Fatalf("Rebuild = %d, %v, ready %v", n, err, ix.Ready())
	}
	got, ok, _ := ix.Get("tools", hosted, "dir/f.txt")
	// The summary comes back compacted from the indented sidecar, escaped
	// as the sidecar holds it.
	if !ok || got.Hold != "keep" || !got.PublishedAt.Equal(t0) || got.State != store.StateYanked ||
		got.StateReason != "broken build" || got.Summary != `{"requires_python":"\u003e=3.9","metadata_sha256":"ab"}` {
		t.Fatalf("hosted row: %+v", got)
	}
	tomb, ok, _ := ix.GetTombstone("tools", "dir/old.txt")
	if !ok || tomb.DeletedBy != "alice" || tomb.Reason != store.TombstoneDelete || !tomb.DeletedAt.Equal(t0) {
		t.Fatalf("tombstone: %+v, %v", tomb, ok)
	}
	for _, k := range []string{"elsewhere", "junk"} {
		if _, ok, _ := ix.GetTombstone("tools", k); ok {
			t.Errorf("the record at %s was indexed", k)
		}
	}
	tags, _ := ix.Pointers("apps", store.RecordTags, "")
	if len(tags) != 1 || tags[0].Scope != "library/web" || tags[0].Target != "sha256:aa" || tags[0].SetBy != "ci" {
		t.Fatalf("pointers: %+v", tags)
	}
	// The records are still on disk: a rebuild never deletes.
	if _, err := os.Stat(filepath.Join(st.Root(), "records", "tools", "tombstones", "junk.json")); err != nil {
		t.Fatal(err)
	}
}

// A rebuild in batches reads records in batches too.
func TestRebuildRecordsInBatches(t *testing.T) {
	old := rebuildBatch
	rebuildBatch = 2
	t.Cleanup(func() { rebuildBatch = old })
	st := newStore(t)
	ctx := context.Background()
	for _, k := range []string{"a", "b", "c", "d", "e"} {
		ts := &store.Tombstone{Repo: "tools", Key: k, DeletedAt: t0, DeletedBy: store.Publisher{Actor: "x"}, SHA256: strings.Repeat("ab", 32), Reason: store.TombstoneRetention}
		b, _ := ts.Encode()
		if err := st.PutRecord(ctx, ts.RecordKey(), b); err != nil {
			t.Fatal(err)
		}
	}
	ix := newIndex(t)
	if _, err := ix.Rebuild(ctx, st, t0); err != nil {
		t.Fatal(err)
	}
	if n := tableCount(t, ix, "tombstones"); n != 5 {
		t.Fatalf("tombstones: %d", n)
	}
}

// Without an index the hosted queries answer empty and the record writes go
// nowhere, like Upsert: the record files are the truth, and a rebuild reads
// them back.
func TestLateHostedQueriesWithoutAnIndex(t *testing.T) {
	st := newStore(t)
	dir := filepath.Join(t.TempDir(), "index.sqlite")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	l, _ := newLate(t, dir, st)
	l.Start(context.Background())
	if rows, err := l.ProxyLRU(10); err != nil || len(rows) != 0 {
		t.Errorf("ProxyLRU: %v, %v", rows, err)
	}
	if n, err := l.ProxyTotalSize(); err != nil || n != 0 {
		t.Errorf("ProxyTotalSize: %d, %v", n, err)
	}
	if m, err := l.HostedTotals(); err != nil || len(m) != 0 {
		t.Errorf("HostedTotals: %v, %v", m, err)
	}
	if rows, err := l.HostedRows("tools", "", 0); err != nil || len(rows) != 0 {
		t.Errorf("HostedRows: %v, %v", rows, err)
	}
	if rows, err := l.HostedRowsBare("tools", "", 0); err != nil || len(rows) != 0 {
		t.Errorf("HostedRowsBare: %v, %v", rows, err)
	}
	if n, size, err := l.HostedPackageSize("tools", "a/-/"); err != nil || n != 0 || size != 0 {
		t.Errorf("HostedPackageSize: %d, %d, %v", n, size, err)
	}
	if err := l.PutPointer(Pointer{Repo: "a"}); err != nil {
		t.Errorf("PutPointer: %v", err)
	}
	if err := l.DeletePointer("a", "tags", "s", "n"); err != nil {
		t.Errorf("DeletePointer: %v", err)
	}
	if ps, err := l.Pointers("a", "tags", ""); err != nil || len(ps) != 0 {
		t.Errorf("Pointers: %v, %v", ps, err)
	}
	if ps, err := l.PointersTo("a", "tags", "x"); err != nil || len(ps) != 0 {
		t.Errorf("PointersTo: %v, %v", ps, err)
	}
	if ps, err := l.PackagePointers("a", "tags", "s", 10); err != nil || len(ps) != 0 {
		t.Errorf("PackagePointers: %v, %v", ps, err)
	}
	if err := l.PutTombstone(Tombstone{Repo: "a"}); err != nil {
		t.Errorf("PutTombstone: %v", err)
	}
	if err := l.DeleteTombstone("a", "k"); err != nil {
		t.Errorf("DeleteTombstone: %v", err)
	}
	if _, ok, err := l.GetTombstone("a", "k"); ok || err != nil {
		t.Errorf("GetTombstone: %v, %v", ok, err)
	}
	if ts, err := l.Tombstones("a", "", 0); err != nil || len(ts) != 0 {
		t.Errorf("Tombstones: %v, %v", ts, err)
	}
}

// With an index open, Late hands every hosted query to it.
func TestLateHostedQueriesWithAnIndex(t *testing.T) {
	st := newStore(t)
	putHosted(t, st, store.ID{Repo: "tools", Upstream: hosted, Key: "f"}, "abc",
		&store.Record{PublishedAt: t0, PublishedBy: store.Publisher{Actor: "ci"}})
	putObject(t, st, store.ID{Repo: "pypi", Upstream: "pypi.org", Key: "g"}, store.KindFile, "g", "abcd")
	l, _ := newLate(t, filepath.Join(t.TempDir(), FileName), st)
	l.Start(context.Background())
	deadline := time.Now().Add(10 * time.Second)
	for !l.Ready() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !l.Ready() {
		t.Fatal("the index did not fill")
	}
	if rows, _ := l.ProxyLRU(10); len(rows) != 1 || rows[0].Key != "g" {
		t.Errorf("ProxyLRU: %v", keysOf(rows))
	}
	if n, _ := l.ProxyTotalSize(); n != 4 {
		t.Errorf("ProxyTotalSize: %d", n)
	}
	if m, _ := l.HostedTotals(); !reflect.DeepEqual(m, map[string]int64{"tools": 3}) {
		t.Errorf("HostedTotals: %v", m)
	}
	if rows, _ := l.HostedRows("tools", "", 0); len(rows) != 1 {
		t.Errorf("HostedRows: %v", keysOf(rows))
	}
	if err := l.PutPointer(Pointer{Repo: "a", Kind: store.RecordTags, Scope: "s", Name: "n", Target: "x", SetAt: t0}); err != nil {
		t.Fatal(err)
	}
	if ps, _ := l.PointersTo("a", store.RecordTags, "x"); len(ps) != 1 {
		t.Errorf("PointersTo: %v", ps)
	}
	if ps, _ := l.Pointers("a", store.RecordTags, "s"); len(ps) != 1 {
		t.Errorf("Pointers: %v", ps)
	}
	if ps, _ := l.PackagePointers("a", store.RecordTags, "s", 1); len(ps) != 1 {
		t.Errorf("PackagePointers: %v", ps)
	}
	if err := l.DeletePointer("a", store.RecordTags, "s", "n"); err != nil {
		t.Fatal(err)
	}
	if err := l.PutTombstone(Tombstone{Repo: "a", Key: "k", DeletedAt: t0, SHA256: "x", Reason: "delete"}); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := l.GetTombstone("a", "k"); !ok {
		t.Error("GetTombstone: not found")
	}
	if ts, _ := l.Tombstones("a", "", 0); len(ts) != 1 {
		t.Errorf("Tombstones: %v", ts)
	}
	if err := l.DeleteTombstone("a", "k"); err != nil {
		t.Fatal(err)
	}
}

// HostedRowsBare reads what a caller that does not render needs of a
// package's rows, without their summaries (Plan R ruling R34): a summary is
// "{}" when it is a JSON object, "" otherwise. HostedPackageSize counts the
// rows under a prefix and their summaries' bytes, the package's size a
// publish is held to.
func TestBareHostedRowsAndPackageSize(t *testing.T) {
	ix := newIndex(t)
	hosted := store.HostedUpstream
	put := func(key, summary string) {
		r := row("js", hosted, key, "file", key, 1, t0)
		r.Version, r.SHA256, r.State, r.StateReason, r.Summary = "1.0.0", "ab", store.StateDeprecated, "old", summary
		mustUpsert(t, ix, r)
	}
	put("demo/-/demo-1.0.0.tgz", `{"description":"`+strings.Repeat("d", 1000)+`"}`)
	put("demo/-/demo-1.0.1.tgz", `["not","an","object"]`)
	put("demo/-/demo-1.0.2.tgz", `{not json`)
	put("demo-x/-/demo-x-1.0.0.tgz", `{"a":1}`)
	put("demo.js/-/demo.js-1.0.0.tgz", `{"b":2}`)
	rows, err := ix.HostedRowsBare("js", "demo/-/", 2)
	if err != nil || len(rows) != 2 {
		t.Fatalf("HostedRowsBare: %+v, %v", rows, err)
	}
	if r := rows[0]; r.Key != "demo/-/demo-1.0.0.tgz" || r.Summary != "{}" || r.SHA256 != "ab" || r.Version != "1.0.0" ||
		r.State != store.StateDeprecated || r.StateReason != "old" {
		t.Fatalf("row %+v", r)
	}
	if rows[1].Summary != "" {
		t.Fatalf("row %+v", rows[1])
	}
	var got []string
	rows, _ = ix.HostedRowsBare("js", "", 0)
	for _, r := range rows {
		got = append(got, r.Key+"="+r.Summary)
	}
	if want := []string{"demo-x/-/demo-x-1.0.0.tgz={}", "demo.js/-/demo.js-1.0.0.tgz={}", "demo/-/demo-1.0.0.tgz={}",
		"demo/-/demo-1.0.1.tgz=", "demo/-/demo-1.0.2.tgz="}; strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("rows %q", got)
	}
	n, size, err := ix.HostedPackageSize("js", "demo/-/")
	if err != nil || n != 3 || size != int64(len(`{"description":"`)+1000+2+len(`["not","an","object"]`)+len(`{not json`)) {
		t.Fatalf("HostedPackageSize: %d, %d, %v", n, size, err)
	}
	if n, size, err := ix.HostedPackageSize("js", "none/-/"); err != nil || n != 0 || size != 0 {
		t.Fatalf("HostedPackageSize of none: %d, %d, %v", n, size, err)
	}
	if _, _, err := ix.HostedPackageSize("js", ""); err == nil {
		t.Fatal("an empty prefix was counted")
	}
}

// HostedRowsContaining reads the rows of a prefix whose summary holds a
// substring, after a key, in key order (Plan S ruling S82).
func TestHostedRowsContaining(t *testing.T) {
	ix := newIndex(t)
	hosted := store.HostedUpstream
	put := func(key, summary string) {
		r := row("oci", hosted, key, "manifest", "app", 1, t0)
		r.Summary = summary
		mustUpsert(t, ix, r)
	}
	put("manifests/app/-/sha256/a", `{"subject":"x"}`)
	put("manifests/app/-/sha256/b", `{"subject":"y"}`)
	put("manifests/app/-/sha256/c", `{"subject":"x","annotations":{"k":"v"}}`)
	put("manifests/app/-/sha256/d", `{"subject":"x"}`)
	put("manifests/app2/-/sha256/e", `{"subject":"x"}`)
	keys := func(rows []Row) string {
		var out []string
		for _, r := range rows {
			out = append(out, r.Key[len(r.Key)-1:]+"="+r.Summary)
		}
		return strings.Join(out, " ")
	}
	rows, err := ix.HostedRowsContaining("oci", "manifests/app/-/", `"subject":"x"`, "", 2)
	if err != nil || keys(rows) != `a={"subject":"x"} c={"subject":"x","annotations":{"k":"v"}}` {
		t.Fatalf("first page %q %v", keys(rows), err)
	}
	rows, err = ix.HostedRowsContaining("oci", "manifests/app/-/", `"subject":"x"`, rows[1].Key, 2)
	if err != nil || keys(rows) != `d={"subject":"x"}` {
		t.Fatalf("second page %q %v", keys(rows), err)
	}
	if _, err := ix.HostedRowsContaining("oci", "", "x", "", 1); err == nil {
		t.Fatal("an empty prefix was read")
	}
}

// HostedNames pages through the distinct names of a repo's hosted rows
// under a prefix, in byte order (Plan S ruling S95).
func TestHostedNames(t *testing.T) {
	ix := newIndex(t)
	for _, k := range [][2]string{{"manifests/b/-/sha256/1", "b"}, {"manifests/b/-/sha256/2", "b"}, {"manifests/a/x/-/sha256/3", "a/x"},
		{"manifests/c/-/sha256/4", "c"}, {"blobs/sha256/5", ""}, {"other", "z"}} {
		mustUpsert(t, ix, row("oci", store.HostedUpstream, k[0], "manifest", k[1], 1, t0))
	}
	mustUpsert(t, ix, row("oci", "up", "manifests/y/-/sha256/6", "manifest", "y", 1, t0))
	names, err := ix.HostedNames("oci", "manifests/", "", 2)
	if err != nil || strings.Join(names, " ") != "a/x b" {
		t.Fatalf("first page %q %v", names, err)
	}
	names, err = ix.HostedNames("oci", "manifests/", "b", 2)
	if err != nil || strings.Join(names, " ") != "c" {
		t.Fatalf("second page %q %v", names, err)
	}
}
