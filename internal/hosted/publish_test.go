package hosted

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/audit"
	"github.com/jonhicks/kissmirror/internal/authz"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/store"
)

func TestPublishStoresTheFileItsRecordAndItsRow(t *testing.T) {
	g := newRig(t)
	u := g.upload("dist/v1/tool.tar.gz", "the bytes")
	u.Version = "1.0"
	u.Format = json.RawMessage(`{"x":1}`)
	m, err := g.svc.Publish(ctx, u)
	if err != nil {
		t.Fatal(err)
	}
	if m.SHA256 != sum("the bytes") || m.Size != 9 || m.Record == nil {
		t.Fatalf("meta %+v", m)
	}
	got, err := g.st.Stat(ctx, g.id("dist/v1/tool.tar.gz"))
	if err != nil {
		t.Fatal(err)
	}
	rec := got.Record
	if rec == nil || rec.Package != "dist/v1/tool.tar.gz" || rec.Version != "1.0" || !rec.PublishedAt.Equal(g.clock.now()) ||
		rec.PublishedBy != (store.Publisher{Actor: "ci-bot", Token: "tok123", IP: "10.0.0.7"}) || compact(rec.Format) != `{"x":1}` {
		t.Errorf("record %+v", rec)
	}
	if got.ContentType != "text/plain" || got.Kind != store.KindRaw || got.LastModified != "Sat, 26 Sep 2026 12:00:00 GMT" {
		t.Errorf("sidecar %+v", got)
	}
	if body, _ := g.held("dist/v1/tool.tar.gz"); body != "the bytes" {
		t.Errorf("stored %q", body)
	}
	row, ok, err := g.ix.Get("tools", store.HostedUpstream, "dist/v1/tool.tar.gz")
	if err != nil || !ok || row.Version != "1.0" || row.SHA256 != sum("the bytes") {
		t.Errorf("row %+v %v %v", row, ok, err)
	}
	calls := g.audit.recorded()
	if len(calls) != 1 {
		t.Fatalf("audit calls %+v", calls)
	}
	c := calls[0]
	if c.action != audit.ActionPublish || c.result != audit.ResultOK || c.repo != "tools" || c.key != "dist/v1/tool.tar.gz" ||
		c.detail["sha256"] != sum("the bytes") || c.detail["size"] != int64(9) || c.actor != "ci-bot" || c.token != "tok123" {
		t.Errorf("audit %+v", c)
	}
	if _, ok := c.detail["hash"]; ok {
		t.Error("the audit writer drops a hash key: sha256 it is (ruling R19)")
	}
	if g.uploads(resultPublished) != 1 {
		t.Errorf("published %d", g.uploads(resultPublished))
	}
	if !g.tmpIsEmpty() {
		t.Error("tmp/ is not empty")
	}
}

// The audit record is written before the commit (hosted spec §6.1 step 5):
// when the auditor is asked, nothing is stored yet.
func TestPublishAuditsBeforeItCommits(t *testing.T) {
	g := newRig(t)
	var storedAtAudit []bool
	g.audit.before = func(c auditCall) {
		if c.action == audit.ActionPublish {
			_, held := g.held("a.txt")
			storedAtAudit = append(storedAtAudit, held)
		}
	}
	g.mustPublish("a.txt", "a")
	if len(storedAtAudit) != 1 || storedAtAudit[0] {
		t.Errorf("stored when audited: %v", storedAtAudit)
	}
}

// Fail closed: an upload whose record cannot be written is not stored.
func TestPublishWithTheAuditLogDownStoresNothing(t *testing.T) {
	g := newRig(t)
	g.audit.failing(audit.ResultOK, true)
	_, err := g.publish("a.txt", "a")
	wantErr(t, err, ErrUnaudited)
	wantErr(t, err, authz.ErrAuditUnavailable)
	if _, held := g.held("a.txt"); held {
		t.Error("stored without an audit record")
	}
	if _, ok, _ := g.ix.Get("tools", store.HostedUpstream, "a.txt"); ok {
		t.Error("indexed without an audit record")
	}
	if !g.tmpIsEmpty() {
		t.Error("the staged file was left in tmp/")
	}
	if g.uploads(resultFailed) != 1 {
		t.Errorf("failed %d", g.uploads(resultFailed))
	}
	// And an overwrite the same: the old file stays.
	g.audit.failing(audit.ResultOK, false)
	g.repo.Overwrite = true
	g.mustPublish("b.txt", "old")
	g.audit.failing(audit.ResultOK, true)
	_, err = g.publish("b.txt", "new")
	wantErr(t, err, ErrUnaudited)
	if body, _ := g.held("b.txt"); body != "old" {
		t.Errorf("b.txt holds %q", body)
	}
}

