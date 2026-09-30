package hosted

import (
	"strings"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/audit"
	"github.com/zone33hq/kissmirror/internal/store"
)

// A yank marks every file of a version, in its sidecar and its row, with
// why, when and by whom; the unit shows it; an unyank clears it (hosted spec
// §8.2, Plan Q ruling Q13). Each is audited before the change.
func TestYankAndUnyank(t *testing.T) {
	g := pypiRig(t)
	g.mustPublishPyPI("demo", "demo-1.0.tar.gz", "1.0")
	g.mustPublishPyPI("demo", "demo-1.0-py3-none-any.whl", "1.0")
	g.mustPublishPyPI("demo", "demo-2.0.tar.gz", "2.0")
	g.audit.reset()
	g.clock.advance(time.Hour)

	if err := g.svc.Yank(ctx, admin, g.repo, "demo==1.0", "  CVE-2026-1234: use 2.0  "); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"demo-1.0.tar.gz", "demo-1.0-py3-none-any.whl"} {
		key := "files/demo/" + f
		m, err := g.st.Stat(ctx, g.id(key))
		if err != nil || m.Record.State != store.StateYanked || m.Record.StateReason != "CVE-2026-1234: use 2.0" ||
			m.Record.StateBy != "alice" || !m.Record.StateAt.Equal(g.clock.now()) {
			t.Fatalf("%s: %+v %v", f, m.Record, err)
		}
		if row, _, _ := g.ix.Get("tools", store.HostedUpstream, key); row.State != store.StateYanked || !row.LastAccess.IsZero() {
			t.Errorf("%s row %+v", f, row)
		}
	}
	if m, _ := g.st.Stat(ctx, g.id("files/demo/demo-2.0.tar.gz")); m.Record.State != "" {
		t.Error("2.0 was yanked too")
	}
	units, _ := g.svc.Units(ctx, g.repo)
	if units[0].Name != "demo==1.0" || units[0].State != store.StateYanked || units[1].State != "" {
		t.Fatalf("units %+v", units)
	}
	calls := g.audit.recorded()
	if len(calls) != 1 || calls[0].action != audit.ActionYank || calls[0].key != "demo==1.0" || calls[0].result != audit.ResultOK ||
		calls[0].detail["reason"] != "CVE-2026-1234: use 2.0" || calls[0].detail["objects"] != 2 || calls[0].actor != "alice" {
		t.Fatalf("audit %+v", calls)
	}

	if err := g.svc.Unyank(ctx, admin, g.repo, "demo==1.0"); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"demo-1.0.tar.gz", "demo-1.0-py3-none-any.whl"} {
		m, _ := g.st.Stat(ctx, g.id("files/demo/"+f))
		if r := m.Record; r.State != "" || r.StateReason != "" || r.StateBy != "" || !r.StateAt.IsZero() {
			t.Fatalf("%s: %+v", f, r)
		}
	}
	calls = g.audit.recorded()
	if len(calls) != 2 || calls[1].action != audit.ActionUnyank || calls[1].detail["reason"] != "CVE-2026-1234: use 2.0" {
		t.Fatalf("audit %+v", calls)
	}
	wantErr(t, g.svc.Unyank(ctx, admin, g.repo, "demo==1.0"), ErrNotYanked)

	// A reason is optional, as on PyPI; a unit that is not there is not
	// found.
	if err := g.svc.Yank(ctx, admin, g.repo, "demo==2.0", ""); err != nil {
		t.Fatal(err)
	}
	wantErr(t, g.svc.Yank(ctx, admin, g.repo, "demo==3.0", "x"), ErrNotFound)
}

// A yank whose record cannot be written yanks nothing; its reason is one
// bounded line; only a writable pypi repo's versions are yanked, and a
// read_only repo's refusal is audited.
func TestYankIsAuditedFailClosedAndBounded(t *testing.T) {
	g := pypiRig(t)
	g.mustPublishPyPI("demo", "demo-1.0.tar.gz", "1.0")
	g.audit.reset()
	g.audit.failing(audit.ResultOK, true)
	wantErr(t, g.svc.Yank(ctx, admin, g.repo, "demo==1.0", "x"), ErrUnaudited)
	g.audit.failing(audit.ResultOK, false)
	if m, _ := g.st.Stat(ctx, g.id("files/demo/demo-1.0.tar.gz")); m.Record.State != "" {
		t.Fatal("yanked without its record")
	}
	for _, reason := range []string{"two\nlines", "a\ttab", "esc \x1b[31m", "sep x", strings.Repeat("x", maxHoldReason+1), "\xff"} {
		wantErr(t, g.svc.Yank(ctx, admin, g.repo, "demo==1.0", reason), ErrInvalid)
	}
	if err := g.svc.Yank(ctx, admin, g.repo, "demo==1.0", "x"); err != nil {
		t.Fatal(err)
	}
	g.audit.failing(audit.ResultOK, true)
	wantErr(t, g.svc.Unyank(ctx, admin, g.repo, "demo==1.0"), ErrUnaudited)
	g.audit.failing(audit.ResultOK, false)
	if m, _ := g.st.Stat(ctx, g.id("files/demo/demo-1.0.tar.gz")); m.Record.State != store.StateYanked {
		t.Fatal("unyanked without its record")
	}

	raw := newRig(t)
	raw.mustPublish("a.txt", "a")
	wantErr(t, raw.svc.Yank(ctx, admin, raw.repo, "a.txt", "x"), ErrInvalid)

	frozen := pypiRig(t)
	frozen.mustPublishPyPI("demo", "demo-1.0.tar.gz", "1.0")
	frozen.repo.ReadOnly = true
	frozen.audit.reset()
	wantErr(t, frozen.svc.Yank(ctx, admin, frozen.repo, "demo==1.0", "x"), ErrReadOnly)
	wantErr(t, frozen.svc.Unyank(ctx, admin, frozen.repo, "demo==1.0"), ErrReadOnly)
	calls := frozen.audit.recorded()
	if len(calls) != 2 || calls[0].action != audit.ActionYank || calls[0].result != audit.ResultRefused ||
		calls[1].action != audit.ActionUnyank || calls[0].detail["reason"] != "read_only" {
		t.Fatalf("audit %+v", calls)
	}
}

// A yank waits for the project's package lock, like every change of it.
func TestYankTakesThePackageLock(t *testing.T) {
	g := pypiRig(t)
	g.mustPublishPyPI("demo", "demo-1.0.tar.gz", "1.0")
	unlock := g.eng.PackageLock("tools", "demo")
	done := make(chan error, 1)
	go func() { done <- g.svc.Yank(ctx, admin, g.repo, "demo==1.0", "x") }()
	if !blocked(done) {
		unlock()
		t.Fatal("the yank did not wait for the package lock")
	}
	unlock()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
