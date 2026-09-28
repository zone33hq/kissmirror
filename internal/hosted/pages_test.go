package hosted

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/audit"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/store"
)

// Every change of a project bumps its generation and its repo's, and no
// other project's (Plan Q ruling Q12): a publish, a client's delete, a
// retention delete, a hold, a release, a yank, an unyank, and reconcile's
// removals. An identical retry and a refused publish change nothing, and
// bump nothing.
func TestEveryChangeBumpsTheGeneration(t *testing.T) {
	g := pypiRig(t, func(r *config.Repo) {
		r.Retention = []config.RetentionRule{{Match: pattern(`0\..*`), KeepDays: 1}}
		r.RetentionMaxFraction = 1
	})
	if genBucket("tools", "demo") == genBucket("tools", "other") {
		t.Fatal("the test's projects share a bucket")
	}
	g.mustPublishPyPI("other", "other-1.0.tar.gz", "1.0")
	type gens struct{ demo, repo, other uint64 }
	read := func() gens {
		return gens{g.svc.Generation("tools", "demo"), g.svc.Generation("tools", ""), g.svc.Generation("tools", "other")}
	}
	last := read()
	changed := func(what string, want bool) {
		t.Helper()
		now := read()
		if now.other != last.other {
			t.Errorf("%s: the generation of another project moved", what)
		}
		if moved := now.demo != last.demo && now.repo != last.repo; moved != want {
			t.Errorf("%s: generation %+v after %+v, want a change %v", what, now, last, want)
		}
		last = now
	}

	g.clock.advance(-30 * 24 * time.Hour)
	g.mustPublishPyPI("demo", "demo-0.1.tar.gz", "0.1")
	g.clock.advance(30 * 24 * time.Hour)
	changed("publish", true)
	if _, err := g.svc.Publish(ctx, g.pypiUpload("demo", "demo-0.1.tar.gz", "0.1", "bytes of demo-0.1.tar.gz")); !errors.Is(err, ErrIdentical) {
		t.Fatal(err)
	}
	changed("identical", false)
	if _, err := g.svc.Publish(ctx, g.pypiUpload("demo", "demo-0.1.tar.gz", "0.1", "other bytes")); !errors.Is(err, ErrExists) {
		t.Fatal(err)
	}
	changed("refused", false)

	g.mustPublishPyPI("demo", "demo-1.0.tar.gz", "1.0")
	changed("second publish", true)
	for _, op := range []struct {
		name string
		run  func() error
	}{
		{"hold", func() error { return g.svc.Hold(ctx, admin, g.repo, "demo==1.0", "x") }},
		{"release", func() error { return g.svc.Release(ctx, admin, g.repo, "demo==1.0") }},
		{"yank", func() error { return g.svc.Yank(ctx, admin, g.repo, "demo==1.0", "x") }},
		{"unyank", func() error { return g.svc.Unyank(ctx, admin, g.repo, "demo==1.0") }},
		{"delete", func() error {
			return g.svc.Delete(ctx, ci, g.repo, "files/demo/demo-1.0.tar.gz", store.TombstoneDelete)
		}},
		{"retention delete", func() error {
			rep, err := g.svc.Run(ctx, system, g.repo, false)
			if err == nil && rep.Deleted != 1 {
				t.Errorf("report %+v", rep)
			}
			return err
		}},
	} {
		if err := op.run(); err != nil {
			t.Fatalf("%s: %v", op.name, err)
		}
		changed(op.name, true)
	}
	if err := g.svc.Release(ctx, admin, g.repo, "demo==0.1"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	changed("a release of nothing", false)

	// Reconcile's removals: a lost file whose loss an admin accepts.
	g.mustPublishPyPI("demo", "demo-2.0.tar.gz", "2.0")
	changed("third publish", true)
	if err := os.Remove(g.objectPath("files/demo/demo-2.0.tar.gz")); err != nil {
		t.Fatal(err)
	}
	if rep, err := g.svc.AcceptMissing(ctx, admin, g.repo); err != nil || rep.Objects != 1 {
		t.Fatalf("accept missing %+v %v", rep, err)
	}
	changed("accept missing", true)

	// A delete a crash cut short, which reconcile finishes.
	m := g.mustPublishPyPI("demo", "demo-3.0.tar.gz", "3.0")
	changed("fourth publish", true)
	g.clock.advance(time.Hour)
	tb := store.Tombstone{Repo: "tools", Key: m.Key, DeletedAt: g.clock.now(), DeletedBy: store.Publisher{Actor: "ci-bot"},
		SHA256: m.SHA256, Reason: store.TombstoneDelete}
	doc, _ := tb.Encode()
	if err := g.st.PutRecord(ctx, tb.RecordKey(), doc); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(g.objectPath(m.Key)); err != nil {
		t.Fatal(err)
	}
	if done, err := g.svc.FinishDeleted(ctx, g.id(m.Key), m.SHA256, m.Record.PublishedAt); err != nil || !done {
		t.Fatalf("finish deleted %v %v", done, err)
	}
	changed("finish deleted", true)
}

// The generations of two services never meet: each has its own epoch, far
// from the other's, so a page cached, or an ETag a client kept, from before
// a restart is never taken for a current one.
func TestGenerationsOfTwoServicesDiffer(t *testing.T) {
	a, b := pypiRig(t), pypiRig(t)
	for _, p := range []string{"", "demo"} {
		ga, gb := a.svc.Generation("tools", p), b.svc.Generation("tools", p)
		if ga == 0 || gb == 0 || ga == gb {
			t.Errorf("%q: %d and %d", p, ga, gb)
		}
		if d := int64(gb - ga); d > -1<<32 && d < 1<<32 {
			t.Errorf("%q: epochs %d apart", p, d)
		}
	}
	if a.svc.Generation("nope", "") != a.svc.Generation("elsewhere", "") {
		t.Error("a repo that is not hosted has a generation of its own")
	}
}

// Rows are the index rows of one project's files, in key order, with the
// record's version, state, state reason and summary: a page is rendered
// from them without reading a sidecar (Plan Q rulings Q12, Q20).
func TestRows(t *testing.T) {
	g := pypiRig(t)
	g.mustPublishPyPI("demo", "demo-1.0.tar.gz", "1.0")
	u := g.pypiUpload("demo", "demo-1.0-py3-none-any.whl", "1.0", "a wheel")
	u.Check = func(Staged) (Derived, error) {
		return Derived{Summary: json.RawMessage(`{"requires_python":">=3.9","metadata_sha256":"ab"}`)}, nil
	}
	if _, err := g.svc.Publish(ctx, u); err != nil {
		t.Fatal(err)
	}
	g.mustPublishPyPI("demo-cli", "demo_cli-1.0.tar.gz", "1.0")
	g.mustPublishPyPI("demox", "demox-1.0.tar.gz", "1.0")
	if err := g.svc.Yank(ctx, admin, g.repo, "demo==1.0", "broken build"); err != nil {
		t.Fatal(err)
	}
	rows, err := g.svc.Rows(ctx, "tools", "demo")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].Key != "files/demo/demo-1.0-py3-none-any.whl" || rows[1].Key != "files/demo/demo-1.0.tar.gz" {
		t.Fatalf("rows %+v", rows)
	}
	w := rows[0]
	var summary map[string]string
	if err := json.Unmarshal([]byte(w.Summary), &summary); err != nil || summary["requires_python"] != ">=3.9" ||
		w.Version != "1.0" || w.State != store.StateYanked || w.StateReason != "broken build" || w.SHA256 == "" {
		t.Fatalf("row %+v (%v)", w, err)
	}
	if rows[1].Summary != "" {
		t.Errorf("a file without a summary: %q", rows[1].Summary)
	}
	if rows, err := g.svc.Rows(ctx, "tools", "nothing"); err != nil || len(rows) != 0 {
		t.Fatalf("no project: %v %v", rows, err)
	}

	for _, project := range []string{"", "a/b", "..", strings.Repeat("x", 5000)} {
		if _, err := g.svc.Rows(ctx, "tools", project); !errors.Is(err, ErrInvalid) {
			t.Errorf("%q: %v", project, err)
		}
	}
	raw := newRig(t)
	if _, err := raw.svc.Rows(ctx, "tools", "demo"); !errors.Is(err, ErrInvalid) {
		t.Errorf("raw: %v", err)
	}
	if _, err := g.svc.Rows(ctx, "nope", "demo"); err == nil {
		t.Error("a repo that is not configured")
	}
	g.svc.d.Index = notReady{g.ix}
	if _, err := g.svc.Rows(ctx, "tools", "demo"); !errors.Is(err, ErrIndexNotReady) {
		t.Errorf("index not ready: %v", err)
	}
}