func TestPublishIdenticalRetryWritesNothing(t *testing.T) {
	g := newRig(t)
	first := g.mustPublish("dir/a.txt", "same")
	g.clock.advance(time.Hour)
	m, err := g.publish("dir/a.txt", "same")
	wantErr(t, err, ErrIdentical)
	if m == nil || m.SHA256 != first.SHA256 || !m.Record.PublishedAt.Equal(first.Record.PublishedAt) {
		t.Errorf("the identical answer carries what is stored: %+v", m)
	}
	if n := len(g.audit.recorded()); n != 1 {
		t.Errorf("%d audit records, want the first publish's only", n)
	}
	if g.uploads(resultIdentical) != 1 || !g.tmpIsEmpty() {
		t.Errorf("identical %d, tmp empty %v", g.uploads(resultIdentical), g.tmpIsEmpty())
	}
	// Under overwrite too: nothing to replace.
	g.repo.Overwrite = true
	_, err = g.publish("dir/a.txt", "same")
	wantErr(t, err, ErrIdentical)
}

func TestPublishOverAnotherFileNeedsOverwrite(t *testing.T) {
	g := newRig(t)
	g.mustPublish("a.txt", "one")
	_, err := g.publish("a.txt", "two")
	wantErr(t, err, ErrExists)
	if body, _ := g.held("a.txt"); body != "one" {
		t.Errorf("a refused publish replaced the file: %q", body)
	}
	calls := g.audit.recorded()
	if last := calls[len(calls)-1]; last.action != audit.ActionPublish || last.result != audit.ResultRefused ||
		last.detail["reason"] != "exists" || last.detail["old_sha256"] != sum("one") {
		t.Errorf("refusal record %+v", last)
	}

	g.repo.Overwrite = true
	g.clock.advance(time.Minute)
	m, err := g.publish("a.txt", "two")
	if err != nil {
		t.Fatal(err)
	}
	if body, _ := g.held("a.txt"); body != "two" || !m.Record.PublishedAt.Equal(g.clock.now()) {
		t.Errorf("overwrite: %q, %+v", body, m.Record)
	}
	calls = g.audit.recorded()
	last := calls[len(calls)-1]
	if last.action != audit.ActionOverwrite || last.result != audit.ResultOK ||
		last.detail["old_sha256"] != sum("one") || last.detail["new_sha256"] != sum("two") {
		t.Errorf("overwrite record %+v", last)
	}
	// An overwrite leaves no tombstone: the path stays in use.
	if ok, _ := g.svc.Tombstoned(ctx, "tools", "a.txt"); ok {
		t.Error("an overwrite wrote a tombstone")
	}
}

func TestPublishRefusesAReadOnlyRepoAndBadKeys(t *testing.T) {
	g := newRig(t, func(r *config.Repo) { r.ReadOnly = true })
	u := g.upload("a.txt", "a")
	u.Body = failingReader{t}
	_, err := g.svc.Publish(ctx, u)
	wantErr(t, err, ErrReadOnly)
	// Refused, audited and counted, before a byte is read (Plan P final
	// review, ruling R-T8 reversed).
	calls := g.audit.recorded()
	if len(calls) != 1 || calls[0].action != audit.ActionPublish || calls[0].result != audit.ResultRefused ||
		calls[0].key != "a.txt" || calls[0].detail["reason"] != "read_only" {
		t.Errorf("records %+v", calls)
	}
	if v := metricValue(g, `kissmirror_hosted_uploads_total{repo="tools",result="refused"}`); v != "1" {
		t.Errorf("refused uploads %q", v)
	}

	g = newRig(t)
	for _, key := range []string{"", "a//b", "../a", "a/./b", "a\x00b", strings.Repeat("k", 251), strings.Repeat("a/", 1100) + "b"} {
		u := g.upload(key, "a")
		u.Body = failingReader{t}
		if _, err := g.svc.Publish(ctx, u); !errors.Is(err, store.ErrInvalidKey) {
			t.Errorf("key %.40q: %v", key, err)
		}
	}
	proxy := &config.Repo{Name: "tools", Format: config.FormatRaw}
	if _, err := g.svc.Publish(ctx, Upload{Repo: proxy, Key: "a", Body: failingReader{t}}); err == nil {
		t.Error("a proxy repo was published to")
	}
}

// max_upload: a declared length over it is refused before a byte is read, and
// a body without one is cut once it passes it (hosted spec §6.1 step 2).
func TestPublishCutsAtMaxUpload(t *testing.T) {
	g := newRig(t, func(r *config.Repo) { r.MaxUpload = 1000 })
	u := g.upload("big", "")
	u.Body, u.Length = failingReader{t}, 1001
	_, err := g.svc.Publish(ctx, u)
	wantErr(t, err, ErrTooLarge)

	// A chunked body: read no further than one byte past the limit.
	src := &countingReader{r: strings.NewReader(strings.Repeat("x", 10000))}
	u = g.upload("big", "")
	u.Body, u.Length = src, -1
	_, err = g.svc.Publish(ctx, u)
	wantErr(t, err, ErrTooLarge)
	if src.n > 1001 {
		t.Errorf("read %d bytes of a body limited to 1000", src.n)
	}
	// Exactly the limit passes.
	u = g.upload("fits", strings.Repeat("x", 1000))
	u.Length = -1
	if _, err := g.svc.Publish(ctx, u); err != nil {
		t.Fatal(err)
	}
	if g.uploads(resultTooLarge) != 2 || !g.tmpIsEmpty() {
		t.Errorf("too_large %d, tmp empty %v", g.uploads(resultTooLarge), g.tmpIsEmpty())
	}
	for _, c := range g.audit.recorded()[:2] {
		if c.result != audit.ResultRefused || c.detail["reason"] != "too large" {
			t.Errorf("record %+v", c)
		}
	}
}

