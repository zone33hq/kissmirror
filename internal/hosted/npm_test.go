package hosted

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/audit"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/store"
)

// npmRig is the rig with its repo "tools" a hosted npm repo, its service
// given testLatestOf as the npm format gives its own.
func npmRig(t *testing.T, mods ...func(*config.Repo)) *rig {
	t.Helper()
	g := newRig(t, append([]func(*config.Repo){func(r *config.Repo) { r.Format = config.FormatNPM }}, mods...)...)
	g.svc.SetLatestOf(config.FormatNPM, testLatestOf)
	return g
}

// testLatestOf stands for the npm format's LatestOf in these tests: the
// highest release, else the highest pre-release, of versions of the shape
// X.Y.Z or X.Y.Z-word.N.
func testLatestOf(versions []string) string {
	best := ""
	for _, v := range versions {
		if best == "" || testVersionLess(best, v) {
			best = v
		}
	}
	return best
}

func testVersionLess(a, b string) bool {
	ca, pa, _ := strings.Cut(a, "-")
	cb, pb, _ := strings.Cut(b, "-")
	if (pa == "") != (pb == "") {
		return pa != "" // a release is above every pre-release here
	}
	na, nb := strings.Split(ca, "."), strings.Split(cb, ".")
	for i := range na {
		if len(na[i]) != len(nb[i]) {
			return len(na[i]) < len(nb[i])
		}
		if na[i] != nb[i] {
			return na[i] < nb[i]
		}
	}
	return pa < pb
}

// npmUpload is the upload of one version's tarball, as the npm format makes
// it: the key <name>/-/<unscoped>-<version>.tgz, the name its package.
func (g *rig) npmUpload(pkg, version, body string) Upload {
	u := g.upload(NPMKey(pkg, version), body)
	u.Name, u.Version, u.Kind = pkg, version, store.KindFile
	return u
}

func (g *rig) mustPublishNPM(pkg, version string, tags ...string) *store.Meta {
	g.t.Helper()
	u := g.npmUpload(pkg, version, "tarball of "+pkg+"@"+version)
	u.Tags = tags
	m, err := g.svc.Publish(ctx, u)
	if err != nil {
		g.t.Fatalf("publish %s@%s: %v", pkg, version, err)
	}
	return m
}

// The summary bound is the format's (Plan R ruling R5): an npm version's
// render slice of 60 KiB is published and its index row carries it, and a
// pypi summary is still held to 1 KiB as the sidecar measures it, escaped.
func TestTheSummaryBoundIsTheFormats(t *testing.T) {
	g := npmRig(t)
	big := json.RawMessage(`{"dependencies":{"a":"` + strings.Repeat("x", 60<<10) + `"}}`)
	u := g.npmUpload("demo", "1.0.0", "t")
	u.Check = func(Staged) (Derived, error) { return Derived{Summary: big}, nil }
	if _, err := g.svc.Publish(ctx, u); err != nil {
		t.Fatal(err)
	}
	rows, err := g.svc.Rows(ctx, "tools", "demo")
	if err != nil || len(rows) != 1 || rows[0].Summary != string(big) {
		t.Fatalf("rows: %d, %v", len(rows), err)
	}
	u = g.npmUpload("demo", "1.0.1", "t2")
	u.Check = func(Staged) (Derived, error) {
		return Derived{Summary: json.RawMessage(`{"a":"` + strings.Repeat("x", store.MaxRecordSummaryNPM) + `"}`)}, nil
	}
	if _, err := g.svc.Publish(ctx, u); err == nil {
		t.Fatal("an npm summary past 64 KiB was published")
	}

	p := pypiRig(t)
	w := p.pypiUpload("demo", "demo-1.0.tar.gz", "1.0", "sdist")
	// Every < becomes < in the sidecar: 1,200 bytes past 1 KiB.
	w.Check = func(Staged) (Derived, error) {
		return Derived{Summary: json.RawMessage(`{"a":"` + strings.Repeat("<", 200) + `"}`)}, nil
	}
	if _, err := p.svc.Publish(ctx, w); err == nil {
		t.Fatal("a pypi summary past 1 KiB was published")
	}
	calls := p.audit.recorded()
	if len(calls) != 1 || calls[0].result != audit.ResultRefused || calls[0].detail["reason"] != "invalid record" {
		t.Fatalf("audit %+v", calls)
	}
}

