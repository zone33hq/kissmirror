package audit

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

var t0 = time.Date(2026, 9, 25, 14, 3, 11, 412_000_000, time.UTC)

// clock is a settable time source.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time      { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) Set(t time.Time)     { c.mu.Lock(); c.t = t; c.mu.Unlock() }
func (c *clock) Add(d time.Duration) { c.mu.Lock(); c.t = c.t.Add(d); c.mu.Unlock() }

type fixture struct {
	dir    string
	clock  *clock
	log    *Log
	stream *bytes.Buffer
	errs   int
	writes int
}

func open(t *testing.T, dir string, c *clock) *fixture {
	t.Helper()
	f := &fixture{dir: dir, clock: c, stream: &bytes.Buffer{}}
	l, err := Open(dir, Options{
		Now: c.Now, Logger: slog.New(slog.NewJSONHandler(f.stream, nil)), KeepDays: 30,
		OnWrite: func() { f.writes++ }, OnWriteError: func() { f.errs++ },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	f.log = l
	return f
}

func rec(action string) Record {
	return Record{Actor: "alice", ActorKind: "user", Via: ViaUI, IP: "10.1.0.7", Action: action, Target: "user:bob", Result: ResultOK}
}

// lines reads a day's file.
func lines(t *testing.T, dir, day string) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, day+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
}

func sum(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

// A record is appended with its time, sequence and chain (spec §8.1), the
// first one chained to the hash of nothing; a restart continues both
// (ruling 9).
func TestWriteChainsAndRestartContinues(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "audit")
	c := &clock{t: t0}
	f := open(t, dir, c)
	if seq, head := f.log.Head(); seq != 0 || head != sum("") {
		t.Fatalf("Head of a new log = %d %s, want 0 and the hash of nothing", seq, head)
	}
	ctx := context.Background()
	for _, a := range []string{ActionUserCreate, ActionGroupGrant} {
		if err := f.log.Write(ctx, rec(a)); err != nil {
			t.Fatal(err)
		}
	}
	f.log.Close()
	fi, err := os.Stat(filepath.Join(dir, "2026-09-25.jsonl"))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("the day's file: %v, %v", fi, err)
	}
	if di, _ := os.Stat(dir); di.Mode().Perm() != 0o700 {
		t.Fatalf("the directory's mode: %v", di.Mode())
	}

	c.Add(time.Hour)
	g := open(t, dir, c)
	// What the start logs, so that a SIEM sees a chain that restarted.
	if seq, head := g.log.Head(); seq != 2 || head != sum(lines(t, dir, "2026-09-25")[1]) {
		t.Fatalf("Head after a restart = %d %s, want the second record and its hash", seq, head)
	}
	if err := g.log.Write(ctx, rec(ActionTokenCreate)); err != nil {
		t.Fatal(err)
	}
	ls := lines(t, dir, "2026-09-25")
	if len(ls) != 3 {
		t.Fatalf("%d lines", len(ls))
	}
	prev := sum("")
	for i, line := range ls {
		var r Record
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatal(err)
		}
		if r.Seq != uint64(i+1) || r.Prev != prev {
			t.Fatalf("line %d: seq %d prev %s, want %d %s", i+1, r.Seq, r.Prev, i+1, prev)
		}
		prev = sum(line)
	}
	var first Record
	json.Unmarshal([]byte(ls[0]), &first)
	if !first.TS.Equal(t0) || first.Actor != "alice" || first.Action != ActionUserCreate || first.Via != ViaUI {
		t.Fatalf("first record: %+v", first)
	}
	if !strings.HasPrefix(ls[0], `{"ts":"2026-09-25T14:03:11.412Z","seq":1,"actor":"alice","actor_kind":"user","via":"ui","ip":"10.1.0.7","action":"user.create","target":"user:bob","result":"ok","prev":"`) {
		t.Fatalf("the line's shape: %s", ls[0])
	}
	if f.writes != 2 || g.writes != 1 {
		t.Fatalf("OnWrite: %d, %d", f.writes, g.writes)
	}
}

// Records go to the file of their UTC day.
func TestDayRotation(t *testing.T) {
	dir := t.TempDir()
	c := &clock{t: time.Date(2026, 9, 25, 23, 59, 59, 0, time.UTC)}
	f := open(t, dir, c)
	ctx := context.Background()
	f.log.Write(ctx, rec(ActionLogin))
	c.Add(2 * time.Second)
	f.log.Write(ctx, rec(ActionLogout))
	a, b := lines(t, dir, "2026-09-25"), lines(t, dir, "2026-09-26")
	if len(a) != 1 || len(b) != 1 {
		t.Fatalf("%d and %d lines", len(a), len(b))
	}
	var r Record
	json.Unmarshal([]byte(b[0]), &r)
	if r.Seq != 2 || r.Prev != sum(a[0]) {
		t.Fatalf("the chain does not cross midnight: %+v", r)
	}
	if v, err := Verify(dir, time.Time{}); err != nil || v.Problem != nil || v.Checked != 2 {
		t.Fatalf("verify: %+v, %v", v, err)
	}
}