type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

type brokenReader struct{}

func (brokenReader) Read([]byte) (int, error) { return 0, errors.New("connection reset") }

func TestPublishOfABodyThatBreaksStoresNothing(t *testing.T) {
	g := newRig(t)
	u := g.upload("a.txt", "short")
	u.Length = 10 // the client announced more than it sent
	_, err := g.svc.Publish(ctx, u)
	wantErr(t, err, ErrBody)
	u = g.upload("a.txt", "")
	u.Body, u.Length = io.MultiReader(strings.NewReader("some"), brokenReader{}), -1
	_, err = g.svc.Publish(ctx, u)
	wantErr(t, err, ErrBody)
	if _, held := g.held("a.txt"); held || !g.tmpIsEmpty() || len(g.audit.recorded()) != 0 {
		t.Errorf("held %v, tmp empty %v, audit %v", held, g.tmpIsEmpty(), g.audit.recorded())
	}
	if g.uploads(resultFailed) != 2 {
		t.Errorf("failed %d", g.uploads(resultFailed))
	}
}

// A record no sidecar can carry is refused before its audit record.
func TestPublishValidatesTheRecordBeforeTheAudit(t *testing.T) {
	g := newRig(t)
	u := g.upload("a.txt", "a")
	u.Version = strings.Repeat("v", 300)
	_, err := g.svc.Publish(ctx, u)
	if err == nil || !strings.Contains(err.Error(), "version") {
		t.Fatalf("err %v", err)
	}
	for _, c := range g.audit.recorded() {
		if c.result == audit.ResultOK {
			t.Errorf("audited as published: %+v", c)
		}
	}
	if _, held := g.held("a.txt"); held {
		t.Error("stored")
	}
}

// A commit that fails after the audit record gets a publish.failed record.
func TestPublishCommitFailureIsAudited(t *testing.T) {
	g := newRig(t)
	g.mustPublish("a", "file")
	// "a" is a file, so "a/b" cannot be stored (spec §4.3).
	_, err := g.publish("a/b", "under a file")
	if err == nil || errors.Is(err, ErrExists) {
		t.Fatalf("err %v", err)
	}
	calls := g.audit.recorded()
	if len(calls) != 3 || calls[1].action != audit.ActionPublish || calls[1].result != audit.ResultOK ||
		calls[2].action != audit.ActionPublishFailed || calls[2].result != audit.ResultFailed || calls[2].detail["error"] == nil {
		t.Errorf("records %+v", calls)
	}
	if !g.tmpIsEmpty() || g.uploads(resultFailed) != 1 {
		t.Errorf("tmp empty %v, failed %d", g.tmpIsEmpty(), g.uploads(resultFailed))
	}
}

// Concurrent uploads of one path are serialised by the package lock: one
// publishes, every other finds it and is refused, never both stored.
func TestConcurrentPublishesOfOnePathAreSerialised(t *testing.T) {
	g := newRig(t)
	const n = 16
	var wg sync.WaitGroup
	errs := make([]error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = g.svc.Publish(ctx, g.upload("dir/same.txt", fmt.Sprintf("body %d", i)))
		}()
	}
	wg.Wait()
	ok := 0
	for _, err := range errs {
		switch {
		case err == nil:
			ok++
		case !errors.Is(err, ErrExists):
			t.Errorf("unexpected %v", err)
		}
	}
	if ok != 1 {
		t.Fatalf("%d publishes succeeded, want 1", ok)
	}
	published := 0
	for _, c := range g.audit.recorded() {
		if c.action == audit.ActionPublish && c.result == audit.ResultOK {
			published++
		}
	}
	if published != 1 {
		t.Errorf("%d publish records, want 1", published)
	}
	if !g.tmpIsEmpty() {
		t.Error("tmp/ is not empty")
	}
}

// Check runs under the package lock, on the staged file, before the audit.
func TestPublishCheckRunsUnderThePackageLock(t *testing.T) {
	g := newRig(t)
	u := g.upload("dir/a.txt", "checked")
	var sawLocked bool
	u.Check = func(st Staged) (Derived, error) {
		if st.SHA256 != sum("checked") || st.Size != 7 {
			t.Errorf("staged %+v", st)
		}
		if b, err := os.ReadFile(st.Path); err != nil || string(b) != "checked" {
			t.Errorf("staged file %q %v", b, err)
		}
		got := make(chan struct{})
		go func() { g.eng.PackageLock("tools", "dir/a.txt")(); close(got) }()
		select {
		case <-got:
		case <-time.After(50 * time.Millisecond):
			sawLocked = true
		}
		if len(g.audit.recorded()) != 0 {
			t.Error("audited before the check")
		}
		return Derived{}, nil
	}
	if _, err := g.svc.Publish(ctx, u); err != nil {
		t.Fatal(err)
	}
	if !sawLocked {
		t.Error("the check ran without the package lock")
	}

	u = g.upload("dir/b.txt", "refused")
	errBad := errors.New("raw: that is not allowed")
	u.Check = func(Staged) (Derived, error) { return Derived{}, errBad }
	_, err := g.svc.Publish(ctx, u)
	wantErr(t, err, errBad)
	for _, key := range []string{"dir/b.txt"} {
		if _, held := g.held(key); held {
			t.Errorf("%s stored", key)
		}
	}
	if !g.tmpIsEmpty() {
		t.Error("tmp/ is not empty")
	}
}