// Record is one file's sidecar with its record, or ErrNotFound when what is
// stored there cannot be served, or an *UnreadableError (Plan Q ruling Q20).
func TestRecord(t *testing.T) {
	g := pypiRig(t)
	u := g.pypiUpload("demo", "demo-1.0-py3-none-any.whl", "1.0", "a wheel")
	u.Check = func(Staged) (Derived, error) {
		return Derived{Format: json.RawMessage(`{"metadata":"TWV0YWRhdGE="}`)}, nil
	}
	if _, err := g.svc.Publish(ctx, u); err != nil {
		t.Fatal(err)
	}
	m, err := g.svc.Record(ctx, "tools", "files/demo/demo-1.0-py3-none-any.whl")
	if err != nil || m.Record == nil || !strings.Contains(string(m.Record.Format), "TWV0YWRhdGE=") {
		t.Fatalf("record %+v %v", m, err)
	}

	for _, f := range []string{"lost", "undescribed", "unreadable"} {
		g.mustPublishPyPI("demo", "demo-"+f+".tar.gz", "2.0")
	}
	if err := os.Remove(g.objectPath("files/demo/demo-lost.tar.gz")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(g.objectPath("files/demo/demo-undescribed.tar.gz"), []byte("changed"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(g.sidecarPath("files/demo/demo-unreadable.tar.gz"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"files/demo/demo-lost.tar.gz", "files/demo/demo-undescribed.tar.gz", "files/demo/nothing.tar.gz"} {
		if _, err := g.svc.Record(ctx, "tools", key); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s: %v", key, err)
		}
	}
	var ue *UnreadableError
	if _, err := g.svc.Record(ctx, "tools", "files/demo/demo-unreadable.tar.gz"); !errors.As(err, &ue) {
		t.Errorf("unreadable: %v", err)
	}
	if _, err := g.svc.Record(ctx, "tools", "files/../x"); !errors.Is(err, ErrInvalid) {
		t.Errorf("invalid key: %v", err)
	}
	if _, err := g.svc.Record(ctx, "nope", "files/demo/demo-1.0-py3-none-any.whl"); err == nil {
		t.Error("a repo that is not configured")
	}
}

// An upload refused before it had a key is audited as a refused publish and
// counted (Plan Q ruling Q8); what the client wrote is cut to bounded
// lengths.
func TestRefuseUpload(t *testing.T) {
	g := pypiRig(t)
	g.svc.RefuseUpload(ctx, ci, "tools", "demo-1.0.tar.gz", "the content part must be the last one")
	g.svc.RefuseUpload(ctx, ci, "tools", strings.Repeat("n", 10000), strings.Repeat("é", 10000)+"\xff")
	g.svc.RefuseUpload(ctx, ci, "elsewhere", "x", "y")
	if g.uploads(resultRefused) != 3-1 {
		t.Errorf("refused %d", g.uploads(resultRefused))
	}
	if n := g.svc.uploads.Value("elsewhere", resultRefused); n != 0 {
		t.Errorf("a repo that is not hosted was counted: %d", n)
	}
	calls := g.audit.recorded()
	if len(calls) != 3 {
		t.Fatalf("audit %+v", calls)
	}
	c := calls[0]
	if c.action != audit.ActionPublish || c.result != audit.ResultRefused || c.repo != "tools" || c.key != "demo-1.0.tar.gz" ||
		c.detail["reason"] != "the content part must be the last one" || c.actor != "ci-bot" {
		t.Fatalf("audit %+v", c)
	}
	long := calls[1]
	reason, _ := long.detail["reason"].(string)
	if len(long.key) > maxRefusedName || len(reason) > maxRefusedReason || !strings.HasSuffix(reason, "…") ||
		!strings.HasPrefix(long.key, "nnn") {
		t.Fatalf("not bounded: key %d bytes, reason %d bytes %q", len(long.key), len(reason), reason[len(reason)-8:])
	}
	for _, r := range reason {
		if r == '�' {
			t.Fatal("cut inside a character")
		}
	}

	// Best effort: an audit log that cannot be written refuses nothing more.
	g.audit.failing(audit.ResultRefused, true)
	g.svc.RefuseUpload(ctx, ci, "tools", "x", "y")
	if g.uploads(resultRefused) != 3 {
		t.Errorf("refused %d", g.uploads(resultRefused))
	}
}

// A request a format refused is audited as a refused action, bounded as
// RefuseUpload's, and counted as no upload.
func TestRefuseRequest(t *testing.T) {
	g := npmRig(t)
	g.svc.RefuseRequest(ctx, ci, "tools", audit.ActionTagSet, "@corp/lib", "Tag name must not be a valid SemVer range: 1.x")
	g.svc.RefuseRequest(ctx, ci, "tools", audit.ActionDelete, strings.Repeat("n", 10000), strings.Repeat("é", 10000))
	calls := g.audit.recorded()
	if len(calls) != 2 {
		t.Fatalf("audit %+v", calls)
	}
	if c := calls[0]; c.action != audit.ActionTagSet || c.result != audit.ResultRefused || c.key != "@corp/lib" ||
		c.detail["reason"] != "Tag name must not be a valid SemVer range: 1.x" || c.actor != "ci-bot" {
		t.Fatalf("audit %+v", c)
	}
	if reason, _ := calls[1].detail["reason"].(string); len(calls[1].key) > maxRefusedName || len(reason) > maxRefusedReason {
		t.Fatalf("not bounded: key %d bytes, reason %d bytes", len(calls[1].key), len(reason))
	}
	if g.uploads(resultRefused) != 0 {
		t.Error("a refused request is counted as an upload")
	}
}

// An index rebuild that finishes moves every generation (Plan Q ruling
// Q35): it can add the rows of objects written while there was no index,
// of any project, without a change of theirs, and a page rendered from the
// rows before it would miss them.
func TestARebuildMovesEveryGeneration(t *testing.T) {
	g := pypiRig(t)
	g.mustPublishPyPI("demo", "demo-1.0.tar.gz", "1.0")
	demo, repo := g.svc.Generation("tools", "demo"), g.svc.Generation("tools", "")
	if _, err := g.ix.Rebuild(ctx, g.st, g.clock.now()); err != nil {
		t.Fatal(err)
	}
	if g.svc.Generation("tools", "demo") == demo || g.svc.Generation("tools", "") == repo {
		t.Fatal("a rebuild left the generations where they were")
	}
}
