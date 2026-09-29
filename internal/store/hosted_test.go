package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"syscall"
	"testing"
	"time"
)

var hostedFile = ID{Repo: "tools", Upstream: HostedUpstream, Key: "dir/f.txt"}

func sampleRecord() *Record {
	return &Record{
		Package:     "dir",
		PublishedAt: time.Date(2026, 9, 26, 10, 0, 0, 0, time.FixedZone("CEST", 2*3600)),
		PublishedBy: Publisher{Actor: "ci-bot", Token: "kmt_abc", IP: "10.0.0.7"},
	}
}

// putHosted commits body as a hosted object with a record.
func putHosted(t *testing.T, s *FS, id ID, body string, r *Record) *Meta {
	t.Helper()
	tmp, err := s.TempFile()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tmp.WriteString(body); err != nil {
		t.Fatal(err)
	}
	m := metaFor(body, KindRaw)
	m.Record = r
	if err := s.Commit(ctx, id, tmp, m); err != nil {
		t.Fatal(err)
	}
	return m
}

// The _hosted slot is the one upstream name an ID accepts that configuration
// refuses (hosted spec §5.1).
func TestHostedUpstreamIsAValidIDOnly(t *testing.T) {
	if err := hostedFile.Validate(); err != nil {
		t.Fatalf("a hosted ID: %v", err)
	}
	if !hostedFile.Hosted() || rawID("x").Hosted() {
		t.Fatal("Hosted() is wrong")
	}
	if err := ValidateUpstream(HostedUpstream); err == nil {
		t.Fatal("configuration must keep refusing _hosted as an upstream name")
	}
	for _, up := range []string{"_other", "_", "_Hosted"} {
		if err := (ID{Repo: "tools", Upstream: up, Key: "a"}).Validate(); err == nil {
			t.Errorf("upstream %q: want an error", up)
		}
	}
	if err := (ID{Repo: "tools", Upstream: HostedUpstream, Key: "../a"}).Validate(); err == nil {
		t.Error("a hosted ID still validates its key")
	}
}