// A full disk while the body streams is ErrNoSpace (507), as is one that has
// no room for a temporary file at all; the event is raised once.
func TestPublishOnAFullDisk(t *testing.T) {
	g := newRig(t)
	defer func(w func(*os.File) io.Writer) { stageWriter = w }(stageWriter)
	stageWriter = func(f *os.File) io.Writer { return enospcWriter{} }
	for i := 0; i < 2; i++ {
		_, err := g.publish("a.txt", "a")
		wantErr(t, err, ErrNoSpace)
	}
	stageWriter = func(f *os.File) io.Writer { return f }
	g.st.tempErr = &os.PathError{Op: "open", Path: "tmp/dl", Err: syscall.ENOSPC}
	_, err := g.publish("a.txt", "a")
	wantErr(t, err, ErrNoSpace)
	if !g.tmpIsEmpty() || g.uploads(resultNoSpace) != 3 {
		t.Errorf("tmp empty %v, no_space %d", g.tmpIsEmpty(), g.uploads(resultNoSpace))
	}
	for _, c := range g.audit.recorded() {
		if c.result != audit.ResultRefused || c.detail["reason"] != "no space" {
			t.Errorf("record %+v", c)
		}
	}
	warns := 0
	for _, ev := range g.events.Recent() {
		if ev.Repo == "tools" && ev.Level == "warn" && strings.Contains(ev.Message, "uploads are refused") {
			warns++
		}
	}
	if warns != 1 {
		t.Errorf("%d warnings, want one per change of state", warns)
	}
	g.st.tempErr = nil
	g.mustPublish("a.txt", "a")
	if ev := g.events.Recent()[0]; ev.Level != "info" || !strings.Contains(ev.Message, "accepted again") {
		t.Errorf("last event %+v", ev)
	}
}

type enospcWriter struct{}

func (enospcWriter) Write([]byte) (int, error) {
	return 0, &os.PathError{Op: "write", Path: "tmp/dl", Err: syscall.ENOSPC}
}

// CanStore: under min_free after the upload, a cleanup for a full disk runs
// at most once a minute, and the upload is refused before its body is read.
func TestCanStoreRunsCleanupOnceAMinute(t *testing.T) {
	g := newRig(t) // min_free is 1 MiB
	g.st.setUsage(1<<20+100, 1<<30)
	if err := g.svc.CanStore(ctx, 100); err != nil {
		t.Fatalf("100 bytes fit: %v", err)
	}
	if g.cleanups != 0 {
		t.Error("a cleanup ran with room to spare")
	}
	wantErr(t, g.svc.CanStore(ctx, 101), ErrNoSpace)
	if g.cleanups != 1 {
		t.Fatalf("%d cleanups, want 1", g.cleanups)
	}
	wantErr(t, g.svc.CanStore(ctx, 101), ErrNoSpace)
	if g.cleanups != 1 {
		t.Errorf("%d cleanups within a minute, want 1", g.cleanups)
	}
	g.clock.advance(time.Minute)
	g.cleanup = func() { g.st.setUsage(1<<21, 1<<30) }
	if err := g.svc.CanStore(ctx, 101); err != nil {
		t.Errorf("the cleanup made room: %v", err)
	}
	if g.cleanups != 2 {
		t.Errorf("%d cleanups, want 2", g.cleanups)
	}

	// An upload with no length on a disk already under min_free is
	// refused before a byte of its body is read, audited, with the event.
	g.st.setUsage(1<<20-1, 1<<30)
	g.clock.advance(time.Minute)
	g.cleanup = nil
	u := g.upload("a.txt", "")
	u.Body, u.Length = failingReader{t}, -1
	_, err := g.svc.Publish(ctx, u)
	wantErr(t, err, ErrNoSpace)
	calls := g.audit.recorded()
	if len(calls) != 1 || calls[0].detail["reason"] != "no space" || calls[0].result != audit.ResultRefused {
		t.Errorf("records %+v", calls)
	}

	// A disk whose usage cannot be read refuses nothing.
	g.st.usageErr = errors.New("statfs")
	if err := g.svc.CanStore(ctx, 1<<40); err != nil {
		t.Errorf("unreadable usage: %v", err)
	}
}

func TestUploadsSeriesArePreSeeded(t *testing.T) {
	g := newRig(t)
	var b strings.Builder
	if err := g.reg.WriteText(&b); err != nil {
		t.Fatal(err)
	}
	for _, r := range uploadResults {
		want := fmt.Sprintf(`kissmirror_hosted_uploads_total{repo="tools",result="%s"} 0`, r)
		if !strings.Contains(b.String(), want) {
			t.Errorf("missing %s", want)
		}
	}
}

func compact(b []byte) string {
	var out bytes.Buffer
	if err := json.Compact(&out, b); err != nil {
		return err.Error()
	}
	return out.String()
}