// failing is a file whose writes, syncs or truncates fail.
type failing struct {
	file
	failWrite, failSync, failTruncate bool
}

func (f *failing) Write(b []byte) (int, error) {
	if f.failWrite {
		// Half a line reaches the disk before the error.
		f.file.Write(b[:len(b)/2])
		return len(b) / 2, errors.New("disk full")
	}
	return f.file.Write(b)
}

func (f *failing) Sync() error {
	if f.failSync {
		return errors.New("fsync failed")
	}
	return f.file.Sync()
}

func (f *failing) Truncate(size int64) error {
	if f.failTruncate {
		return errors.New("truncate failed")
	}
	return f.file.Truncate(size)
}

// A record that is not durable is an error, and leaves nothing behind: the
// half line is cut, and neither the sequence nor the chain moves (spec §8.4).
func TestWriteFailureIsAnErrorAndLeavesNoTrace(t *testing.T) {
	for _, mode := range []string{"write", "sync"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			c := &clock{t: t0}
			f := open(t, dir, c)
			ctx := context.Background()
			if err := f.log.Write(ctx, rec(ActionLogin)); err != nil {
				t.Fatal(err)
			}
			fl := &failing{file: f.log.f, failWrite: mode == "write", failSync: mode == "sync"}
			f.log.f = fl
			if err := f.log.Write(ctx, rec(ActionUserDelete)); err == nil {
				t.Fatal("a failed write returned nil")
			}
			if f.errs != 1 {
				t.Fatalf("OnWriteError called %d times", f.errs)
			}
			fl.failWrite, fl.failSync = false, false
			if err := f.log.Write(ctx, rec(ActionLogout)); err != nil {
				t.Fatal(err)
			}
			ls := lines(t, dir, "2026-09-25")
			if len(ls) != 2 || !strings.Contains(ls[1], `"seq":2,`) || !strings.Contains(ls[1], `"action":"logout"`) {
				t.Fatalf("after the failure:\n%s", strings.Join(ls, "\n"))
			}
			if v, err := Verify(dir, time.Time{}); err != nil || v.Problem != nil {
				t.Fatalf("verify: %+v, %v", v.Problem, err)
			}
		})
	}
	// A directory that cannot be written fails the write too. Root writes
	// into a read-only directory anyway, so the permission cannot make the
	// failure there; the injected failures above cover it.
	if os.Geteuid() == 0 {
		return
	}
	dir := t.TempDir()
	f := open(t, dir, &clock{t: t0})
	os.Chmod(dir, 0o500)
	defer os.Chmod(dir, 0o700)
	if err := f.log.Write(context.Background(), rec(ActionLogin)); err == nil {
		t.Fatal("a write into a read-only directory returned nil")
	}
}

// A line cut by a crash is not a record: Open removes it and the chain goes
// on from the last whole line.
func TestOpenCutsAnIncompleteLastLine(t *testing.T) {
	dir := t.TempDir()
	c := &clock{t: t0}
	f := open(t, dir, c)
	f.log.Write(context.Background(), rec(ActionLogin))
	f.log.Close()
	path := filepath.Join(dir, "2026-09-25.jsonl")
	fh, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	fh.WriteString(`{"ts":"2026-09-25T14:03:12Z","seq":2,"act`)
	fh.Close()
	g := open(t, dir, c)
	if err := g.log.Write(context.Background(), rec(ActionLogout)); err != nil {
		t.Fatal(err)
	}
	if v, err := Verify(dir, time.Time{}); err != nil || v.Problem != nil || v.Checked != 2 {
		t.Fatalf("verify: %+v, %v", v, err)
	}
}

