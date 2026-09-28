package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"
)

// The hosted walk goes on past what it cannot examine, a directory or a
// sidecar it may not read and a sidecar that does not decode, and counts
// them once it is over (Plan R ruling R18): one unreadable file no longer
// stops the hosted resync. A lost object is not counted: it is reconcile's.
func TestWalkHostedGoesOnPastWhatItCannotRead(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads every file")
	}
	s := newFS(t)
	hid := func(key string) ID { return ID{Repo: "tools", Upstream: HostedUpstream, Key: key} }
	for _, key := range []string{"a.txt", "locked/b.txt", "c.txt", "d.txt", "e.txt", "lost.txt"} {
		putHosted(t, s, hid(key), key, sampleRecord())
	}
	must(t, os.Remove(s.objectPath(hid("lost.txt"))))
	must(t, os.WriteFile(s.metaPath(hid("d.txt")), []byte("{not json"), 0o600))
	dir := filepath.Dir(s.metaPath(hid("locked/b.txt")))
	sidecar := s.metaPath(hid("c.txt"))
	must(t, os.Chmod(dir, 0o000))
	must(t, os.Chmod(sidecar, 0o000))
	t.Cleanup(func() { os.Chmod(dir, 0o700); os.Chmod(sidecar, 0o600) })

	var got []string
	err := s.WalkHosted(ctx, func(m *Meta) error { got = append(got, m.Key); return nil })
	sort.Strings(got)
	if len(got) != 2 || got[0] != "a.txt" || got[1] != "e.txt" {
		t.Fatalf("walked %v", got)
	}
	var ue *UnexaminedError
	if !errors.As(err, &ue) || ue.Count != 3 || !errors.Is(err, ErrUnexamined) || ue.First == nil {
		t.Fatalf("got %v, want 3 entries counted", err)
	}
	// Each is named, so that the hosted resync can tell a sidecar from a
	// directory whose contents are unknown (Plan R ruling R35), and each by
	// its repo, the directory's too, so that it can pass over what is not a
	// hosted repo's (Plan R Task 7 review, minor).
	var named []string
	for _, e := range ue.Entries {
		named = append(named, fmt.Sprintf("%s|%s|%v|%v", e.Repo, e.Key, e.Dir, e.Path != "" && e.Err != nil))
	}
	sort.Strings(named)
	if want := []string{"tools|c.txt|false|true", "tools|d.txt|false|true", "tools||true|true"}; !reflect.DeepEqual(named, want) {
		t.Fatalf("entries %q, want %q", named, want)
	}
	// Walk, the index rebuild's, keeps its rule: a directory it cannot read
	// stops it.
	if err := s.Walk(ctx, func(*Meta) error { return nil }); err == nil || errors.Is(err, ErrUnexamined) {
		t.Fatalf("Walk: %v", err)
	}
	stop := errors.New("stop")
	if err := s.WalkHosted(ctx, func(*Meta) error { return stop }); !errors.Is(err, stop) {
		t.Fatalf("fn's error: %v", err)
	}
}

// The records walk goes on past a directory or a record it cannot read, and
// counts them once it is over (Plan R ruling R18).
func TestWalkRecordsGoesOnPastWhatItCannotRead(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads every file")
	}
	s := newFS(t)
	for _, key := range []string{"a", "locked/b", "c", "d"} {
		tb := Tombstone{Repo: "tools", Key: key, DeletedAt: sampleRecord().PublishedAt, DeletedBy: Publisher{Actor: "a"},
			SHA256: sampleMeta().SHA256, Reason: TombstoneDelete}
		doc, err := tb.Encode()
		must(t, err)
		must(t, s.PutRecord(ctx, tb.RecordKey(), doc))
	}
	dir := filepath.Dir(s.recordPath(TombstoneKey("tools", "locked/b")))
	rec := s.recordPath(TombstoneKey("tools", "c"))
	must(t, os.Chmod(dir, 0o000))
	must(t, os.Chmod(rec, 0o000))
	t.Cleanup(func() { os.Chmod(dir, 0o700); os.Chmod(rec, 0o600) })
	var got []string
	err := s.WalkRecords(ctx, func(key string, _ []byte) error { got = append(got, key); return nil })
	if len(got) != 2 || got[0] != TombstoneKey("tools", "a") || got[1] != TombstoneKey("tools", "d") {
		t.Fatalf("walked %v", got)
	}
	var ue *UnexaminedError
	if !errors.As(err, &ue) || ue.Count != 2 {
		t.Fatalf("got %v, want 2 entries counted", err)
	}
	if len(ue.Entries) != 2 || ue.Entries[0].Dir || ue.Entries[0].Key != TombstoneKey("tools", "c") || ue.Entries[0].Path != rec ||
		!ue.Entries[1].Dir || ue.Entries[1].Path != dir {
		t.Fatalf("entries %+v", ue.Entries)
	}
	// Each names its repo, records/<repo> (Plan R Task 7 review, minor).
	if ue.Entries[0].Repo != "tools" || ue.Entries[1].Repo != "tools" {
		t.Fatalf("repos %+v", ue.Entries)
	}
}

// An UnexaminedError names at most MaxUnexamined entries, and counts every
// one.
func TestUnexaminedEntriesAreBounded(t *testing.T) {
	var u unexamined
	for i := 0; i < MaxUnexamined+5; i++ {
		u.add(Unexamined{Path: fmt.Sprint(i), Err: errors.New("x")})
	}
	var ue *UnexaminedError
	if !errors.As(u.err(), &ue) || ue.Count != MaxUnexamined+5 || len(ue.Entries) != MaxUnexamined {
		t.Fatalf("%+v", ue)
	}
}