// An object that does not match its sidecar (an overwrite cut between its
// two renames, a copy that lost its times) is replaced by an upload only
// where the repo allows overwriting, audited as an overwrite of what the
// sidecar describes; elsewhere the upload is refused and the pair left as it
// is (Plan P ruling R25).
func TestPublishOverAnUndescribedObject(t *testing.T) {
	g := newRig(t)
	g.mustPublish("a.txt", "one")
	object := filepath.Join(g.st.Root(), "objects", "tools", store.HostedUpstream, "a.txt")
	old := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := os.Chtimes(object, old, old); err != nil {
		t.Fatal(err)
	}

	_, err := g.publish("a.txt", "two")
	wantErr(t, err, ErrUndescribed)
	wantErr(t, err, ErrExists)
	if b, _ := os.ReadFile(object); string(b) != "one" {
		t.Fatalf("a refused upload replaced the object: %q", b)
	}
	calls := g.audit.recorded()
	if last := calls[len(calls)-1]; last.action != audit.ActionPublish || last.result != audit.ResultRefused ||
		last.detail["reason"] != "undescribed" || last.detail["old_sha256"] != sum("one") {
		t.Errorf("refusal record %+v", last)
	}

	g.repo.Overwrite = true
	g.clock.advance(time.Minute)
	if _, err := g.publish("a.txt", "two"); err != nil {
		t.Fatal(err)
	}
	if body, ok := g.held("a.txt"); !ok || body != "two" {
		t.Fatalf("after the overwrite: %q %v", body, ok)
	}
	calls = g.audit.recorded()
	if last := calls[len(calls)-1]; last.action != audit.ActionOverwrite || last.result != audit.ResultOK ||
		last.detail["old_sha256"] != sum("one") || last.detail["new_sha256"] != sum("two") || last.detail["undescribed"] != true {
		t.Errorf("overwrite record %+v", last)
	}
}

// An upload of unknown length asks the disk for min_free only, not for
// max_upload (review I1, ruling R22 amended): a chunked upload of a few
// bytes is stored with 5 GiB free under a max_upload of 10 GiB, and no
// cleanup runs for it. One that outgrows the disk meets ENOSPC while it is
// staged, and that is the 507.
func TestAChunkedUploadAsksOnlyForMinFree(t *testing.T) {
	g := newRig(t, func(r *config.Repo) { r.MaxUpload = 10 << 30 })
	g.st.setUsage(5<<30, 200<<30)
	g.cfg.Cleanup.MinFree = config.MinFree{Bytes: 1 << 30}
	u := g.upload("x", "tiny")
	u.Length = -1
	if _, err := g.svc.Publish(ctx, u); err != nil {
		t.Fatalf("a 4-byte chunked upload with 4 GiB to spare: %v", err)
	}
	if g.cleanups != 0 {
		t.Errorf("%d cleanups for an upload that fits", g.cleanups)
	}

	defer func(w func(*os.File) io.Writer) { stageWriter = w }(stageWriter)
	stageWriter = func(f *os.File) io.Writer { return enospcWriter{} }
	u = g.upload("y", "more than the disk holds")
	u.Length = -1
	_, err := g.svc.Publish(ctx, u)
	wantErr(t, err, ErrNoSpace)
	if g.uploads(resultNoSpace) != 1 {
		t.Errorf("no_space %d", g.uploads(resultNoSpace))
	}
}

// A lost original (its sidecar stands, its bytes are gone) is not a free
// key (review I4): other bytes are refused under overwrite: false, with the
// sidecar kept as the evidence; the same bytes restore it, audited as a
// publish that says so, under the record that was there; and under
// overwrite: true other bytes are an overwrite of what the sidecar names.
func TestPublishOverALostOriginal(t *testing.T) {
	g := newRig(t)
	first := g.mustPublish("d/f", "original")
	if err := g.svc.Hold(ctx, admin, g.repo, "d/f", "evidence"); err != nil {
		t.Fatal(err)
	}
	object := filepath.Join(g.st.Root(), "objects", "tools", store.HostedUpstream, "d", "f")
	lose := func() {
		t.Helper()
		if err := os.Remove(object); err != nil {
			t.Fatal(err)
		}
	}
	lose()
	g.audit.reset()
	g.clock.advance(time.Hour)

	// Held, the lost original's hold stands against other bytes.
	_, err := g.publish("d/f", "impostor")
	wantErr(t, err, ErrHeld)
	if _, stored := g.held("d/f"); stored {
		t.Fatal("other bytes took the key of a lost, held original")
	}

	g.audit.reset()
	m, err := g.publish("d/f", "original")
	if err != nil {
		t.Fatalf("a restore: %v", err)
	}
	if body, _ := g.held("d/f"); body != "original" {
		t.Errorf("restored %q", body)
	}
	if m.Record.Hold == nil || m.Record.Hold.Reason != "evidence" || !m.Record.PublishedAt.Equal(first.Record.PublishedAt) ||
		m.LastModified != first.LastModified {
		t.Errorf("the restore's record %+v, %s", m.Record, m.LastModified)
	}
	if c := g.audit.recorded(); len(c) != 1 || c[0].action != audit.ActionPublish || c[0].result != audit.ResultOK || c[0].detail["restore"] != true {
		t.Errorf("audit %+v", c)
	}

	// Released and lost again: other bytes are refused as lost.
	if err := g.svc.Release(ctx, admin, g.repo, "d/f"); err != nil {
		t.Fatal(err)
	}
	lose()
	g.audit.reset()
	_, err = g.publish("d/f", "impostor")
	wantErr(t, err, ErrLost)
	wantErr(t, err, ErrExists)
	if _, stored := g.held("d/f"); stored {
		t.Fatal("other bytes took the key of a lost original")
	}
	if m, err := g.st.Sidecar(ctx, g.id("d/f")); err != nil || m.SHA256 != sum("original") {
		t.Fatalf("the evidence: %+v %v", m, err)
	}
	if c := g.audit.recorded(); len(c) != 1 || c[0].result != audit.ResultRefused || c[0].detail["reason"] != "lost" ||
		c[0].detail["old_sha256"] != sum("original") {
		t.Errorf("audit %+v", c)
	}

	// Overwrite: other bytes over a lost original that is not held.
	g.repo.Overwrite = true
	g.audit.reset()
	if _, err := g.publish("d/f", "replacement"); err != nil {
		t.Fatal(err)
	}
	if c := g.audit.recorded(); len(c) != 1 || c[0].action != audit.ActionOverwrite || c[0].detail["old_sha256"] != sum("original") ||
		c[0].detail["lost"] != true {
		t.Errorf("audit %+v", c)
	}
}

