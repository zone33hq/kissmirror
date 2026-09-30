package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/audit"
	"github.com/zone33hq/kissmirror/internal/index"
	"github.com/zone33hq/kissmirror/internal/store"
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

// objectPath is where seedDataDir's objects live.
func objectPath(dir, key string) string {
	return filepath.Join(dir, "objects", "tools", "up", filepath.FromSlash(key))
}

func metaPath(dir, key string) string {
	return filepath.Join(dir, "meta", "tools", "up", filepath.FromSlash(key)) + ".json"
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
	// Audited in the data directory's log, as root on the host (auth spec
	// §8.2, fix wave M3): the command is the operator's own.
	recs, _, err := audit.ReadDir(context.Background(), filepath.Join(dir, "audit"), audit.Query{Action: audit.ActionIndexRebuild})
	if err != nil || len(recs) != 1 {
		t.Fatalf("index.rebuild records: %+v, %v", recs, err)
	}
	if r := recs[0]; r.Actor != "root" || r.ActorKind != "root" || r.Via != audit.ViaCLI || r.Result != audit.ResultOK || r.Detail["objects"] != float64(2) {
		t.Errorf("the record: %+v", r)
	}
	// And on the log stream, as serve's records are (fix wave N3): a copy
	// of the stream kept elsewhere sees every seq, with no gap where an
	// offline command wrote.
	if !strings.Contains(errs, `"msg":"audit"`) || !strings.Contains(errs, `"action":"index.rebuild"`) {
		t.Errorf("the record is not on the log stream: %q", errs)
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

func TestIndexRefusesARunningStore(t *testing.T) {
	dir := seedDataDir(t, "a")
	st, err := store.OpenFS(dir, store.FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	// All three commands touch what a running instance owns.
	for _, sub := range []string{"rebuild", "verify", "restamp"} {
		code, _, errs := runCLI("index", sub, "--data", dir, "--allow-case-insensitive-fs")
		if code != 1 || !strings.Contains(errs, "in use") {
			t.Errorf("index %s: code %d, stderr %q", sub, code, errs)
		}
	}
}

func TestIndexRefusesAnotherDirectory(t *testing.T) {
	for _, sub := range []string{"rebuild", "verify", "restamp"} {
		code, _, errs := runCLI("index", sub, "--data", t.TempDir())
		if code != 1 || !strings.Contains(errs, "not a KissMirror data directory") {
			t.Errorf("index %s: code %d, stderr %q", sub, code, errs)
		}
	}
}

func TestIndexUsage(t *testing.T) {
	for _, args := range [][]string{
		{"index"}, {"index", "frob"},
		{"index", "rebuild"}, {"index", "rebuild", "--data", "x", "extra"},
		{"index", "verify"}, {"index", "restamp"},
	} {
		if code, _, _ := runCLI(args...); code != 2 {
			t.Errorf("%v: code %d, want 2", args, code)
		}
	}
}

// breakStamp is what a restore by a backup tool that rounds timestamps does
// to every object it copies: the bytes are right, the modification time is
// not, and the store then serves nothing.
func breakStamp(t *testing.T, dir, key string) {
	t.Helper()
	rounded := time.Now().Add(-time.Hour).Truncate(time.Second)
	if err := os.Chtimes(objectPath(dir, key), rounded, rounded); err != nil {
		t.Fatal(err)
	}
}

func TestIndexVerifyFindsABrokenStamp(t *testing.T) {
	dir := seedDataDir(t, "a", "b/c")
	breakStamp(t, dir, "a")

	code, out, errs := runCLI("index", "verify", "--data", dir, "--allow-case-insensitive-fs")
	if code != 1 {
		t.Fatalf("code %d, want 1 when something is wrong; out %q, stderr %q", code, out, errs)
	}
	if !strings.Contains(out, "tools/up/a: the object does not carry its sidecar's modification time") {
		t.Errorf("out = %q", out)
	}
	if strings.Contains(out, "tools/up/b/c") {
		t.Errorf("the healthy object must not be reported: %q", out)
	}
	if !strings.Contains(out, "checked 2 sidecars: 1 with a wrong modification time") {
		t.Errorf("summary missing from %q", out)
	}
	for _, tool := range []string{"tar --format=posix", "rsync -a", "cp -a", "index restamp"} {
		if !strings.Contains(out, tool) {
			t.Errorf("the advice must name %s: %q", tool, out)
		}
	}
}

func TestIndexVerifyIsSilentOnAHealthyStore(t *testing.T) {
	dir := seedDataDir(t, "a", "b/c")
	code, out, errs := runCLI("index", "verify", "--data", dir, "--allow-case-insensitive-fs")
	if code != 0 {
		t.Fatalf("code %d, out %q, stderr %q", code, out, errs)
	}
	if out != "checked 2 sidecars: 0 with a wrong modification time, 0 of another size, 0 without an object\n"+
		"auth/: absent, no identity has been created here\naudit/: absent\n" {
		t.Errorf("out = %q", out)
	}
}

func TestIndexVerifyReportsASidecarWithoutAnObject(t *testing.T) {
	dir := seedDataDir(t, "a")
	if err := os.Remove(objectPath(dir, "a")); err != nil {
		t.Fatal(err)
	}
	code, out, _ := runCLI("index", "verify", "--data", dir, "--allow-case-insensitive-fs")
	if code != 1 || !strings.Contains(out, "tools/up/a: the sidecar has no object") {
		t.Fatalf("code %d, out %q", code, out)
	}
}

func TestIndexVerifyReportsAnObjectOfAnotherSize(t *testing.T) {
	dir := seedDataDir(t, "a")
	if err := os.WriteFile(objectPath(dir, "a"), []byte("longer than three"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, _ := runCLI("index", "verify", "--data", dir, "--allow-case-insensitive-fs")
	if code != 1 || !strings.Contains(out, "another size") {
		t.Fatalf("code %d, out %q", code, out)
	}
	// A restamp must not paper over it: only a fresh download can.
	code, out, _ = runCLI("index", "restamp", "--data", dir, "--allow-case-insensitive-fs")
	if code != 1 || !strings.Contains(out, "repaired 0") {
		t.Fatalf("code %d, out %q", code, out)
	}
}

func TestIndexRestampRepairsTheStamps(t *testing.T) {
	dir := seedDataDir(t, "a", "b/c")
	breakStamp(t, dir, "a")
	breakStamp(t, dir, "b/c")

	code, out, errs := runCLI("index", "restamp", "--data", dir, "--allow-case-insensitive-fs")
	if code != 0 {
		t.Fatalf("code %d, out %q, stderr %q", code, out, errs)
	}
	if !strings.Contains(out, "repaired 2") {
		t.Errorf("out = %q", out)
	}
	// The store serves them again: Stat is the check the read path makes.
	st, err := store.OpenFS(dir, store.FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"a", "b/c"} {
		if _, err := st.Stat(context.Background(), store.ID{Repo: "tools", Upstream: "up", Key: key}); err != nil {
			t.Errorf("%s is still not served: %v", key, err)
		}
	}
	// The lock goes before the next command asks for it.
	st.Close()
	if code, _, _ := runCLI("index", "verify", "--data", dir, "--allow-case-insensitive-fs"); code != 0 {
		t.Errorf("verify after restamp: code %d, want 0", code)
	}
}

func TestIndexVerifyIgnoresASidecarItCannotRead(t *testing.T) {
	dir := seedDataDir(t, "a")
	if err := os.WriteFile(metaPath(dir, "junk"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	// An unreadable sidecar, or one from a later version, is reconcile's
	// business, not this command's: it says nothing about a stamp.
	code, out, _ := runCLI("index", "verify", "--data", dir, "--allow-case-insensitive-fs")
	if code != 0 || !strings.Contains(out, "checked 1 sidecars") {
		t.Fatalf("code %d, out %q", code, out)
	}
}

// A blob has one file and many references, each with its own fetched_at
// (OCI spec §6.1): verify must find the file in blobs/ and must not read the
// references' different times as stamp faults, and restamp must not move the
// blob's time back and forth between them.
func TestIndexVerifyAndRestampUnderstandSharedBlobs(t *testing.T) {
	dir := t.TempDir()
	st, err := store.OpenFS(dir, store.FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	body := "a layer two registries serve"
	sum := sha256.Sum256([]byte(body))
	digest := hex.EncodeToString(sum[:])
	for i, id := range []store.ID{{Repo: "docker", Upstream: "docker.io"}, {Repo: "ghcr", Upstream: "ghcr.io"}} {
		tmp, _ := st.TempFile()
		tmp.WriteString(body)
		fetched := time.Now().Add(-time.Duration(i) * time.Hour)
		id.Key = "blobs/sha256/" + digest
		m := &store.Meta{
			Kind: store.KindBlob, URL: "https://up.example/v2/x/blobs/sha256:" + digest, Size: int64(len(body)),
			SHA256: digest, ContentType: "application/octet-stream", FetchedAt: fetched, CheckedAt: fetched,
		}
		if err := st.Commit(context.Background(), id, tmp, m); err != nil {
			t.Fatal(err)
		}
	}
	blob := st.BlobPath(digest)
	st.Close()
	before, err := os.Stat(blob)
	if err != nil {
		t.Fatal(err)
	}

	for _, sub := range []string{"verify", "restamp"} {
		code, out, errs := runCLI("index", sub, "--data", dir, "--allow-case-insensitive-fs")
		if code != 0 || !strings.Contains(out, "checked 2 sidecars: 0 with a wrong modification time, 0 of another size, 0 without an object") {
			t.Fatalf("index %s: code %d\n%s%s", sub, code, out, errs)
		}
	}
	if after, err := os.Stat(blob); err != nil || !after.ModTime().Equal(before.ModTime()) {
		t.Errorf("restamp moved the blob's time: %v, %v", after.ModTime(), err)
	}

	if err := os.Remove(blob); err != nil {
		t.Fatal(err)
	}
	code, out, _ := runCLI("index", "verify", "--data", dir, "--allow-case-insensitive-fs")
	if code != 1 || !strings.Contains(out, "2 without an object") {
		t.Fatalf("verify of references without their blob: code %d\n%s", code, out)
	}
}

// verify reports the parts of the data directory that are not a cache (auth
// spec §5.4): the identities and the audit log, with their record counts,
// so that an operator sees what a backup must hold.
func TestIndexVerifyReportsIdentitiesAndTheAuditLog(t *testing.T) {
	dir := seedDataDir(t, "a")
	for _, f := range []string{"users/alice.json", "users/bob.json", "groups/anonymous.json", "groups/admins.json", "tokens/3f9a0c21b7e4.json"} {
		p := filepath.Join(dir, "auth", f)
		os.MkdirAll(filepath.Dir(p), 0o700)
		os.WriteFile(p, []byte("{}"), 0o600)
	}
	os.MkdirAll(filepath.Join(dir, "auth", "service-accounts"), 0o700)
	os.MkdirAll(filepath.Join(dir, "audit"), 0o700)
	os.WriteFile(filepath.Join(dir, "audit", "2026-09-24.jsonl"), []byte("{}\n{}\n"), 0o600)
	os.WriteFile(filepath.Join(dir, "audit", "2026-09-25.jsonl"), []byte("{}\n"), 0o600)
	code, out, errs := runCLI("index", "verify", "--data", dir, "--allow-case-insensitive-fs")
	if code != 0 {
		t.Fatalf("code %d, out %q, stderr %q", code, out, errs)
	}
	for _, want := range []string{
		"auth/: 2 users, 0 service accounts, 2 groups, 1 tokens; back it up, it is not a cache\n",
		"audit/: 3 records in 2 daily files, 2026-09-24 to 2026-09-25; back it up, it is not a cache\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in\n%s", want, out)
		}
	}
}

// restamp hashes a hosted object before it stamps it (Plan P ruling R26):
// same-size bytes that are not the ones the sidecar describes, what an
// overwrite cut between its two renames leaves, stay undescribed and are
// reported; a hosted object that only lost its time is repaired.
func TestIndexRestampHashesHostedObjects(t *testing.T) {
	dir := t.TempDir()
	st, err := store.OpenFS(dir, store.FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("abc"))
	hosted := func(key string) store.ID { return store.ID{Repo: "tools", Upstream: store.HostedUpstream, Key: key} }
	for _, key := range []string{"good", "bad"} {
		tmp, _ := st.TempFile()
		tmp.WriteString("abc")
		now := time.Now()
		m := &store.Meta{Kind: store.KindRaw, Size: 3, SHA256: hex.EncodeToString(sum[:]), FetchedAt: now,
			Record: &store.Record{PublishedAt: now, PublishedBy: store.Publisher{Actor: "ci"}}}
		if err := st.Commit(context.Background(), hosted(key), tmp, m); err != nil {
			t.Fatal(err)
		}
	}
	st.Close()
	objects := filepath.Join(dir, "objects", "tools", store.HostedUpstream)
	old := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := os.Chtimes(filepath.Join(objects, "good"), old, old); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(objects, "bad"), []byte("xyz"), 0o600); err != nil {
		t.Fatal(err)
	}

	code, out, errs := runCLI("index", "restamp", "--data", dir, "--allow-case-insensitive-fs")
	if code != 1 {
		t.Fatalf("code %d, want 1: out %q, stderr %q", code, out, errs)
	}
	for _, want := range []string{
		"tools/_hosted/good: modification time set from the sidecar",
		"tools/_hosted/bad: the hosted object's bytes are not the ones its sidecar describes (sha256 " + func() string {
			s := sha256.Sum256([]byte("xyz"))
			return hex.EncodeToString(s[:])
		}(),
		"1 hosted objects whose bytes are not the ones their sidecar describes were left as they are",
		"repaired 1",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("out lacks %q:\n%s", want, out)
		}
	}
	st, err = store.OpenFS(dir, store.FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.Stat(context.Background(), hosted("good")); err != nil {
		t.Errorf("good is not served after restamp: %v", err)
	}
	if _, err := st.Stat(context.Background(), hosted("bad")); !errors.Is(err, store.ErrNotDescribed) {
		t.Errorf("bad was blessed: %v", err)
	}
}