// Verify finds a changed line, a deleted line and a reordered pair, and names
// the file and the line (spec §8.5, acceptance 5).
func TestVerifyFindsTampering(t *testing.T) {
	build := func(t *testing.T) (string, []string) {
		dir := t.TempDir()
		c := &clock{t: t0}
		f := open(t, dir, c)
		for i := range 5 {
			f.log.Write(context.Background(), rec(fmt.Sprintf("user.create%d", i)))
		}
		f.log.Close()
		return dir, lines(t, dir, "2026-09-25")
	}
	rewrite := func(t *testing.T, dir string, ls []string) {
		os.WriteFile(filepath.Join(dir, "2026-09-25.jsonl"), []byte(strings.Join(ls, "\n")+"\n"), 0o600)
	}
	cases := []struct {
		name   string
		tamper func([]string) []string
		line   int
		reason string
	}{
		{"changed", func(ls []string) []string {
			ls[2] = strings.Replace(ls[2], `"actor":"alice"`, `"actor":"mallory"`, 1)
			return ls
		}, 4, "prev does not match line 3"},
		{"deleted", func(ls []string) []string { return slices.Delete(ls, 2, 3) }, 3, "seq 4 follows seq 2"},
		{"reordered", func(ls []string) []string { ls[1], ls[2] = ls[2], ls[1]; return ls }, 2, "seq 3 follows seq 1"},
		{"not a record", func(ls []string) []string { ls[3] = "garbage"; return ls }, 4, "not a record"},
		{"first record's anchor", func(ls []string) []string {
			ls[0] = strings.Replace(ls[0], sum(""), strings.Repeat("0", 64), 1)
			return ls
		}, 1, "the first record's prev is not the hash of nothing"},
		// The start cut off with no audit.prune naming where it ends (fix
		// wave I2): the rest still chains, and the log is still broken.
		{"start deleted", func(ls []string) []string { return ls[2:] }, 1,
			"the log does not start at its first record and no audit.prune names its anchor"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir, ls := build(t)
			rewrite(t, dir, c.tamper(ls))
			v, err := Verify(dir, time.Time{})
			if err != nil {
				t.Fatal(err)
			}
			p := v.Problem
			if p == nil || p.File != filepath.Join(dir, "2026-09-25.jsonl") || p.Line != c.line || !strings.Contains(p.Reason, c.reason) {
				t.Fatalf("problem %+v, want line %d: %s", p, c.line, c.reason)
			}
			// Only a missing start is a problem of the start: every other
			// is a break after the records that held.
			if p.Start != (c.name == "start deleted") {
				t.Errorf("Start %v", p.Start)
			}
		})
	}
	dir, _ := build(t)
	v, err := Verify(dir, time.Time{})
	if err != nil || v.Problem != nil || v.Checked != 5 || v.First != 1 || v.Last != 5 || v.Anchor != sum("") {
		t.Fatalf("an untouched log: %+v, %v", v, err)
	}
}

// Failures are aggregated per key and minute (spec §8.3, ruling 10): the
// first is written at once with count 1, the rest of the minute as one record
// with their count when the minute has ended, and Close flushes.
func TestFailureAggregation(t *testing.T) {
	dir := t.TempDir()
	c := &clock{t: t0}
	f := open(t, dir, c)
	refused := Record{Actor: "ci", ActorKind: "service_account", Via: ViaAPI, IP: "10.0.0.5", Action: ActionAuthRefused,
		Target: "repo:pypi", Result: ResultRefused, Detail: map[string]any{"token": "3f9a0c21b7e4", "level": "read"}}
	other := refused
	other.IP = "10.0.0.6"
	for range 10 {
		f.log.Failure(refused, "3f9a0c21b7e4")
	}
	f.log.Failure(other, "3f9a0c21b7e4")
	ls := lines(t, dir, "2026-09-25")
	if len(ls) != 2 || !strings.Contains(ls[0], `"count":1`) || !strings.Contains(ls[1], `"ip":"10.0.0.6"`) {
		t.Fatalf("the first occurrences:\n%s", strings.Join(ls, "\n"))
	}
	// The next minute: the next write flushes the counts of the last one.
	c.Add(time.Minute)
	f.log.Write(context.Background(), rec(ActionLogin))
	ls = lines(t, dir, "2026-09-25")
	if len(ls) != 4 {
		t.Fatalf("after the minute:\n%s", strings.Join(ls, "\n"))
	}
	var agg Record
	json.Unmarshal([]byte(ls[2]), &agg)
	if agg.Count != 9 || agg.IP != "10.0.0.5" || agg.Action != ActionAuthRefused || agg.Detail["minute"] != "2026-09-25T14:03Z" {
		t.Fatalf("the aggregate: %s", ls[2])
	}
	// The other key had nothing more to say: no record of count 0.
	if strings.Contains(ls[3], ActionAuthRefused) {
		t.Fatalf("a record of nothing: %s", ls[3])
	}
	// A new minute starts again with a record at once; Close flushes the
	// rest.
	f.log.Failure(refused, "3f9a0c21b7e4")
	f.log.Failure(refused, "3f9a0c21b7e4")
	f.log.Close()
	ls = lines(t, dir, "2026-09-25")
	if len(ls) != 6 || !strings.Contains(ls[4], `"count":1`) || !strings.Contains(ls[5], `"count":1`) {
		t.Fatalf("after close:\n%s", strings.Join(ls, "\n"))
	}
	if v, err := Verify(dir, time.Time{}); err != nil || v.Problem != nil {
		t.Fatalf("verify: %+v %v", v.Problem, err)
	}
}