// CanStore never waits long for a cleanup another upload runs (review I5):
// behind one that takes its time, a second upload short of room is told 507
// after cleanupWait, not when the cleanup ends.
func TestCanStoreDoesNotWaitForARunningCleanup(t *testing.T) {
	defer func(d time.Duration) { cleanupWait = d }(cleanupWait)
	cleanupWait = 100 * time.Millisecond
	g := newRig(t) // min_free is 1 MiB
	g.st.setUsage(1<<20, 1<<30)
	release, started := make(chan struct{}), make(chan struct{})
	g.cleanup = func() {
		close(started)
		<-release
	}
	first := make(chan error, 1)
	go func() { first <- g.svc.CanStore(ctx, 10) }()
	<-started
	// The first one's cleanup ends in three seconds, whatever happens.
	timer := time.AfterFunc(3*time.Second, func() { close(release) })
	defer timer.Stop()
	begin := time.Now()
	wantErr(t, g.svc.CanStore(ctx, 10), ErrNoSpace)
	if took := time.Since(begin); took > 2*time.Second {
		t.Errorf("the second upload waited %v for the first one's cleanup", took)
	}
	wantErr(t, <-first, ErrNoSpace)
}

// An original whose sidecar cannot be read is not a free key: no upload
// replaces it, in a repo that allows overwriting or not, whether the bytes
// sent are other or the same, and the refusal is audited with reason
// unreadable (Plan P re-review N1).
func TestPublishOverAnUnreadableSidecar(t *testing.T) {
	for _, overwrite := range []bool{false, true} {
		for name, sidecar := range map[string]func(g *rig) []byte{
			"garbled": func(*rig) []byte { return []byte("{not json") },
			"another object's": func(g *rig) []byte {
				g.mustPublish("d/other", "other")
				b, _ := os.ReadFile(g.sidecarPath("d/other"))
				return b
			},
		} {
			g := newRig(t, func(r *config.Repo) { r.Overwrite = overwrite })
			g.mustPublish("d/f", "original")
			if err := os.WriteFile(g.sidecarPath("d/f"), sidecar(g), 0o600); err != nil {
				t.Fatal(err)
			}
			before := len(g.audit.recorded())
			for _, body := range []string{"impostor", "original"} {
				_, err := g.publish("d/f", body)
				var ue *UnreadableError
				if !errors.As(err, &ue) || !errors.Is(err, ErrUnreadable) || ue.Key != "d/f" {
					t.Fatalf("overwrite %v, %s sidecar, %q: %v, want an UnreadableError", overwrite, name, body, err)
				}
				if !strings.Contains(err.Error(), "restore it from a backup, or ask an admin (kissmirror admin reconcile)") {
					t.Errorf("the error does not say what to do: %v", err)
				}
			}
			if b, err := os.ReadFile(g.objectPath("d/f")); err != nil || string(b) != "original" {
				t.Fatalf("overwrite %v, %s sidecar: the object holds %q (%v)", overwrite, name, b, err)
			}
			calls := g.audit.recorded()[before:]
			if len(calls) != 2 {
				t.Fatalf("audit: %+v, want two refusals", calls)
			}
			for _, c := range calls {
				if c.action != audit.ActionPublish || c.result != audit.ResultRefused || c.detail["reason"] != "unreadable" {
					t.Errorf("audit: %+v, want publish refused, reason unreadable", c)
				}
			}
			if !g.tmpIsEmpty() {
				t.Error("the staged file was left in tmp/")
			}
		}
	}
}