// An npm tarball's package is its name, the part of its key before "/-/",
// a scope kept (Plan R ruling R1); a key of no package is its own.
func TestPackageOfAnNPMKey(t *testing.T) {
	npm := &config.Repo{Name: "js", Type: config.TypeHosted, Format: config.FormatNPM}
	for key, want := range map[string]string{
		"demo/-/demo-1.0.0.tgz":               "demo",
		"@corp/lib/-/lib-1.0.0-rc.1.tgz":      "@corp/lib",
		"Demo-Upper/-/Demo-Upper-1.0.0.tgz":   "Demo-Upper",
		"demo/-/":                             "demo/-/",
		"demo/-/a/b.tgz":                      "demo/-/a/b.tgz",
		"/-/x.tgz":                            "/-/x.tgz",
		"@corp/-/x.tgz":                       "@corp/-/x.tgz",
		"a/b/-/x.tgz":                         "a/b/-/x.tgz",
		"@a/@b/-/x.tgz":                       "@a/@b/-/x.tgz",
		"../-/x.tgz":                          "../-/x.tgz",
		"demo-1.0.0.tgz":                      "demo-1.0.0.tgz",
		strings.Repeat("a", 215) + "/-/x.tgz": strings.Repeat("a", 215) + "/-/x.tgz",
	} {
		if got := PackageOf(npm, key); got != want {
			t.Errorf("%q: %q, want %q", key, got, want)
		}
	}
	if k := NPMKey("@corp/lib", "1.0.0"); k != "@corp/lib/-/lib-1.0.0.tgz" {
		t.Errorf("NPMKey: %q", k)
	}
	if k := NPMKey("demo", "2.0.0-rc.1"); k != "demo/-/demo-2.0.0-rc.1.tgz" {
		t.Errorf("NPMKey: %q", k)
	}
}

// A unit name splits at its last "@" (Plan R ruling R13).
func TestSplitNPMUnit(t *testing.T) {
	for unit, want := range map[string][2]string{
		"@corp/lib@1.2.3":  {"@corp/lib", "1.2.3"},
		"demo@1.0.0-rc.1":  {"demo", "1.0.0-rc.1"},
		"demo@1.0.0+build": {"demo", "1.0.0+build"},
		"@corp/lib":        {},
		"demo":             {},
		"demo@":            {},
		"@1.0.0":           {},
		"a/b@1.0.0":        {},
		"demo@1.0.0/x":     {},
		"@corp/lib@@1.0.0": {},
		"@corp/@lib@1.0.0": {},
	} {
		pkg, version, ok := SplitNPMUnit(unit)
		if ok != (want[0] != "") || pkg != want[0] || version != want[1] {
			t.Errorf("%q: %q %q %v, want %q", unit, pkg, version, ok, want)
		}
		if ok && NPMUnit(pkg, version) != unit {
			t.Errorf("%q: NPMUnit gives %q", unit, NPMUnit(pkg, version))
		}
	}
}

// Rows of an npm package are its tarballs' rows, a scoped package's too,
// and nothing of a package whose name only starts the same (Plan R ruling
// R5).
func TestNPMRows(t *testing.T) {
	g := npmRig(t)
	g.mustPublishNPM("demo", "1.0.0")
	g.mustPublishNPM("demo", "1.1.0")
	g.mustPublishNPM("demo-x", "1.0.0")
	g.mustPublishNPM("@corp/demo", "2.0.0")
	g.mustPublishNPM("@corp/demo-x", "2.0.0")
	rows, err := g.svc.Rows(ctx, "tools", "demo")
	if err != nil || len(rows) != 2 || rows[0].Key != "demo/-/demo-1.0.0.tgz" || rows[1].Version != "1.1.0" {
		t.Fatalf("demo: %+v %v", rows, err)
	}
	rows, err = g.svc.Rows(ctx, "tools", "@corp/demo")
	if err != nil || len(rows) != 1 || rows[0].Key != "@corp/demo/-/demo-2.0.0.tgz" || rows[0].Version != "2.0.0" {
		t.Fatalf("@corp/demo: %+v %v", rows, err)
	}
	for _, pkg := range []string{"", "a/b", "@corp", "@corp/", "..", "@corp/..", strings.Repeat("x", 215)} {
		if _, err := g.svc.Rows(ctx, "tools", pkg); !errors.Is(err, ErrInvalid) {
			t.Errorf("%q: %v", pkg, err)
		}
	}
	if m, _ := g.st.Stat(ctx, g.id("@corp/demo/-/demo-2.0.0.tgz")); m.Record.Package != "@corp/demo" {
		t.Errorf("the record's package: %q", m.Record.Package)
	}
}