// The group, not the detail, tells two failures of one address apart (fix
// wave I3): tokens that do not exist, each with an id of its own, are one
// key, so a client inventing tokens cannot write a line per request; the
// first id stays in the record's detail.
func TestFailureGroupIsTheKey(t *testing.T) {
	dir := t.TempDir()
	c := &clock{t: t0}
	f := open(t, dir, c)
	for i := range 50 {
		f.log.Failure(Record{Actor: "anonymous", ActorKind: "anonymous", Via: ViaAPI, IP: "10.0.0.5", Action: ActionAuthFailed,
			Target: "repo:pypi", Result: ResultFailed, Detail: map[string]any{"reason": "invalid token", "token": fmt.Sprintf("%012d", i)}}, "invalid token")
	}
	c.Add(time.Minute)
	f.log.Close()
	ls := lines(t, dir, "2026-09-25")
	if len(ls) != 2 || !strings.Contains(ls[0], `"token":"000000000000"`) || !strings.Contains(ls[1], `"count":49`) {
		t.Fatalf("fifty invented tokens:\n%s", strings.Join(ls, "\n"))
	}
}

// The keys of a minute are bounded (fix wave I3): past the bound, a new key
// is only counted, and the minute's overflow is one auth.failed record by
// system with the number in its detail.
func TestFailureKeysAreBounded(t *testing.T) {
	dir := t.TempDir()
	c := &clock{t: t0}
	l, err := Open(dir, Options{Now: c.Now, maxKeys: 3})
	if err != nil {
		t.Fatal(err)
	}
	for i := range 10 {
		l.Failure(Record{Actor: "anonymous", ActorKind: "anonymous", Via: ViaAPI, IP: fmt.Sprintf("10.0.0.%d", i), Action: ActionAuthFailed,
			Target: "repo:pypi", Result: ResultFailed}, "malformed")
	}
	if ls := lines(t, dir, "2026-09-25"); len(ls) != 3 {
		t.Fatalf("%d lines in the minute, want the first three keys'", len(ls))
	}
	c.Add(time.Minute)
	l.Close()
	ls := lines(t, dir, "2026-09-25")
	var over Record
	json.Unmarshal([]byte(ls[len(ls)-1]), &over)
	if len(ls) != 4 || over.Action != ActionAuthFailed || over.Actor != "system" || over.Count != 7 ||
		over.Detail["overflow"] != float64(7) || over.Detail["minute"] != "2026-09-25T14:03Z" {
		t.Fatalf("the overflow record:\n%s", strings.Join(ls, "\n"))
	}
	if v, err := Verify(dir, time.Time{}); err != nil || v.Problem != nil {
		t.Fatalf("verify: %+v %v", v.Problem, err)
	}
}