// A client that goes away while its upload waits for the disk is no disk
// without space (Plan P re-review N5): the upload ends with the context's
// error, with no "no space" record, the repo not marked full, and no
// cleanup asked for on its behalf.
func TestAClientThatLeavesIsNotAFullDisk(t *testing.T) {
	for name, busy := range map[string]bool{"while another upload's cleanup runs": true, "before its own": false} {
		g := newRig(t)
		g.st.setUsage(1<<10, 200<<30)
		if busy {
			g.svc.cleaning <- struct{}{}
		}
		c, cancel := context.WithCancel(ctx)
		cancel()
		_, err := g.svc.Publish(c, g.upload("x", "tiny"))
		if busy {
			<-g.svc.cleaning
		}
		if !errors.Is(err, context.Canceled) || errors.Is(err, ErrNoSpace) {
			t.Errorf("%s: %v, want context.Canceled", name, err)
		}
		g.svc.fullMu.Lock()
		full := g.svc.full["tools"]
		g.svc.fullMu.Unlock()
		if full {
			t.Errorf("%s: the repo is marked full", name)
		}
		if calls := g.audit.recorded(); len(calls) != 0 {
			t.Errorf("%s: audit %+v", name, calls)
		}
		if g.cleanups != 0 {
			t.Errorf("%s: %d cleanups for a client that left", name, g.cleanups)
		}
	}
}

// A cleanup refused because a pass runs freed nothing, and does not take the
// once-a-minute slot: the next upload short of room, once the pass is over,
// asks again and gets its room (Plan P re-review N6).
func TestABusyCleanupDoesNotTakeTheSlot(t *testing.T) {
	g := newRig(t)
	g.st.setUsage(1<<10, 200<<30)
	busy := true
	g.svc.d.Cleanup = func(context.Context) error {
		g.cleanups++
		if busy {
			return errors.New("workers: a cleanup pass is running")
		}
		g.st.setUsage(100<<30, 200<<30)
		return nil
	}
	if _, err := g.publish("x", "tiny"); !errors.Is(err, ErrNoSpace) {
		t.Fatalf("while the pass runs: %v, want ErrNoSpace", err)
	}
	busy = false
	g.clock.advance(10 * time.Second)
	if _, err := g.publish("y", "tiny"); err != nil {
		t.Fatalf("the pass is over: %v", err)
	}
	if g.cleanups != 2 {
		t.Errorf("%d cleanups, want 2", g.cleanups)
	}
	// A cleanup that ran takes the slot as before.
	g.st.setUsage(1<<10, 200<<30)
	g.clock.advance(10 * time.Second)
	if _, err := g.publish("z", "tiny"); !errors.Is(err, ErrNoSpace) || g.cleanups != 2 {
		t.Errorf("within the minute of a cleanup that ran: %v, %d cleanups", err, g.cleanups)
	}
}

// metricValue is the value of one series of the rig's registry, by the line
// the text format writes for it, "" when there is none.
func metricValue(g *rig, series string) string {
	g.t.Helper()
	var b strings.Builder
	if err := g.reg.WriteText(&b); err != nil {
		g.t.Fatal(err)
	}
	for _, l := range strings.Split(b.String(), "\n") {
		if name, value, ok := strings.Cut(l, " "); ok && name == series {
			return value
		}
	}
	return ""
}

// What a Check derives from the file goes into the sidecar's record and the
// index row, over what the Upload said; an empty field keeps the Upload's
// (Plan Q ruling Q2).
func TestPublishRecordsWhatTheCheckDerived(t *testing.T) {
	g := newRig(t)
	u := g.upload("dir/a.whl", "wheel")
	u.Name, u.Version = "from-the-form", "0.1"
	u.Check = func(Staged) (Derived, error) {
		return Derived{Name: "from-the-file", Format: json.RawMessage(`{"requires_python":">=3.9"}`),
			Summary: json.RawMessage(`{"requires_python":">=3.9"}`)}, nil
	}
	m, err := g.svc.Publish(ctx, u)
	if err != nil {
		t.Fatal(err)
	}
	if m.Name != "from-the-file" || m.Record.Version != "0.1" || string(m.Record.Format) != `{"requires_python":">=3.9"}` ||
		string(m.Record.Summary) != `{"requires_python":">=3.9"}` {
		t.Fatalf("sidecar %+v, record %+v", m, m.Record)
	}
	stored, err := g.st.Stat(ctx, g.id("dir/a.whl"))
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]string
	if err := json.Unmarshal(stored.Record.Format, &doc); err != nil || stored.Name != "from-the-file" ||
		doc["requires_python"] != ">=3.9" {
		t.Fatalf("stored %+v, format %s, %v", stored, stored.Record.Format, err)
	}
	row, ok, err := g.ix.Get("tools", store.HostedUpstream, "dir/a.whl")
	// The summary reaches the index row (Plan Q ruling Q20), as the
	// sidecar holds it.
	if err != nil || !ok || row.Name != "from-the-file" || row.Version != "0.1" || row.Summary != `{"requires_python":"\u003e=3.9"}` {
		t.Fatalf("row %+v %v %v", row, ok, err)
	}

	u = g.upload("dir/b.whl", "wheel b")
	u.Name, u.Version = "", ""
	u.Check = func(Staged) (Derived, error) { return Derived{Name: "b", Version: "2.0"}, nil }
	m, err = g.svc.Publish(ctx, u)
	if err != nil || m.Name != "b" || m.Record.Version != "2.0" || m.Record.Format != nil || m.Record.Summary != nil {
		t.Fatalf("%+v %v", m, err)
	}
	// What a check derives is held to the sidecar's bounds before the audit
	// record: a version no sidecar can carry is refused, not audited.
	u = g.upload("dir/c.whl", "wheel c")
	u.Check = func(Staged) (Derived, error) { return Derived{Version: strings.Repeat("9", 300)}, nil }
	_, err = g.svc.Publish(ctx, u)
	if err == nil {
		t.Fatal("a version of 300 bytes was published")
	}
	// So is a summary past its bound.
	u = g.upload("dir/d.whl", "wheel d")
	u.Check = func(Staged) (Derived, error) {
		return Derived{Summary: json.RawMessage(`{"a":"` + strings.Repeat("x", store.MaxRecordSummary) + `"}`)}, nil
	}
	if _, err = g.svc.Publish(ctx, u); err == nil {
		t.Fatal("a summary past its bound was published")
	}
	for _, c := range g.audit.recorded() {
		if (c.key == "dir/c.whl" || c.key == "dir/d.whl") && c.result == audit.ResultOK {
			t.Errorf("audited %+v", c)
		}
	}
}