// A version equal to another of its package under ASCII case folding, live
// or deleted, is refused as that version (Plan R ruling R3): the tarball
// keys would be one file on a case-insensitive filesystem. Publish asks it
// of every npm upload, of every other key of the package, rows then
// tombstones, under the package lock: the format passes nothing.
func TestAVersionThatFoldsToAnotherIsRefused(t *testing.T) {
	g := npmRig(t)
	g.mustPublishNPM("demo", "1.0.0-rc.1")
	g.mustPublishNPM("demo", "2.0.0-beta.1")
	if err := g.svc.Delete(ctx, admin, g.repo, NPMKey("demo", "2.0.0-beta.1"), store.TombstoneDelete); err != nil {
		t.Fatal(err)
	}
	for version, deleted := range map[string]bool{"1.0.0-RC.1": false, "2.0.0-BETA.1": true} {
		u := g.npmUpload("demo", version, "other bytes")
		_, err := g.svc.Publish(ctx, u)
		var sf *SameFileError
		if !errors.As(err, &sf) || sf.Deleted != deleted {
			t.Fatalf("%s: %v", version, err)
		}
		if deleted {
			wantErr(t, err, ErrTombstone)
		} else {
			wantErr(t, err, ErrExists)
		}
	}
	if _, err := g.svc.Publish(ctx, g.npmUpload("demo", "1.0.0-rc.2", "new")); err != nil {
		t.Fatal(err)
	}
	// The check reads the index, so an npm upload waits for it before its
	// body.
	if err := g.ix.MarkHostedStale(); err != nil {
		t.Fatal(err)
	}
	u := g.npmUpload("demo", "3.0.0", "")
	u.Body, u.Length = failingReader{t}, 10
	if _, err := g.svc.Publish(ctx, u); !errors.Is(err, ErrIndexNotReady) {
		t.Fatalf("stale: %v", err)
	}
}