// A hosted object is committed, opened, walked and restated with its record
// (hosted spec §5.2), and its times come back in UTC.
func TestHostedCommitKeepsItsRecord(t *testing.T) {
	s := newFS(t)
	r := sampleRecord()
	r.Format = json.RawMessage(`{"media_type":"text/plain"}`)
	putHosted(t, s, hostedFile, "hello", r)
	body, m := read(t, s, hostedFile)
	if body != "hello" || m.Record == nil {
		t.Fatalf("open: %q, %+v", body, m)
	}
	// The sidecar is indented, the format document with it.
	var format bytes.Buffer
	must(t, json.Compact(&format, m.Record.Format))
	if !m.Record.PublishedAt.Equal(r.PublishedAt) || m.Record.PublishedAt.Location() != time.UTC ||
		m.Record.PublishedBy != r.PublishedBy || m.Record.Package != "dir" || format.String() != `{"media_type":"text/plain"}` {
		t.Fatalf("record: %+v", m.Record)
	}
	b, err := os.ReadFile(s.metaPath(hostedFile))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"record": {`, `"published_by": {`, `"actor": "ci-bot"`, `"published_at": "2026-09-26T08:00:00Z"`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("sidecar lacks %s:\n%s", want, b)
		}
	}
	// No state and no hold: nothing of them is written.
	for _, absent := range []string{"state", "hold"} {
		if strings.Contains(string(b), absent) {
			t.Errorf("sidecar writes %s:\n%s", absent, b)
		}
	}
	var walked []*Meta
	must(t, s.Walk(ctx, func(m *Meta) error { walked = append(walked, m); return nil }))
	if len(walked) != 1 || walked[0].Record == nil || walked[0].Record.PublishedBy.Actor != "ci-bot" {
		t.Fatalf("walk: %+v", walked)
	}
	// A yank-like change of the record is a PutMeta.
	m.Record.State, m.Record.StateReason, m.Record.StateAt, m.Record.StateBy = StateYanked, "broken", time.Now(), "alice"
	m.Record.Hold = &Hold{By: "admin", At: time.Now(), Reason: "audit 2026"}
	must(t, s.PutMeta(ctx, hostedFile, m))
	got, err := s.Stat(ctx, hostedFile)
	if err != nil {
		t.Fatal(err)
	}
	if got.Record.State != StateYanked || got.Record.Hold == nil || got.Record.Hold.Reason != "audit 2026" {
		t.Fatalf("after PutMeta: %+v", got.Record)
	}
}

// Every hosted sidecar this version writes says who published it, and only
// a hosted sidecar has a record, in either direction.
func TestRecordBelongsToHostedObjectsOnly(t *testing.T) {
	s := newFS(t)
	tmp, err := s.TempFile()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Commit(ctx, hostedFile, tmp, metaFor("", KindRaw)); err == nil || !strings.Contains(err.Error(), "a hosted object needs a record") {
		t.Fatalf("a hosted commit without a record: %v", err)
	}
	m := sampleMeta()
	m.Record = sampleRecord()
	if _, err := m.Encode(); err == nil || !strings.Contains(err.Error(), "only a hosted object has a record") {
		t.Fatalf("a proxy sidecar with a record: %v", err)
	}
	b, _ := json.Marshal(m)
	if _, err := DecodeMeta(b); err == nil {
		t.Fatal("DecodeMeta accepted a proxy sidecar with a record")
	}
}

func hostedMeta() *Meta {
	m := sampleMeta()
	m.Upstream, m.Key, m.Kind, m.Name = HostedUpstream, "dir/f.txt", KindRaw, ""
	m.Record = sampleRecord()
	return m
}

func TestRecordValidation(t *testing.T) {
	long := strings.Repeat("x", 2000)
	breakers := map[string]func(*Record){
		"published_at":      func(r *Record) { r.PublishedAt = time.Time{} },
		"actor":             func(r *Record) { r.PublishedBy.Actor = "" },
		"long actor":        func(r *Record) { r.PublishedBy.Actor = long },
		"long version":      func(r *Record) { r.Version = long },
		"long reason":       func(r *Record) { r.State, r.StateReason = StateYanked, long+long },
		"bad utf-8":         func(r *Record) { r.Version = "\xff" },
		"malformed state":   func(r *Record) { r.State = "Yanked!" },
		"hold without why":  func(r *Record) { r.Hold = &Hold{By: "a", At: time.Now()} },
		"hold without who":  func(r *Record) { r.Hold = &Hold{At: time.Now(), Reason: "x"} },
		"hold without when": func(r *Record) { r.Hold = &Hold{By: "a", Reason: "x"} },
		"huge format":       func(r *Record) { r.Format = json.RawMessage(`"` + strings.Repeat("x", MaxRecordFormat) + `"`) },
		"huge summary": func(r *Record) {
			r.Summary = json.RawMessage(`{"a":"` + strings.Repeat("x", MaxRecordSummaryNPM) + `"}`)
		},
		// Every < becomes \u003c in the sidecar: 78 KB past 64 KiB.
		"summary escaped past its bound": func(r *Record) {
			r.Summary = json.RawMessage(`{"a":"` + strings.Repeat("<", MaxRecordSummaryNPM/5) + `"}`)
		},
		"summary not an object": func(r *Record) { r.Summary = json.RawMessage(`["requires_python"]`) },
		"summary null":          func(r *Record) { r.Summary = json.RawMessage(`null`) },
		"summary not JSON":      func(r *Record) { r.Summary = json.RawMessage(`{"a":`) },
		// Encode is strict where decoding is not.
		"unknown state":        func(r *Record) { r.State = "quarantined" },
		"reason without state": func(r *Record) { r.StateReason = "why" },
	}
	for name, breakIt := range breakers {
		m := hostedMeta()
		breakIt(m.Record)
		if _, err := m.Encode(); err == nil {
			t.Errorf("%s: Encode must fail", name)
		}
	}
	m := hostedMeta()
	m.Record.State, m.Record.StateReason = StateDeprecated, "use 2.x"
	if _, err := m.Encode(); err != nil {
		t.Fatal(err)
	}
}

// A record's summary (Plan Q ruling Q20) travels with the sidecar, and a
// sidecar with the largest format document and summary this version writes
// is read back whole (Plan Q ruling Q19): the sidecar is written indented,
// which indents the documents too, and their bounds are the compacted
// sizes.
func TestRecordSummaryAndLargestFormat(t *testing.T) {
	s := newFS(t)
	r := sampleRecord()
	r.Format = json.RawMessage(`"` + strings.Repeat("x", MaxRecordFormat-2) + `"`)
	r.Summary = json.RawMessage(`{"a":"` + strings.Repeat("y", MaxRecordSummary-8) + `"}`)
	if len(r.Format) != MaxRecordFormat || len(r.Summary) != MaxRecordSummary {
		t.Fatalf("the test's documents: %d, %d", len(r.Format), len(r.Summary))
	}
	putHosted(t, s, hostedFile, "kept", r)
	got, err := s.Stat(ctx, hostedFile)
	if err != nil {
		t.Fatal(err)
	}
	var summary bytes.Buffer
	must(t, json.Compact(&summary, got.Record.Summary))
	if string(got.Record.Format) != string(r.Format) || summary.String() != string(r.Summary) {
		t.Fatalf("read back %d and %d bytes", len(got.Record.Format), summary.Len())
	}
}

// The summary bound is the format's (Plan R ruling R5): a sidecar carries
// npm's render slice of up to 64 KiB, and SummaryOver holds a summary to a
// format's bound as the sidecar measures it, escaped.
func TestNPMSummaryAndSummaryOver(t *testing.T) {
	s := newFS(t)
	r := sampleRecord()
	r.Summary = json.RawMessage(`{"a":"` + strings.Repeat("y", MaxRecordSummaryNPM-8) + `"}`)
	putHosted(t, s, hostedFile, "kept", r)
	got, err := s.Stat(ctx, hostedFile)
	if err != nil {
		t.Fatal(err)
	}
	var summary bytes.Buffer
	must(t, json.Compact(&summary, got.Record.Summary))
	if summary.String() != string(r.Summary) {
		t.Fatalf("read back %d bytes", summary.Len())
	}
	for _, c := range []struct {
		doc  string
		max  int
		over bool
	}{
		{`{"a":"` + strings.Repeat("x", MaxRecordSummary-8) + `"}`, MaxRecordSummary, false},
		{`{"a":"` + strings.Repeat("x", MaxRecordSummary-7) + `"}`, MaxRecordSummary, true},
		{`{"a":"` + strings.Repeat("<", 200) + `"}`, MaxRecordSummary, true},
		{`{"a":"` + strings.Repeat("<", 200) + `"}`, MaxRecordSummaryNPM, false},
		{`{"a": 1,` + "\n" + ` "b": 2}`, 13, false},
	} {
		if got := SummaryOver(json.RawMessage(c.doc), c.max); got != c.over {
			t.Errorf("%.40s… of %d bytes against %d: over %v, want %v", c.doc, len(c.doc), c.max, got, c.over)
		}
	}
}

// A later version may add a state: decoding accepts any well-formed one, so
// that this version does not find such a hosted sidecar unreadable.
func TestDecodeAcceptsAnUnknownState(t *testing.T) {
	m := hostedMeta()
	b, err := m.Encode()
	if err != nil {
		t.Fatal(err)
	}
	b = []byte(strings.Replace(string(b), `"record": {`, `"record": {"state": "quarantined",`, 1))
	got, err := DecodeMeta(b)
	if err != nil {
		t.Fatalf("an unknown state: %v", err)
	}
	if got.Record.State != "quarantined" {
		t.Fatalf("state: %q", got.Record.State)
	}
}

// Orphans marks what belongs to a hosted repo, so that reconcile can report
// its sidecars without objects as data loss instead of removing them (hosted
// spec §11). A healthy hosted pair is never reported.
func TestOrphansMarkHostedFiles(t *testing.T) {
	s := newFS(t)
	putHosted(t, s, hostedFile, "kept", sampleRecord())
	putHosted(t, s, ID{Repo: "tools", Upstream: HostedUpstream, Key: "lost"}, "x", sampleRecord())
	putHosted(t, s, ID{Repo: "tools", Upstream: HostedUpstream, Key: "crashed"}, "x", sampleRecord())
	put(t, s, rawID("proxy-lost"), "x")
	must(t, os.Remove(s.objectPath(ID{Repo: "tools", Upstream: HostedUpstream, Key: "lost"})))
	must(t, os.Remove(s.metaPath(ID{Repo: "tools", Upstream: HostedUpstream, Key: "crashed"})))
	must(t, os.Remove(s.objectPath(rawID("proxy-lost"))))
	got := map[string]Orphan{}
	_, err := s.Orphans(ctx, 0, func(o Orphan) error {
		rel, _ := filepath.Rel(s.Root(), o.Path)
		got[filepath.ToSlash(rel)] = o
		return nil
	})
	must(t, err)
	want := map[string]Orphan{
		"meta/tools/_hosted/lost.json":  {Reason: ReasonNoObject, Hosted: true, ID: ID{Repo: "tools", Upstream: HostedUpstream, Key: "lost"}},
		"objects/tools/_hosted/crashed": {Reason: ReasonNoSidecar, Hosted: true, ID: ID{Repo: "tools", Upstream: HostedUpstream, Key: "crashed"}},
		"meta/tools/up/proxy-lost.json": {Reason: ReasonNoObject, Hosted: false},
	}
	if len(got) != len(want) {
		t.Fatalf("orphans: %+v", got)
	}
	for path, w := range want {
		if g := got[path]; g.Reason != w.Reason || g.Hosted != w.Hosted || g.ID != w.ID {
			t.Errorf("%s: %+v, want %+v", path, g, w)
		}
	}
	if body, _ := read(t, s, hostedFile); body != "kept" {
		t.Fatal("the healthy hosted object changed")
	}
}

// records/ is not a tree of orphans: Orphans never visits it, even a file
// there that is no record, and RemoveOrphan refuses any path in it (hosted
// spec §5.1).
func TestRecordsAreNeverOrphans(t *testing.T) {
	s := newFS(t)
	key := TombstoneKey("tools", "dir/f.txt")
	must(t, s.PutRecord(ctx, key, tombstoneDoc(t, "tools", "dir/f.txt")))
	junk := filepath.Join(s.Root(), "records", "tools", "junk")
	must(t, os.WriteFile(junk, []byte("x"), 0o600))
	age(t, junk)
	age(t, s.recordPath(key))
	if found := orphans(t, s, 0); len(found) != 0 {
		t.Fatalf("orphans in records/: %v", found)
	}
	for _, path := range []string{s.recordPath(key), junk} {
		if err := s.RemoveOrphan(ctx, Orphan{Path: path}); err == nil || !strings.Contains(err.Error(), "outside the store") {
			t.Errorf("RemoveOrphan(%s): %v", path, err)
		}
	}
	if _, err := s.GetRecord(ctx, key); err != nil {
		t.Fatalf("the tombstone went: %v", err)
	}
}

func tombstoneDoc(t *testing.T, repo, key string) []byte {
	t.Helper()
	ts := &Tombstone{Repo: repo, Key: key, DeletedAt: time.Now(), DeletedBy: Publisher{Actor: "alice"},
		SHA256: strings.Repeat("ab", 32), Reason: TombstoneDelete}
	b, err := ts.Encode()
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestRecordKeys(t *testing.T) {
	for _, c := range []struct {
		key, repo, kind, rest string
	}{
		{"tools/tombstones/dir/f.txt.json", "tools", RecordTombstones, "dir/f.txt"},
		{"tools/tombstones/a.json", "tools", RecordTombstones, "a"},
		{"apps/tags/library/nginx/v1.2.json", "apps", RecordTags, "library/nginx/v1.2"},
		{"js/dist-tags/@corp/lib/latest.json", "js", RecordDistTags, "@corp/lib/latest"},
	} {
		repo, kind, rest, err := ParseRecordKey(c.key)
		if err != nil || repo != c.repo || kind != c.kind || rest != c.rest {
			t.Errorf("ParseRecordKey(%q) = %q, %q, %q, %v", c.key, repo, kind, rest, err)
		}
	}
	if got := TombstoneKey("tools", "dir/f.txt"); got != "tools/tombstones/dir/f.txt.json" {
		t.Errorf("TombstoneKey: %q", got)
	}
	if got := PointerKey("js", RecordDistTags, "@corp/lib", "latest"); got != "js/dist-tags/@corp/lib/latest.json" {
		t.Errorf("PointerKey: %q", got)
	}
	for _, bad := range []string{
		"", "tools", "tools/tombstones", "tools/tombstones/a", "tools/tombstones/.json", "tools/other/a.json",
		"Tools/tombstones/a.json", "tools/tombstones/../a.json", "tools/tombstones//a.json", "/tools/tombstones/a.json",
		"tools/tags/latest.json", "tools/dist-tags/latest.json", "tools/tombstones/a\\b.json", "tools/tombstones/a\x00.json",
		"tools/tombstones/" + strings.Repeat("a", 251) + ".json",
	} {
		if err := ValidateRecordKey(bad); !errors.Is(err, ErrInvalidRecordKey) {
			t.Errorf("ValidateRecordKey(%q): %v", bad, err)
		}
	}
}

// PutRecord, GetRecord and DeleteRecord round trip; a record replaces the one
// of its key; a delete of nothing is not an error and prunes what it empties.
func TestRecordsRoundTrip(t *testing.T) {
	s := newFS(t)
	key := PointerKey("apps", RecordTags, "library/nginx", "v1")
	if _, err := s.GetRecord(ctx, key); !errors.Is(err, ErrNotFound) {
		t.Fatalf("an absent record: %v", err)
	}
	must(t, s.PutRecord(ctx, key, []byte(`{"target":"a"}`)))
	must(t, s.PutRecord(ctx, key, []byte(`{"target":"b"}`)))
	b, err := s.GetRecord(ctx, key)
	if err != nil || string(b) != `{"target":"b"}` {
		t.Fatalf("GetRecord: %q, %v", b, err)
	}
	if fi, err := os.Stat(s.recordPath(key)); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode: %v, %v", fi, err)
	}
	must(t, s.DeleteRecord(ctx, key))
	must(t, s.DeleteRecord(ctx, key))
	if _, err := s.GetRecord(ctx, key); !errors.Is(err, ErrNotFound) {
		t.Fatalf("after delete: %v", err)
	}
	if entries, _ := os.ReadDir(filepath.Join(s.Root(), "records")); len(entries) != 0 {
		t.Fatalf("the delete left directories: %v", entries)
	}
	if entries, _ := os.ReadDir(filepath.Join(s.Root(), "tmp")); len(entries) != 0 {
		t.Fatalf("temporary files left: %v", entries)
	}
	for name, doc := range map[string][]byte{
		"not json":  []byte("{"),
		"too large": []byte(`"` + strings.Repeat("x", MaxRecord) + `"`),
	} {
		if err := s.PutRecord(ctx, key, doc); err == nil {
			t.Errorf("%s: PutRecord must fail", name)
		}
	}
	if err := s.PutRecord(ctx, "tools/../x.json", []byte("{}")); !errors.Is(err, ErrInvalidRecordKey) {
		t.Errorf("a bad key: %v", err)
	}
	if entries, _ := os.ReadDir(filepath.Join(s.Root(), "records")); len(entries) != 0 {
		t.Fatalf("refused writes left files: %v", entries)
	}
}

// A record whose path is a directory is a conflict, as for objects, and the
// failed write leaves nothing behind.
func TestPutRecordConflict(t *testing.T) {
	s := newFS(t)
	must(t, s.PutRecord(ctx, TombstoneKey("tools", "a.json/b"), []byte("{}")))
	err := s.PutRecord(ctx, TombstoneKey("tools", "a"), []byte("{}"))
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("got %v, want a conflict", err)
	}
	if entries, _ := os.ReadDir(filepath.Join(s.Root(), "tmp")); len(entries) != 0 {
		t.Fatalf("temporary files left: %v", entries)
	}
}

// The two halves of a file-and-directory pair in records/, in both orders
// (review I3): RecordConflict names the conflict before anything is written;
// a directory where a record would be reads as no record, and a delete of
// it is an error rather than a removal that did not happen.
func TestRecordConflictBothOrders(t *testing.T) {
	s := newFS(t)
	a, ab := TombstoneKey("tools", "a"), TombstoneKey("tools", "a.json/b")
	for _, key := range []string{a, ab, TombstoneKey("tools", "c")} {
		if err := s.RecordConflict(ctx, key); err != nil {
			t.Errorf("%s in an empty tree: %v", key, err)
		}
	}

	// "a.json/b" first: a directory a.json where the record of "a" goes.
	must(t, s.PutRecord(ctx, ab, []byte("{}")))
	if err := s.RecordConflict(ctx, a); !errors.Is(err, ErrConflict) {
		t.Errorf("a directory where the record goes: %v", err)
	}
	if err := s.RecordConflict(ctx, ab); err != nil {
		t.Errorf("a record that is there is no conflict: %v", err)
	}
	if _, err := s.GetRecord(ctx, a); !errors.Is(err, ErrNotFound) {
		t.Errorf("a directory read as a record: %v", err)
	}
	if err := s.DeleteRecord(ctx, a); !errors.Is(err, ErrConflict) {
		t.Errorf("a delete of a directory: %v", err)
	}
	if _, err := s.GetRecord(ctx, ab); err != nil {
		t.Errorf("the record under the directory: %v", err)
	}
	must(t, s.DeleteRecord(ctx, ab))

	// "a" first: a record file a.json where a directory of "a.json/b" goes.
	must(t, s.PutRecord(ctx, a, []byte("{}")))
	if err := s.RecordConflict(ctx, ab); !errors.Is(err, ErrConflict) {
		t.Errorf("a record file where a directory goes: %v", err)
	}
	if _, err := s.GetRecord(ctx, ab); !errors.Is(err, ErrNotFound) {
		t.Errorf("a record under a file: %v", err)
	}
	if err := s.RecordConflict(ctx, "tools/../x.json"); !errors.Is(err, ErrInvalidRecordKey) {
		t.Errorf("a bad key: %v", err)
	}
}

// WalkRecords visits every record in key order and nothing else: a file
// whose name is no record key, a symbolic link and an oversized file are
// skipped.
func TestWalkRecords(t *testing.T) {
	s := newFS(t)
	keys := []string{
		PointerKey("apps", RecordTags, "library/nginx", "v1"),
		TombstoneKey("tools", "b"),
		TombstoneKey("tools", "a/deep/file"),
	}
	for _, k := range keys {
		must(t, s.PutRecord(ctx, k, []byte(`{"k":"`+k+`"}`)))
	}
	root := filepath.Join(s.Root(), "records")
	must(t, os.WriteFile(filepath.Join(root, "tools", "stray.txt"), []byte("x"), 0o600))
	must(t, os.WriteFile(filepath.Join(root, "tools", "tombstones", "big.json"), make([]byte, MaxRecord+1), 0o600))
	must(t, os.Symlink(s.recordPath(keys[1]), filepath.Join(root, "tools", "tombstones", "link.json")))
	var got []string
	must(t, s.WalkRecords(ctx, func(key string, doc []byte) error {
		if string(doc) != `{"k":"`+key+`"}` {
			t.Errorf("%s: %q", key, doc)
		}
		got = append(got, key)
		return nil
	}))
	want := slices.Clone(keys)
	slices.Sort(want)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("walk: %v, want %v", got, want)
	}
	stop := errors.New("stop")
	if err := s.WalkRecords(ctx, func(string, []byte) error { return stop }); !errors.Is(err, stop) {
		t.Fatalf("the callback's error: %v", err)
	}
}

func TestTombstoneAndPointerDocuments(t *testing.T) {
	ts := &Tombstone{Repo: "tools", Key: "dir/f.txt", DeletedAt: time.Now(), DeletedBy: Publisher{Actor: "alice", Token: "kmt_x"},
		SHA256: strings.Repeat("0f", 32), Reason: TombstoneRetention}
	b, err := ts.Encode()
	if err != nil {
		t.Fatal(err)
	}
	back, err := DecodeTombstone(b)
	if err != nil || back.Key != ts.Key || back.Reason != ts.Reason || !back.DeletedAt.Equal(ts.DeletedAt) || back.RecordKey() != "tools/tombstones/dir/f.txt.json" {
		t.Fatalf("tombstone: %+v, %v", back, err)
	}
	for name, breakIt := range map[string]func(*Tombstone){
		"repo": func(t *Tombstone) { t.Repo = "Bad" }, "key": func(t *Tombstone) { t.Key = "../x" },
		"when": func(t *Tombstone) { t.DeletedAt = time.Time{} }, "who": func(t *Tombstone) { t.DeletedBy.Actor = "" },
		"sha256": func(t *Tombstone) { t.SHA256 = "x" }, "reason": func(t *Tombstone) { t.Reason = "gone" },
	} {
		c := *ts
		breakIt(&c)
		if _, err := c.Encode(); err == nil {
			t.Errorf("tombstone %s: Encode must fail", name)
		}
	}

	p := &Pointer{Repo: "js", Kind: RecordDistTags, Scope: "@corp/lib", Name: "latest", Target: "1.2.0", SetAt: time.Now(), SetBy: Publisher{Actor: "ci"}}
	b, err = p.Encode()
	if err != nil {
		t.Fatal(err)
	}
	pb, err := DecodePointer(b)
	if err != nil || pb.Target != "1.2.0" || pb.RecordKey() != "js/dist-tags/@corp/lib/latest.json" {
		t.Fatalf("pointer: %+v, %v", pb, err)
	}
	for name, breakIt := range map[string]func(*Pointer){
		"kind": func(p *Pointer) { p.Kind = RecordTombstones }, "scope": func(p *Pointer) { p.Scope = "" },
		"name": func(p *Pointer) { p.Name = "a/b" }, "target": func(p *Pointer) { p.Target = "" },
		"when": func(p *Pointer) { p.SetAt = time.Time{} }, "who": func(p *Pointer) { p.SetBy.Actor = "" },
		"repo": func(p *Pointer) { p.Repo = "v2/x" },
	} {
		c := *p
		breakIt(&c)
		if _, err := c.Encode(); err == nil {
			t.Errorf("pointer %s: Encode must fail", name)
		}
	}
}

// A hosted commit renames the object before the sidecar (Plan P ruling
// R24): when the sidecar cannot be written, a first publish leaves nothing,
// and an overwrite leaves the new bytes under the old sidecar, which does not
// describe them, even when both uploads have one size and one stamp.
func TestHostedCommitRenamesTheObjectFirst(t *testing.T) {
	s := newFS(t)
	stage := func(body string) *os.File {
		tmp, err := s.TempFile()
		must(t, err)
		_, err = tmp.WriteString(body)
		must(t, err)
		return tmp
	}
	// No sidecar can be renamed into place while the fault stands; objects/
	// is untouched. A fault, not a read-only directory: root, which the
	// Linux race run uses, ignores permissions.
	blockSidecars := func() func() {
		s.fault = func(op, path string) error {
			if op == "sidecar" {
				return syscall.EIO
			}
			return nil
		}
		return func() { s.fault = nil }
	}

	first := ID{Repo: "tools", Upstream: HostedUpstream, Key: "dir/first.bin"}
	tmp := stage("one")
	m := metaFor("one", KindRaw)
	m.Record = sampleRecord()
	unblock := blockSidecars()
	err := s.Commit(ctx, first, tmp, m)
	unblock()
	if err == nil {
		t.Fatal("a commit without its sidecar succeeded")
	}
	for _, p := range []string{s.objectPath(first), s.metaPath(first)} {
		if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("a failed first publish left %s: %v", p, err)
		}
	}

	v1 := putHosted(t, s, hostedFile, "v1-bytes", sampleRecord())
	tmp = stage("v2-bytes") // the same size
	m = metaFor("v2-bytes", KindRaw)
	m.Record = sampleRecord()
	m.FetchedAt = v1.FetchedAt // and the same stamp: ownStamp must move it
	unblock = blockSidecars()
	err = s.Commit(ctx, hostedFile, tmp, m)
	unblock()
	if err == nil {
		t.Fatal("an overwrite without its sidecar succeeded")
	}
	got, err := s.Stat(ctx, hostedFile)
	if !errors.Is(err, ErrNotDescribed) {
		t.Fatalf("the new bytes under the old sidecar: %v, want ErrNotDescribed", err)
	}
	if got == nil || got.SHA256 != v1.SHA256 {
		t.Fatalf("Stat with ErrNotDescribed returns the old sidecar: %+v", got)
	}
	if _, _, err := s.Open(ctx, hostedFile); !errors.Is(err, ErrNotFound) {
		t.Fatalf("the new bytes are served under the old sidecar: %v", err)
	}
	if b, _ := os.ReadFile(s.objectPath(hostedFile)); string(b) != "v2-bytes" {
		t.Fatalf("the object holds %q", b)
	}

	// The overwrite, retried, lands whole.
	tmp = stage("v2-bytes")
	m = metaFor("v2-bytes", KindRaw)
	m.Record = sampleRecord()
	must(t, s.Commit(ctx, hostedFile, tmp, m))
	if body, got := read(t, s, hostedFile); body != "v2-bytes" || got.SHA256 != m.SHA256 {
		t.Fatalf("after the retry: %q %+v", body, got)
	}
}

// A hosted delete removes the sidecar before the object (the commit's order
// reversed): a failure in between leaves an object without a sidecar, never
// a sidecar without its object that reconcile would report as lost.
func TestHostedDeleteRemovesTheSidecarFirst(t *testing.T) {
	s := newFS(t)
	putHosted(t, s, hostedFile, "gone", sampleRecord())
	object := s.objectPath(hostedFile)
	s.fault = func(op, path string) error {
		if op == "remove" && path == object {
			return syscall.EIO
		}
		return nil
	}
	err := s.Delete(ctx, hostedFile)
	s.fault = nil
	if err == nil {
		t.Fatal("the delete could not remove the object and succeeded")
	}
	if _, err := os.Lstat(s.metaPath(hostedFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the sidecar is still there: %v", err)
	}
	var reasons []string
	_, err = s.Orphans(ctx, 0, func(o Orphan) error { reasons = append(reasons, o.Reason); return nil })
	must(t, err)
	if !slices.Equal(reasons, []string{ReasonNoSidecar}) {
		t.Fatalf("orphans after the failed delete: %v", reasons)
	}
}

// A sidecar that is there but cannot be read, or names another object, is
// ErrUnreadable, still an ErrNotFound for every reader that only asks "is
// this cached?": a hosted upload tells it from a free key (Plan P re-review
// N1).
func TestAnUnreadableSidecarIsNotAMissingOne(t *testing.T) {
	s := newFS(t)
	other := ID{Repo: "tools", Upstream: HostedUpstream, Key: "dir/other.txt"}
	putHosted(t, s, hostedFile, "original", sampleRecord())
	putHosted(t, s, other, "other", sampleRecord())
	otherSidecar, err := os.ReadFile(s.metaPath(other))
	must(t, err)
	for name, content := range map[string][]byte{"garbled": []byte("{not json"), "another object's": otherSidecar} {
		must(t, os.WriteFile(s.metaPath(hostedFile), content, 0o600))
		if _, err := s.Stat(ctx, hostedFile); !errors.Is(err, ErrUnreadable) || !errors.Is(err, ErrNotFound) {
			t.Errorf("%s: Stat: %v, want ErrUnreadable (an ErrNotFound)", name, err)
		}
		if _, err := s.Sidecar(ctx, hostedFile); !errors.Is(err, ErrUnreadable) {
			t.Errorf("%s: Sidecar: %v, want ErrUnreadable", name, err)
		}
		if _, _, err := s.Open(ctx, hostedFile); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s: Open: %v, want not found", name, err)
		}
	}
	must(t, os.Remove(s.metaPath(hostedFile)))
	if _, err := s.Sidecar(ctx, hostedFile); !errors.Is(err, ErrNotFound) || errors.Is(err, ErrUnreadable) {
		t.Errorf("no sidecar: %v, want ErrNotFound alone", err)
	}
}

// PointerNames lists the pointers of one scope from records/, a deeper
// scope's directory not counted, at most limit+1 (Plan S rulings S81, S84).
func TestPointerNames(t *testing.T) {
	s := newFS(t)
	for _, key := range []string{PointerKey("tools", RecordTags, "app", "v1"), PointerKey("tools", RecordTags, "app", "v2"),
		PointerKey("tools", RecordTags, "app/sub", "v3"), PointerKey("tools", RecordTags, "other", "v4")} {
		must(t, s.PutRecord(ctx, key, []byte(`{}`)))
	}
	got, err := s.PointerNames(ctx, "tools", RecordTags, "app", 10)
	sort.Strings(got)
	if err != nil || !reflect.DeepEqual(got, []string{"v1", "v2"}) {
		t.Fatalf("names %q %v", got, err)
	}
	if got, err := s.PointerNames(ctx, "tools", RecordTags, "app", 1); err != nil || len(got) != 2 {
		t.Fatalf("over the limit: %q %v", got, err)
	}
	if got, err := s.PointerNames(ctx, "tools", RecordTags, "none", 10); err != nil || len(got) != 0 {
		t.Fatalf("no scope: %q %v", got, err)
	}
	if _, err := s.PointerNames(ctx, "tools", RecordTags, "../x", 10); err == nil {
		t.Fatal("a scope outside records/")
	}
}

// DeleteRecords removes a batch of records and syncs each directory they
// were in, and each parent up to records/, once, not once per record (Plan
// S ruling S103): a delete by digest of a manifest with 800 tags took 16 s
// of directory syncs under the image lock, four per tag. The count of
// syncs follows the distinct directories, whatever the number of records.
func TestDeleteRecordsSyncsEachDirectoryOnce(t *testing.T) {
	s := newFS(t)
	var keys []string
	for i := range 200 {
		keys = append(keys, PointerKey("apps", RecordTags, "library/nginx", fmt.Sprintf("v%d", i)))
	}
	keys = append(keys, PointerKey("apps", RecordTags, "library/redis", "v1"), PointerKey("apps", RecordTags, "library/nginx", "absent"))
	for _, key := range keys[:len(keys)-1] {
		must(t, s.PutRecord(ctx, key, []byte("{}")))
	}
	synced := map[string]int{}
	s.fault = func(op, path string) error {
		if op == "sync" {
			synced[path]++
		}
		return nil
	}
	n, err := s.DeleteRecords(ctx, keys)
	if err != nil || n != len(keys) {
		t.Fatalf("DeleteRecords: %d %v", n, err)
	}
	// records/apps/tags/library/{nginx,redis}, library, tags, apps, records.
	if len(synced) != 6 {
		t.Fatalf("synced %d directories, want 6: %v", len(synced), synced)
	}
	for dir, c := range synced {
		if c != 1 {
			t.Errorf("%s synced %d times", dir, c)
		}
	}
	for _, key := range keys {
		if _, err := s.GetRecord(ctx, key); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s: %v", key, err)
		}
	}
	if entries, _ := os.ReadDir(filepath.Join(s.Root(), "records")); len(entries) != 0 {
		t.Fatalf("the delete left directories: %v", entries)
	}
	if n, err := s.DeleteRecords(ctx, nil); n != 0 || err != nil {
		t.Fatalf("an empty batch: %d %v", n, err)
	}
}

// A batch stops at the first record it cannot remove, as a loop of
// DeleteRecord does (Plan S ruling S103): the records before it are gone,
// their directories synced, and n says how many; the ones after it stay.
// A bad key is refused before anything is removed.
func TestDeleteRecordsStopsAtTheFirstFailure(t *testing.T) {
	s := newFS(t)
	a, ab, c := TombstoneKey("tools", "0"), TombstoneKey("tools", "a.json/b"), TombstoneKey("tools", "c")
	for _, key := range []string{a, ab, c} {
		must(t, s.PutRecord(ctx, key, []byte("{}")))
	}
	var synced []string
	s.fault = func(op, path string) error {
		if op == "sync" {
			synced = append(synced, path)
		}
		return nil
	}
	// The record of "a" is a directory of other records: a conflict.
	n, err := s.DeleteRecords(ctx, []string{a, TombstoneKey("tools", "a"), c})
	if !errors.Is(err, ErrConflict) || n != 1 {
		t.Fatalf("DeleteRecords: %d %v", n, err)
	}
	if _, err := s.GetRecord(ctx, a); !errors.Is(err, ErrNotFound) {
		t.Errorf("the record before the failure stayed: %v", err)
	}
	if !slices.Contains(synced, filepath.Join(s.Root(), "records", "tools", RecordTombstones)) {
		t.Errorf("the removal before the failure was not synced: %v", synced)
	}
	for _, key := range []string{ab, c} {
		if _, err := s.GetRecord(ctx, key); err != nil {
			t.Errorf("%s: %v", key, err)
		}
	}
	if n, err := s.DeleteRecords(ctx, []string{c, "tools/../x.json"}); !errors.Is(err, ErrInvalidRecordKey) || n != 0 {
		t.Fatalf("a bad key: %d %v", n, err)
	}
	if _, err := s.GetRecord(ctx, c); err != nil {
		t.Errorf("a batch with a bad key removed a record: %v", err)
	}
}