// The ticker writes an ended minute's count with no other write to carry it.
func TestFailureTicker(t *testing.T) {
	dir := t.TempDir()
	c := &clock{t: t0}
	f := &fixture{dir: dir, clock: c, stream: &bytes.Buffer{}}
	l, err := Open(dir, Options{Now: c.Now, tick: 5 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	failed := Record{Actor: "anonymous", ActorKind: "anonymous", Via: ViaAPI, IP: "10.0.0.5", Action: ActionAuthFailed, Target: "repo:pypi", Result: ResultFailed}
	l.Failure(failed, "invalid token")
	l.Failure(failed, "invalid token")
	c.Add(time.Minute)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if b, _ := os.ReadFile(filepath.Join(dir, "2026-09-25.jsonl")); bytes.Count(b, []byte("\n")) == 2 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("the ticker never flushed (%v)", f)
}

// A failure that cannot be written is dropped and counted, never returned:
// a full disk must not also stop reads (spec §8.4).
func TestFailureThatCannotBeWrittenIsDropped(t *testing.T) {
	dir := t.TempDir()
	f := open(t, dir, &clock{t: t0})
	f.log.Write(context.Background(), rec(ActionLogin))
	f.log.f = &failing{file: f.log.f, failWrite: true}
	f.log.Failure(Record{Actor: "anonymous", ActorKind: "anonymous", Via: ViaAPI, Action: ActionAuthFailed, Result: ResultFailed}, "malformed")
	if f.errs != 1 {
		t.Fatalf("OnWriteError: %d", f.errs)
	}
}

// Prune deletes the files older than keep_days, audits it with each file's
// last seq and hash, and the remaining log still verifies, its anchor
// vouched for by the prune record (spec §8.4).
func TestPrune(t *testing.T) {
	dir := t.TempDir()
	c := &clock{t: t0.AddDate(0, 0, -40)}
	f := open(t, dir, c)
	ctx := context.Background()
	var last []string
	for range 3 {
		f.log.Write(ctx, rec(ActionLogin))
		f.log.Write(ctx, rec(ActionLogout))
		last = append(last, lines(t, dir, c.Now().Format(time.DateOnly))[1])
		c.Add(20 * 24 * time.Hour) // day -40, -20, 0
	}
	c.Set(t0)
	if err := f.log.Prune(t0); err != nil {
		t.Fatal(err)
	}
	for _, day := range []string{"2026-08-16", "2026-09-05"} {
		if _, err := os.Stat(filepath.Join(dir, day+".jsonl")); day == "2026-08-16" && !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s was kept: %v", day, err)
		} else if day == "2026-09-05" && err != nil {
			t.Errorf("%s was deleted: %v", day, err)
		}
	}
	ls := lines(t, dir, "2026-09-25")
	var pr Record
	json.Unmarshal([]byte(ls[len(ls)-1]), &pr)
	if pr.Action != ActionAuditPrune || pr.Actor != "system" || pr.ActorKind != "system" || pr.Via != ViaSystem || pr.Result != ResultOK {
		t.Fatalf("the prune record: %s", ls[len(ls)-1])
	}
	files, _ := pr.Detail["files"].([]any)
	if len(files) != 1 {
		t.Fatalf("the prune record's files: %v", pr.Detail)
	}
	entry := files[0].(map[string]any)
	if entry["file"] != "2026-08-16.jsonl" || entry["last_seq"] != float64(2) || entry["last_hash"] != sum(last[0]) {
		t.Fatalf("the pruned file: %v", entry)
	}
	v, err := Verify(dir, time.Time{})
	if err != nil || v.Problem != nil || v.First != 3 || v.Anchor != sum(last[0]) || !v.AnchorPruned {
		t.Fatalf("verify after the prune: %+v, %v", v, err)
	}
	// Nothing to prune writes nothing.
	n := len(lines(t, dir, "2026-09-25"))
	if err := f.log.Prune(t0); err != nil || len(lines(t, dir, "2026-09-25")) != n {
		t.Fatalf("an empty prune: %v", err)
	}
}

// The reader holds no more than a page of a day's records and a bounded
// line (fix wave M5): a line longer than the bound, which this log never
// writes, is skipped by Read without being held whole, and Verify reports
// it where it is.
func TestReadBoundsWhatItHolds(t *testing.T) {
	dir := t.TempDir()
	c := &clock{t: t0}
	f := open(t, dir, c)
	ctx := context.Background()
	for range 3 {
		f.log.Write(ctx, rec(ActionLogin))
	}
	f.log.Close()
	path := filepath.Join(dir, "2026-09-25.jsonl")
	fh, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	fh.WriteString(`{"seq":4,"detail":"` + strings.Repeat("x", 2*maxLine) + "\"}\n")
	fh.Close()
	recs, next, err := ReadDir(ctx, dir, Query{Limit: 2})
	if err != nil || len(recs) != 2 || recs[0].Seq != 3 || recs[1].Seq != 2 || next != "2" {
		t.Fatalf("the newest page: %+v, %q, %v", recs, next, err)
	}
	recs, next, err = ReadDir(ctx, dir, Query{Cursor: next})
	if err != nil || len(recs) != 1 || recs[0].Seq != 1 || next != "" {
		t.Fatalf("the next page: %+v, %q, %v", recs, next, err)
	}
	v, err := Verify(dir, time.Time{})
	if err != nil || v.Problem == nil || v.Problem.Line != 4 || v.Problem.Reason != "not a record" {
		t.Fatalf("verify: %+v, %v", v.Problem, err)
	}
}

// Read filters, pages newest first by 100 at most, and follows its cursor
// across days.
func TestRead(t *testing.T) {
	dir := t.TempDir()
	c := &clock{t: t0}
	f := open(t, dir, c)
	ctx := context.Background()
	for i := range 250 {
		r := rec(ActionTokenCreate)
		if i%2 == 1 {
			r = rec(ActionTokenRevoke)
			r.Actor = "bob"
		}
		if i%50 == 0 {
			r.Result = ResultFailed
		}
		f.log.Write(ctx, r)
		c.Add(10 * time.Minute) // 250 records over about two days
	}
	all, next, err := f.log.Read(ctx, Query{})
	if err != nil || len(all) != MaxPage || next == "" || all[0].Seq != 250 || all[99].Seq != 151 {
		t.Fatalf("first page: %d records, next %q, %v", len(all), next, err)
	}
	var seqs []uint64
	for cursor := ""; ; {
		page, n, err := f.log.Read(ctx, Query{Cursor: cursor, Limit: 70})
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range page {
			seqs = append(seqs, r.Seq)
		}
		if n == "" {
			break
		}
		cursor = n
	}
	if len(seqs) != 250 || seqs[0] != 250 || seqs[249] != 1 || !slices.IsSortedFunc(seqs, func(a, b uint64) int { return int(b) - int(a) }) {
		t.Fatalf("paging: %d records", len(seqs))
	}
	bob, _, _ := f.log.Read(ctx, Query{Actor: "bob", Limit: 1000})
	if len(bob) != MaxPage {
		t.Fatalf("a limit above the page: %d", len(bob))
	}
	for _, r := range bob {
		if r.Actor != "bob" || r.Action != ActionTokenRevoke {
			t.Fatalf("the actor filter let %+v through", r)
		}
	}
	failed, next, _ := f.log.Read(ctx, Query{Result: ResultFailed})
	if len(failed) != 5 || next != "" {
		t.Fatalf("failed: %d, %q", len(failed), next)
	}
	tokens, _, _ := f.log.Read(ctx, Query{Action: "token.", Limit: 100})
	if len(tokens) != 100 {
		t.Fatalf("an action prefix: %d", len(tokens))
	}
	since, until := t0.Add(24*time.Hour), t0.Add(25*time.Hour)
	window, _, _ := f.log.Read(ctx, Query{Since: since, Until: until})
	if len(window) != 6 {
		t.Fatalf("a time window: %d records", len(window))
	}
	for _, r := range window {
		if r.TS.Before(since) || !r.TS.Before(until) {
			t.Fatalf("%v is outside the window", r.TS)
		}
	}
	if _, _, err := f.log.Read(ctx, Query{Cursor: "x"}); err == nil {
		t.Fatal("a bad cursor was accepted")
	}
	// ReadDir reads the same thing without a Log.
	again, _, err := ReadDir(ctx, dir, Query{Actor: "bob", Limit: 3})
	if err != nil || len(again) != 3 || again[0].Seq != bob[0].Seq {
		t.Fatalf("ReadDir: %v, %v", again, err)
	}
}

// The log stream gets the same fields under msg "audit", and a detail key
// that would hold a secret is dropped from both (spec §8.1: detail never
// holds a password, a hash or a secret).
func TestStreamAndSecretFields(t *testing.T) {
	dir := t.TempDir()
	f := open(t, dir, &clock{t: t0})
	r := rec(ActionPasswordChange)
	r.Detail = map[string]any{"password": "hunter2", "password_hash": "pbkdf2", "secret": "km_x", "token_hash": "abc", "hash": "abc", "kept": "yes"}
	if err := f.log.Write(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	stream := f.stream.String()
	var line map[string]any
	for _, l := range strings.Split(strings.TrimSpace(stream), "\n") {
		var m map[string]any
		json.Unmarshal([]byte(l), &m)
		if m["msg"] == "audit" {
			line = m
		}
	}
	if line == nil || line["seq"] != float64(1) || line["actor"] != "alice" || line["action"] != ActionPasswordChange || line["prev"] != sum("") {
		t.Fatalf("the stream line: %s", stream)
	}
	file := strings.Join(lines(t, dir, "2026-09-25"), "\n")
	for _, secret := range []string{"hunter2", "pbkdf2", "km_x", `"hash":`, `"token_hash":`, `"password":`, `"secret":`} {
		if strings.Contains(file, secret) {
			t.Errorf("the file holds %q: %s", secret, file)
		}
	}
	for _, value := range []string{"hunter2", "pbkdf2", "km_x"} {
		if strings.Contains(stream, value) {
			t.Errorf("the stream holds %q: %s", value, stream)
		}
	}
	if !strings.Contains(file, `"kept":"yes"`) {
		t.Errorf("an ordinary detail was dropped: %s", file)
	}
}

// After Close a write is refused rather than lost in silence.
func TestWriteAfterClose(t *testing.T) {
	f := open(t, t.TempDir(), &clock{t: t0})
	f.log.Close()
	if err := f.log.Write(context.Background(), rec(ActionLogin)); !errors.Is(err, ErrClosed) {
		t.Fatalf("write after close: %v", err)
	}
}

// Unrecorded is called for changes that were applied although their record
// could not be written: the record goes to the log stream at error level, and
// a detail key that would hold a secret is dropped (the same as append does)
// so that secrets never reach the SIEM (fix wave I4).
func TestUnrecordedDropsSecretAndHasNoSeqPrev(t *testing.T) {
	dir := t.TempDir()
	f := open(t, dir, &clock{t: t0})
	ctx := context.Background()
	// Write a normal record so the file exists.
	f.log.Write(ctx, rec(ActionLogin))
	// Unrecorded with a secret detail key.
	r := rec(ActionUserDelete)
	r.Detail = map[string]any{"password": "hunter2", "kept": "yes"}
	unrecordedCalled := false
	l, _ := Open(dir, Options{
		Now:          f.clock.Now,
		Logger:       slog.New(slog.NewJSONHandler(f.stream, nil)),
		KeepDays:     30,
		OnUnrecorded: func(Record) { unrecordedCalled = true },
	})
	l.Unrecorded(r, errors.New("test error"))
	l.Close()

	// The stream has an audit record at error level with the unrecorded line.
	stream := f.stream.String()
	var found bool
	for _, line := range strings.Split(strings.TrimSpace(stream), "\n") {
		var m map[string]any
		if json.Unmarshal([]byte(line), &m) != nil {
			continue
		}
		if m["msg"] == "audit record not written; the change is applied" {
			found = true
			// The level must be ERROR (task review I4).
			if level, ok := m["level"]; !ok || level != "ERROR" {
				t.Errorf("unrecorded level missing or not ERROR: %v", m)
			}
			// No seq and no prev in the log stream (task review I4).
			if _, ok := m["seq"]; ok {
				t.Errorf("unrecorded has seq: %v", m)
			}
			if _, ok := m["prev"]; ok {
				t.Errorf("unrecorded has prev: %v", m)
			}
			// The err field is present.
			if _, ok := m["err"]; !ok {
				t.Errorf("unrecorded missing err: %v", m)
			}
			// All record fields must be present with correct values (task review I4).
			expectedFields := map[string]string{
				"actor":      "alice",
				"actor_kind": "user",
				"via":        ViaUI,
				"ip":         "10.1.0.7",
				"action":     ActionUserDelete,
				"target":     "user:bob",
				"result":     ResultOK,
			}
			for field, expectedVal := range expectedFields {
				val, ok := m[field]
				if !ok {
					t.Errorf("unrecorded missing field %s", field)
				} else if val != expectedVal {
					t.Errorf("unrecorded %s: %v, want %v", field, val, expectedVal)
				}
			}
			// The secret key is dropped from detail.
			detail, _ := m["detail"].(map[string]any)
			if _, ok := detail["password"]; ok {
				t.Errorf("unrecorded detail holds password: %v", detail)
			}
			if _, ok := detail["kept"]; !ok {
				t.Errorf("unrecorded detail missing kept: %v", detail)
			}
		}
	}
	if !found {
		t.Fatalf("unrecorded message not found in stream: %s", stream)
	}
	// The file holds nothing new (no record written).
	ls := lines(t, dir, "2026-09-25")
	if len(ls) != 1 {
		t.Fatalf("%d lines in file, want 1: %v", len(ls), ls)
	}
	// OnUnrecorded was called exactly once.
	if !unrecordedCalled {
		t.Fatal("OnUnrecorded not called")
	}
}

// A failed Truncate after a write failure leaves the log broken: the partial
// line stays, and the next Write would corrupt the chain. Fix: the log marks
// itself broken and refuses all future Writes until reopened (task review I4).
func TestFailedTruncateStopsTheLog(t *testing.T) {
	dir := t.TempDir()
	c := &clock{t: t0}
	f := open(t, dir, c)
	ctx := context.Background()
	f.log.Write(ctx, rec(ActionLogin))
	// Inject a file that fails both write and truncate.
	ff := &failing{file: f.log.f, failWrite: true, failTruncate: true}
	f.log.f = ff
	// The write fails.
	if err := f.log.Write(ctx, rec(ActionUserDelete)); err == nil {
		t.Fatal("write should have failed")
	}
	// The truncate was attempted but failed, so the log is broken.
	// Reset the file to succeed, but the log still refuses.
	ff.failWrite = false
	ff.failTruncate = false
	if err := f.log.Write(ctx, rec(ActionLogout)); err == nil {
		t.Fatal("write after truncate failure should have failed")
	}
	// The file holds the first line (complete) and a partial second line
	// (from the failed write that couldn't be truncated). The next write
	// failed and added no new line.
	beforeBytes, _ := os.ReadFile(filepath.Join(dir, "2026-09-25.jsonl"))
	// Count the complete newlines: should be 1 (the first line).
	if bytes.Count(beforeBytes, []byte("\n")) != 1 {
		t.Fatalf("expected 1 newline, got %d in: %s", bytes.Count(beforeBytes, []byte("\n")), string(beforeBytes))
	}
	// Verify passes: the chain is intact.
	if v, err := Verify(dir, time.Time{}); err != nil || v.Problem != nil {
		t.Fatalf("verify: %+v, %v", v.Problem, err)
	}

	// Now test that Failure, Close and Prune all refuse to write when broken.
	// Reuse the same broken log instance.
	// Failure() for a new key should fail and call OnWriteError, write nothing.
	f.log.Failure(Record{Actor: "bob", ActorKind: "user", Via: ViaAPI, IP: "10.0.0.2",
		Action: ActionAuthFailed, Target: "repo:npm", Result: ResultFailed}, "new_key")
	if f.errs != 3 {
		t.Fatalf("Failure OnWriteError: %d, want 3 (1st from ActionUserDelete, 2nd from ActionLogout, 3rd from Failure)", f.errs)
	}

	// Close() should flush pending aggregates but fail silently (drop and count).
	f.log.Close()
	if f.errs != 3 {
		t.Fatalf("Close flushed aggregates but error count changed to %d", f.errs)
	}

	// Prune should return an error because broken.
	if err := f.log.Prune(c.Now()); err == nil {
		t.Fatal("Prune should return an error when log is broken")
	}

	// The file bytes should be exactly what they were after the truncate failure.
	afterBytes, _ := os.ReadFile(filepath.Join(dir, "2026-09-25.jsonl"))
	if !bytes.Equal(beforeBytes, afterBytes) {
		t.Fatalf("file changed after Failure/Close/Prune on broken log:\nbefore: %d bytes\nafter: %d bytes", len(beforeBytes), len(afterBytes))
	}
}

// A clock step backward across UTC midnight (e.g., NTP correction) must not
// move a record to an earlier day and fork the chain. Fix: clamp the record's
// time to be no earlier than the last record's time, so it lands in the same
// day file and seq continues (task review I4).
func TestClockStepBackwardDoesNotMovePastMidnight(t *testing.T) {
	dir := t.TempDir()
	c := &clock{t: time.Date(2026, 9, 26, 0, 0, 5, 0, time.UTC)}
	f := open(t, dir, c)
	ctx := context.Background()
	// First record at 2026-09-26T00:00:05Z.
	r1 := rec(ActionLogin)
	f.log.Write(ctx, r1)
	// Step the clock back to 2026-09-25T23:59:58Z (before midnight).
	c.Set(time.Date(2026, 9, 25, 23, 59, 58, 0, time.UTC))
	// Write a second record: it should be clamped to 2026-09-26T00:00:05Z
	// and land in 2026-09-26.jsonl, not 2026-09-25.jsonl.
	r2 := rec(ActionLogout)
	if err := f.log.Write(ctx, r2); err != nil {
		t.Fatal(err)
	}
	f.log.Close()
	ls := lines(t, dir, "2026-09-26")
	if len(ls) != 2 {
		t.Fatalf("%d lines in 2026-09-26.jsonl, want 2", len(ls))
	}
	var rec2 Record
	json.Unmarshal([]byte(ls[1]), &rec2)
	if rec2.Seq != 2 {
		t.Fatalf("seq: %d, want 2", rec2.Seq)
	}
	// The second record's time should be >= the first's (clamped).
	var rec1 Record
	json.Unmarshal([]byte(ls[0]), &rec1)
	if rec2.TS.Before(rec1.TS) {
		t.Fatalf("second record's TS %v is before first's %v", rec2.TS, rec1.TS)
	}
	// Verify passes: the chain is intact, seq is 2, no fork.
	if v, err := Verify(dir, time.Time{}); err != nil || v.Problem != nil || v.Checked != 2 || v.Last != 2 {
		t.Fatalf("verify: %+v, %v", v, err)
	}

	// The same after a close and reopen.
	c.Set(time.Date(2026, 9, 25, 23, 59, 50, 0, time.UTC))
	g := open(t, dir, c)
	r3 := rec(ActionPasswordChange)
	if err := g.log.Write(ctx, r3); err != nil {
		t.Fatal(err)
	}
	g.log.Close()
	ls = lines(t, dir, "2026-09-26")
	if len(ls) != 3 {
		t.Fatalf("%d lines in 2026-09-26.jsonl after reopen, want 3", len(ls))
	}
	var rec3 Record
	json.Unmarshal([]byte(ls[2]), &rec3)
	if rec3.Seq != 3 || rec3.TS.Before(rec2.TS) {
		t.Fatalf("third record: seq %d (want 3), TS %v (before second %v)", rec3.Seq, rec3.TS, rec2.TS)
	}
	// Verify passes: all three records chain correctly after reopen (task review I4).
	if v, err := Verify(dir, time.Time{}); err != nil || v.Problem != nil || v.Checked != 3 || v.Last != 3 {
		t.Fatalf("verify after reopen: Checked %d (want 3), Last %d (want 3), Problem %+v, err %v", v.Checked, v.Last, v.Problem, err)
	}
}

// An audit directory that already exists open to other users is made 0700,
// like auth/ (auth spec §5.1, final review): MkdirAll leaves an existing one
// as it is, and the trail names every principal and address. Tightened says
// so, for the start to warn.
func TestOpenTightensALooseDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "audit")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	l, err := Open(dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	fi, err := os.Stat(dir)
	if err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("mode %v, %v", fi.Mode().Perm(), err)
	}
	if !l.Tightened() {
		t.Error("Tightened is false")
	}
	again, err := Open(dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	if again.Tightened() {
		t.Error("Tightened on a private directory")
	}
}