// An npm version is deprecated with a message, and undeprecated (Plan R
// ruling R10): its record and row say so, with who and when; each change is
// audited first, fail closed; a new message replaces the old, whose record
// names it; a held version is deprecated all the same; a version published
// later inherits nothing.
func TestDeprecateAndUndeprecate(t *testing.T) {
	g := npmRig(t)
	g.mustPublishNPM("@corp/lib", "1.0.0")
	g.mustPublishNPM("@corp/lib", "1.1.0")
	if err := g.svc.Hold(ctx, admin, g.repo, "@corp/lib@1.0.0", "legal"); err != nil {
		t.Fatal(err)
	}
	g.audit.reset()
	g.clock.advance(time.Hour)
	key := NPMKey("@corp/lib", "1.0.0")
	before := g.svc.Generation("tools", "@corp/lib")
	if err := g.svc.SetState(ctx, ci, g.repo, "@corp/lib@1.0.0", store.StateDeprecated, " use 2.x "); err != nil {
		t.Fatal(err)
	}
	if g.svc.Generation("tools", "@corp/lib") == before {
		t.Error("the package's generation did not move")
	}
	m, err := g.st.Stat(ctx, g.id(key))
	if err != nil || m.Record.State != store.StateDeprecated || m.Record.StateReason != "use 2.x" || m.Record.StateBy != "ci-bot" ||
		!m.Record.StateAt.Equal(g.clock.now()) || m.Record.Hold == nil {
		t.Fatalf("record %+v %v", m.Record, err)
	}
	if row, _, _ := g.ix.Get("tools", store.HostedUpstream, key); row.State != store.StateDeprecated || row.StateReason != "use 2.x" {
		t.Errorf("row %+v", row)
	}
	if err := g.svc.SetState(ctx, ci, g.repo, "@corp/lib@1.0.0", store.StateDeprecated, "use 3.x"); err != nil {
		t.Fatal(err)
	}
	g.mustPublishNPM("@corp/lib", "1.0.1")
	if m, _ := g.st.Stat(ctx, g.id(NPMKey("@corp/lib", "1.0.1"))); m.Record.State != "" {
		t.Error("a later version inherited the deprecation")
	}
	units, _ := g.svc.Units(ctx, g.repo)
	if units[0].Name != "@corp/lib@1.0.0" || units[0].State != store.StateDeprecated || units[1].State != "" {
		t.Fatalf("units %+v", units)
	}
	if err := g.svc.SetState(ctx, ci, g.repo, "@corp/lib@1.0.0", "", ""); err != nil {
		t.Fatal(err)
	}
	if m, _ := g.st.Stat(ctx, g.id(key)); m.Record.State != "" || m.Record.StateReason != "" || m.Record.StateBy != "" || !m.Record.StateAt.IsZero() {
		t.Fatalf("record %+v", m.Record)
	}
	wantErr(t, g.svc.SetState(ctx, ci, g.repo, "@corp/lib@1.0.0", "", ""), ErrNotDeprecated)
	var calls []auditCall
	for _, c := range g.audit.recorded() {
		if c.action != audit.ActionPublish {
			calls = append(calls, c)
		}
	}
	if len(calls) != 3 || calls[0].action != audit.ActionDeprecate || calls[0].key != "@corp/lib@1.0.0" || calls[0].detail["reason"] != "use 2.x" ||
		calls[1].detail["old_reason"] != "use 2.x" || calls[1].detail["reason"] != "use 3.x" ||
		calls[2].action != audit.ActionUndeprecate || calls[2].detail["reason"] != "use 3.x" {
		t.Fatalf("audit %+v", calls)
	}

	// Fail closed, and bounded.
	g.audit.failing(audit.ResultOK, true)
	wantErr(t, g.svc.SetState(ctx, ci, g.repo, "@corp/lib@1.1.0", store.StateDeprecated, "x"), ErrUnaudited)
	g.audit.failing(audit.ResultOK, false)
	if m, _ := g.st.Stat(ctx, g.id(NPMKey("@corp/lib", "1.1.0"))); m.Record.State != "" {
		t.Fatal("deprecated without its record")
	}
	for _, msg := range []string{"", "  ", "two\nlines", "esc \x1b[31m", strings.Repeat("x", maxDeprecation+1), "\xff"} {
		wantErr(t, g.svc.SetState(ctx, ci, g.repo, "@corp/lib@1.1.0", store.StateDeprecated, msg), ErrInvalid)
	}
	if err := g.svc.SetState(ctx, ci, g.repo, "@corp/lib@1.1.0", store.StateDeprecated, strings.Repeat("x", maxDeprecation)); err != nil {
		t.Fatal(err)
	}
	wantErr(t, g.svc.SetState(ctx, ci, g.repo, "@corp/lib@1.1.0", store.StateYanked, "x"), ErrInvalid)
	wantErr(t, g.svc.Yank(ctx, ci, g.repo, "@corp/lib@1.1.0", "x"), ErrInvalid)
	wantErr(t, g.svc.SetState(ctx, ci, g.repo, "@corp/lib@9.0.0", store.StateDeprecated, "x"), ErrNotFound)

	p := pypiRig(t)
	p.mustPublishPyPI("demo", "demo-1.0.tar.gz", "1.0")
	wantErr(t, p.svc.SetState(ctx, ci, p.repo, "demo==1.0", store.StateDeprecated, "x"), ErrInvalid)
	raw := newRig(t)
	raw.mustPublish("a.txt", "a")
	wantErr(t, raw.svc.SetState(ctx, ci, raw.repo, "a.txt", "", ""), ErrInvalid)

	g.repo.ReadOnly = true
	g.audit.reset()
	wantErr(t, g.svc.SetState(ctx, ci, g.repo, "@corp/lib@1.1.0", "", ""), ErrReadOnly)
	if calls := g.audit.recorded(); len(calls) != 1 || calls[0].action != audit.ActionUndeprecate || calls[0].detail["reason"] != "read_only" {
		t.Fatalf("audit %+v", calls)
	}
}