// A Check's ErrIdentical is honoured only over an object that is stored and
// described (Plan P carry-over a): over a free key, a lost original or bytes
// that do not match their sidecar nothing is stored that the upload could be
// identical to, and answering "identical" would tell the client its file is
// there. It is refused as the format's mistake, audited and counted.
func TestACheckIsIdenticalOnlyToWhatIsStored(t *testing.T) {
	identical := func(Staged) (Derived, error) { return Derived{}, ErrIdentical }

	g := newRig(t, func(r *config.Repo) { r.Overwrite = true })
	u := g.upload("free.txt", "new")
	u.Check = identical
	m, err := g.svc.Publish(ctx, u)
	wantErr(t, err, ErrInternal)
	if errors.Is(err, ErrIdentical) || m != nil {
		t.Fatalf("free key: %+v, %v", m, err)
	}
	if _, held := g.held("free.txt"); held || !g.tmpIsEmpty() {
		t.Fatal("stored, or tmp/ not empty")
	}
	if g.uploads(resultIdentical) != 0 || g.uploads(resultRefused) != 1 {
		t.Errorf("identical %d, refused %d", g.uploads(resultIdentical), g.uploads(resultRefused))
	}
	calls := g.audit.recorded()
	if len(calls) != 1 || calls[0].action != audit.ActionPublish || calls[0].result != audit.ResultRefused {
		t.Fatalf("audit %+v", calls)
	}

	// Over an object that is stored and described (other bytes, so that
	// the check runs, in a repo that allows overwriting), it is honoured:
	// the stored sidecar, nothing written.
	old := g.mustPublish("there.txt", "old")
	u = g.upload("there.txt", "other")
	u.Check = identical
	m, err = g.svc.Publish(ctx, u)
	wantErr(t, err, ErrIdentical)
	if m == nil || m.SHA256 != old.SHA256 {
		t.Fatalf("stored %+v", m)
	}
	if b, _ := g.held("there.txt"); b != "old" {
		t.Fatalf("there.txt holds %q", b)
	}

	// Over bytes that do not match their sidecar.
	g.mustPublish("undescribed.txt", "one")
	p := filepath.Join(g.st.Root(), "objects", "tools", store.HostedUpstream, "undescribed.txt")
	if err := os.WriteFile(p, []byte("two"), 0o644); err != nil {
		t.Fatal(err)
	}
	u = g.upload("undescribed.txt", "three")
	u.Check = identical
	_, err = g.svc.Publish(ctx, u)
	wantErr(t, err, ErrInternal)
	if errors.Is(err, ErrIdentical) {
		t.Fatal("identical to an undescribed object")
	}

	// Over a lost original.
	g.mustPublish("lost.txt", "gone")
	if err := os.Remove(filepath.Join(g.st.Root(), "objects", "tools", store.HostedUpstream, "lost.txt")); err != nil {
		t.Fatal(err)
	}
	u = g.upload("lost.txt", "other bytes")
	u.Check = identical
	_, err = g.svc.Publish(ctx, u)
	wantErr(t, err, ErrInternal)
	if errors.Is(err, ErrIdentical) {
		t.Fatal("identical to a lost original")
	}
}

// An upload whose package is not its key's is the format's mistake (Plan P
// carry-over b, Plan Q ruling Q3): it would be published under a lock that no
// delete or hold of the key takes. It is refused before a byte is read,
// audited failed and counted.
func TestPublishRefusesAPackageThatIsNotTheKeys(t *testing.T) {
	g := newRig(t)
	u := g.upload("dir/a.txt", "x")
	u.Package = "dir"
	u.Body = failingReader{t}
	_, err := g.svc.Publish(ctx, u)
	wantErr(t, err, ErrInternal)
	if _, held := g.held("dir/a.txt"); held {
		t.Fatal("stored")
	}
	calls := g.audit.recorded()
	if len(calls) != 1 || calls[0].action != audit.ActionPublish || calls[0].result != audit.ResultFailed ||
		calls[0].detail["reason"] != "package mismatch" {
		t.Fatalf("audit %+v", calls)
	}
	if g.uploads(resultFailed) != 1 {
		t.Errorf("failed %d", g.uploads(resultFailed))
	}
}