// A deprecation reads the index, waits for it, and takes the package lock.
func TestDeprecateWaitsForTheIndexAndTheLock(t *testing.T) {
	g := npmRig(t)
	g.mustPublishNPM("demo", "1.0.0")
	unlock := g.eng.PackageLock("tools", "demo")
	done := make(chan error, 1)
	go func() { done <- g.svc.SetState(ctx, ci, g.repo, "demo@1.0.0", store.StateDeprecated, "old") }()
	if !blocked(done) {
		unlock()
		t.Fatal("the deprecation did not wait for the package lock")
	}
	unlock()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := g.ix.MarkHostedStale(); err != nil {
		t.Fatal(err)
	}
	wantErr(t, g.svc.SetState(ctx, ci, g.repo, "demo@1.0.0", "", ""), ErrIndexNotReady)
}

// npm refuses a version published before, the same bytes too (Plan R
// ruling R4): with RefuseIdentical a retry is refused as existing, audited
// and counted, where it is otherwise ErrIdentical, unaudited.
func TestRefuseIdentical(t *testing.T) {
	g := npmRig(t)
	g.mustPublishNPM("demo", "1.0.0")
	g.audit.reset()
	u := g.npmUpload("demo", "1.0.0", "tarball of demo@1.0.0")
	u.RefuseIdentical = true
	m, err := g.svc.Publish(ctx, u)
	wantErr(t, err, ErrExists)
	if m != nil || errors.Is(err, ErrIdentical) {
		t.Fatalf("%+v %v", m, err)
	}
	calls := g.audit.recorded()
	if len(calls) != 1 || calls[0].result != audit.ResultRefused || calls[0].detail["reason"] != "exists" {
		t.Fatalf("audit %+v", calls)
	}
	if n := g.uploads(resultRefused); n != 1 {
		t.Errorf("refused %d", n)
	}
	u = g.npmUpload("demo", "1.0.0", "tarball of demo@1.0.0")
	if _, err := g.svc.Publish(ctx, u); !errors.Is(err, ErrIdentical) {
		t.Fatalf("without it: %v", err)
	}
}

// An upload whose format's checks read the index says so with NeedsIndex,
// and is refused before its body while the index cannot answer (survey
// §1.7), as one with SameFile is; an npm upload always is (its version's
// identity reads the index, Plan R ruling R3).
func TestNeedsIndex(t *testing.T) {
	g := newRig(t)
	if err := g.ix.MarkHostedStale(); err != nil {
		t.Fatal(err)
	}
	u := g.upload("a.txt", "")
	u.Body, u.Length, u.NeedsIndex = failingReader{t}, 100, true
	_, err := g.svc.Publish(ctx, u)
	wantErr(t, err, ErrIndexNotReady)
	if calls := g.audit.recorded(); len(calls) != 1 || calls[0].detail["reason"] != "index not ready" {
		t.Errorf("audit %+v", calls)
	}
	if _, err := g.svc.Publish(ctx, g.upload("a.txt", "a")); err != nil {
		t.Fatalf("without it: %v", err)
	}
}

// fullRowsCounting counts the reads of hosted rows with their summaries.
type fullRowsCounting struct {
	*index.Index
	full atomic.Int64
}

func (c *fullRowsCounting) HostedRows(repo, after string, limit int) ([]index.Row, error) {
	c.full.Add(1)
	return c.Index.HostedRows(repo, after, limit)
}

// What reads an npm package's rows only for their keys, versions and states
// reads them without their summaries (Plan R ruling R34, review 1 I1), which
// may be 64 KiB each: a publish's same-version check, a tag moved off a
// deleted version, a unit's lookup. BareRows is Rows so, for the format's
// _rev and deprecations.
func TestNPMChecksReadRowsWithoutSummaries(t *testing.T) {
	g := npmRig(t)
	g.mustPublishNPM("demo", "1.0.0")
	g.mustPublishNPM("demo", "1.1.0", "latest")
	ix := &fullRowsCounting{Index: g.ix}
	svc, err := New(Deps{Config: g.cfg, Store: g.st, Index: ix, Engine: g.eng, Audit: g.audit, Now: g.clock.now})
	if err != nil {
		t.Fatal(err)
	}
	svc.SetLatestOf(config.FormatNPM, testLatestOf)
	if _, err := svc.Publish(ctx, g.npmUpload("demo", "1.2.0-RC.1", "rc")); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Publish(ctx, g.npmUpload("demo", "1.2.0-rc.1", "rc2")); !errors.Is(err, ErrExists) {
		t.Fatalf("the same version under another case: %v", err)
	}
	if err := svc.Delete(ctx, admin, g.repo, NPMKey("demo", "1.1.0"), store.TombstoneDelete); err != nil {
		t.Fatal(err)
	}
	if err := svc.SetState(ctx, admin, g.repo, "demo@1.0.0", store.StateDeprecated, "old"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.DeleteUnit(ctx, admin, g.repo, "demo@1.2.0-RC.1"); err != nil {
		t.Fatal(err)
	}
	rows, err := svc.BareRows(ctx, "tools", "demo")
	if err != nil || len(rows) != 1 || rows[0].Version != "1.0.0" || rows[0].State != store.StateDeprecated || rows[0].Summary != "" {
		t.Fatalf("BareRows: %+v, %v", rows, err)
	}
	if n := ix.full.Load(); n != 0 {
		t.Errorf("%d reads of rows with their summaries", n)
	}
}

// A publish into a package that holds the most an npm package may is
// refused, audited, before anything is written (Plan R ruling R34, review
// 1 I1): the 10,001st version, or one whose summary would take the
// package's summaries past 64 MiB, after which every packument and every
// metadata PUT of the package would fail.
func TestAnNPMPackageIsBounded(t *testing.T) {
	g := npmRig(t)
	defer func(b packageBound) { npmPackageBound = b }(npmPackageBound)
	npmPackageBound = packageBound{versions: 2, summaryBytes: 1000}
	summary := func(n int) func(Staged) (Derived, error) {
		return func(Staged) (Derived, error) {
			return Derived{Summary: json.RawMessage(`{"d":"` + strings.Repeat("x", n) + `"}`)}, nil
		}
	}
	for _, v := range []string{"1.0.0", "1.1.0"} {
		u := g.npmUpload("demo", v, v)
		u.Check = summary(100)
		if _, err := g.svc.Publish(ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	g.audit.reset()
	u := g.npmUpload("demo", "1.2.0", "1.2.0")
	u.Check = summary(100)
	_, err := g.svc.Publish(ctx, u)
	var full *PackageFullError
	if !errors.As(err, &full) || !errors.Is(err, ErrPackageFull) || !full.Versions || full.Package != "demo" {
		t.Fatalf("the third version: %v", err)
	}
	if _, ok := g.held(u.Key); ok {
		t.Fatal("published")
	}
	// Summaries: two of 900 bytes pass 1,000.
	u = g.npmUpload("other", "1.0.0", "o1")
	u.Check = summary(890)
	if _, err := g.svc.Publish(ctx, u); err != nil {
		t.Fatal(err)
	}
	u = g.npmUpload("other", "1.1.0", "o2")
	u.Check = summary(890)
	_, err = g.svc.Publish(ctx, u)
	if !errors.As(err, &full) || full.Versions || full.Package != "other" {
		t.Fatalf("past the summaries' bound: %v", err)
	}
	var calls []auditCall
	for _, c := range g.audit.recorded() {
		if c.action == audit.ActionPublish {
			calls = append(calls, c)
		}
	}
	if len(calls) != 3 || calls[0].result != audit.ResultRefused || calls[0].detail["reason"] != "package full" ||
		calls[1].result != audit.ResultOK || calls[2].result != audit.ResultRefused || calls[2].detail["reason"] != "package full" {
		t.Fatalf("audit %+v", calls)
	}
	// Other formats are not bounded so.
	p := pypiRig(t)
	for i := 0; i < 3; i++ {
		p.mustPublishPyPI("demo", fmt.Sprintf("demo-1.%d.tar.gz", i), fmt.Sprintf("1.%d", i))
	}
}

// foldingStore answers for keys as a case-insensitive filesystem does,
// made by hand on any filesystem: a key that equals another stored one
// only under ASCII case folding finds the other's files, whose sidecar
// names the other key (ErrUnreadable), and whose records are the other's.
type foldingStore struct {
	Store
	keys map[string]string // folded key or record key to the one stored
}

func (f foldingStore) other(key string) (string, bool) {
	k, ok := f.keys[strings.ToLower(key)]
	return k, ok && k != key
}

func (f foldingStore) Stat(ctx context.Context, id store.ID) (*store.Meta, error) {
	if _, ok := f.other(id.Key); ok {
		return nil, store.ErrUnreadable
	}
	return f.Store.Stat(ctx, id)
}

func (f foldingStore) Sidecar(ctx context.Context, id store.ID) (*store.Meta, error) {
	if _, ok := f.other(id.Key); ok {
		return nil, store.ErrUnreadable
	}
	return f.Store.Sidecar(ctx, id)
}

func (f foldingStore) GetRecord(ctx context.Context, key string) ([]byte, error) {
	if k, ok := f.other(key); ok {
		return f.Store.GetRecord(ctx, k)
	}
	return f.Store.GetRecord(ctx, key)
}

// A dist-tag add naming, or a delete of, a version that equals a stored or
// deleted version of the package only under ASCII case folding is of no
// version (Plan R final review M4): ErrNotFound, read from the package's
// rows and tombstones before the store, never the ErrUnreadable of the
// other version's sidecar that a case-insensitive filesystem answers.
func TestAVersionThatFoldsToAnotherIsNotFound(t *testing.T) {
	g := npmRig(t)
	g.mustPublishNPM("demo", "1.0.0-rc.1")
	g.mustPublishNPM("demo", "2.0.0-beta.1")
	if err := g.svc.Delete(ctx, admin, g.repo, NPMKey("demo", "2.0.0-beta.1"), store.TombstoneDelete); err != nil {
		t.Fatal(err)
	}
	fs := foldingStore{Store: g.st, keys: map[string]string{}}
	for _, k := range []string{NPMKey("demo", "1.0.0-rc.1"), NPMKey("demo", "2.0.0-beta.1"),
		store.TombstoneKey("tools", NPMKey("demo", "2.0.0-beta.1"))} {
		fs.keys[strings.ToLower(k)] = k
	}
	svc, err := New(Deps{Config: g.cfg, Store: fs, Index: g.ix, Engine: g.eng, Audit: g.audit, Now: g.clock.now})
	if err != nil {
		t.Fatal(err)
	}
	svc.SetLatestOf(config.FormatNPM, testLatestOf)
	g.audit.reset()
	for _, v := range []string{"1.0.0-RC.1", "2.0.0-BETA.1"} {
		wantErr(t, svc.SetPointer(ctx, ci, g.repo, "demo", "beta", v), ErrNotFound)
		err := svc.Delete(ctx, admin, g.repo, NPMKey("demo", v), store.TombstoneDelete)
		wantErr(t, err, ErrNotFound)
		if errors.Is(err, ErrUnreadable) {
			t.Errorf("%s: %v", v, err)
		}
		if folded, err := svc.FoldedVersion(ctx, g.repo, NPMKey("demo", v)); !folded || err != nil {
			t.Errorf("%s: folded %v %v", v, folded, err)
		}
	}
	calls := g.audit.recorded()
	if len(calls) != 2 || calls[0].detail["reason"] != "no such version" || calls[1].detail["reason"] != "no such version" {
		t.Fatalf("audit %+v", calls)
	}
	// The versions themselves are not folds, and a raw repo has none.
	if folded, err := svc.FoldedVersion(ctx, g.repo, NPMKey("demo", "1.0.0-rc.1")); folded || err != nil {
		t.Errorf("rc.1: folded %v %v", folded, err)
	}
	if err := svc.SetPointer(ctx, ci, g.repo, "demo", "beta", "1.0.0-rc.1"); err != nil {
		t.Fatal(err)
	}
	// It reads the index, and waits for it.
	if err := g.ix.MarkHostedStale(); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.FoldedVersion(ctx, g.repo, NPMKey("demo", "1.0.0-RC.1")); !errors.Is(err, ErrIndexNotReady) {
		t.Errorf("stale: %v", err)
	}
}
