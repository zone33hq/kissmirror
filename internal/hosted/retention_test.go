package hosted

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/audit"
	"github.com/jonhicks/kissmirror/internal/auth"
	"github.com/jonhicks/kissmirror/internal/authz"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/store"
)

func pattern(src string) *config.Pattern {
	return &config.Pattern{Source: src, RE: regexp.MustCompile(`^(?:` + src + `)$`)}
}

var now = time.Date(2026, 9, 27, 12, 0, 0, 0, time.UTC)

func daysAgo(n int) time.Time { return now.Add(-time.Duration(n) * 24 * time.Hour) }

// unitAt is a raw file published n days ago and last used u days ago (-1:
// never).
func unitAt(name string, n, u int) Unit {
	dir := ""
	if i := strings.LastIndexByte(name, '/'); i >= 0 {
		dir = name[:i]
	}
	un := Unit{Name: name, Match: name, Group: dir, Time: daysAgo(n), Size: 10,
		Keys: []UnitKey{{ID: store.ID{Repo: "tools", Upstream: store.HostedUpstream, Key: name}}}}
	if u >= 0 {
		un.LastUse = daysAgo(u)
	}
	return un
}

func decisions(p RetentionPlan) map[string]Decision {
	out := map[string]Decision{}
	for _, d := range p.Units {
		out[d.Name] = d
	}
	return out
}

// Every rule field, the first match, and the reasons the plan gives (hosted
// spec §9.1).
func TestPlanDecidesByTheFirstRuleThatMatches(t *testing.T) {
	repo := &config.Repo{Name: "tools", Type: config.TypeHosted, Format: config.FormatRaw, RetentionMaxFraction: 0.5,
		Retention: []config.RetentionRule{
			{Match: pattern(`releases/.*`), KeepDays: 730},
			{Match: pattern(`rc/.*`), KeepLast: 2},
			{Match: pattern(`ci/.*`), KeepDays: 15, KeepIfUsedDays: 7},
		}}
	units := []Unit{
		unitAt("releases/app-1.0.tgz", 800, -1),
		unitAt("releases/app-2.0.tgz", 100, -1),
		unitAt("rc/app-rc1", 30, -1),
		unitAt("rc/app-rc2", 20, -1),
		unitAt("rc/app-rc3", 10, -1),
		unitAt("ci/abc", 40, 3),
		unitAt("ci/def", 40, 20),
		unitAt("ci/ghi", 5, -1),
		unitAt("ci/never", 40, -1),
		unitAt("docs/readme", 5000, -1),
	}
	held := unitAt("rc/app-rc0", 90, -1)
	held.Protected = "hold: legal"
	units = append(units, held)

	p := plan(repo, units, now)
	d := decisions(p)
	want := map[string]struct {
		del    bool
		rule   int
		reason string
	}{
		"releases/app-1.0.tgz": {true, 1, "delete: rule 1, 800 days old, never used"},
		"releases/app-2.0.tgz": {false, 1, "kept: 100 days old, within keep_days 730"},
		"rc/app-rc1":           {true, 2, "delete: rule 2, 30 days old, never used"},
		"rc/app-rc2":           {false, 2, "kept: among the last 2"},
		"rc/app-rc3":           {false, 2, "kept: among the last 2"},
		"rc/app-rc0":           {false, 2, "kept: hold: legal"},
		"ci/abc":               {false, 3, "kept: used 3 days ago, within keep_if_used_days 7"},
		"ci/def":               {true, 3, "delete: rule 3, 40 days old, unused for 20 days"},
		"ci/ghi":               {false, 3, "kept: 5 days old, within keep_days 15"},
		"ci/never":             {true, 3, "delete: rule 3, 40 days old, never used"},
		"docs/readme":          {false, 0, "kept: no rule matches"},
	}
	for name, w := range want {
		got := d[name]
		if got.Delete != w.del || got.Rule != w.rule || got.Reason != w.reason {
			t.Errorf("%s: delete %v rule %d %q, want %v %d %q", name, got.Delete, got.Rule, got.Reason, w.del, w.rule, w.reason)
		}
	}
	if p.Total != 11 || p.Deletes != 4 || p.DeleteBytes != 40 || p.Bytes != 110 || p.Stopped || p.Rules != 3 {
		t.Errorf("totals %+v", p)
	}
	if !slices.IsSortedFunc(p.Units, func(a, b Decision) int { return strings.Compare(a.Name, b.Name) }) {
		t.Error("the plan is not ordered by name")
	}
}

// keep_last counts per group (raw: the directory) and per rule; a rule
// without match matches every unit, and a held unit takes no place.
func TestPlanKeepLastCountsPerGroup(t *testing.T) {
	repo := &config.Repo{Name: "tools", Type: config.TypeHosted, Format: config.FormatRaw, RetentionMaxFraction: 0.5,
		Retention: []config.RetentionRule{{KeepLast: 1}}}
	a1, a2, b1 := unitAt("a/1", 3, -1), unitAt("a/2", 2, -1), unitAt("b/1", 9, -1)
	aNew := unitAt("a/3", 1, -1)
	aNew.Protected = "hold: x"
	root := unitAt("top", 50, -1)
	d := decisions(plan(repo, []Unit{a1, a2, b1, aNew, root}, now))
	if !d["a/1"].Delete || d["a/2"].Delete || d["b/1"].Delete || d["a/3"].Delete || d["top"].Delete {
		t.Errorf("decisions %+v", d)
	}
}

// untagged_days matches only untagged manifests; a rule with a match never
// matches one, since it has no tag to match (the OCI case of hosted spec
// §9.1, generic here).
func TestPlanUntaggedDays(t *testing.T) {
	repo := &config.Repo{Name: "cache", Type: config.TypeHosted, Format: config.FormatRaw, RetentionMaxFraction: 0.5,
		Retention: []config.RetentionRule{{Match: pattern(`.*`), KeepDays: 14}, {UntaggedDays: 1}}}
	old, young := unitAt("sha256:old", 3, -1), unitAt("sha256:new", 0, -1)
	old.Untagged, young.Untagged = true, true
	tagged := unitAt("main", 30, -1)
	d := decisions(plan(repo, []Unit{old, young, tagged}, now))
	if got := d["sha256:old"]; !got.Delete || got.Rule != 2 || got.Reason != "delete: rule 2, untagged for 3 days" {
		t.Errorf("old untagged %+v", got)
	}
	if got := d["sha256:new"]; got.Delete || got.Reason != "kept: untagged for 0 days, within untagged_days 1" {
		t.Errorf("young untagged %+v", got)
	}
	if got := d["main"]; !got.Delete || got.Rule != 1 {
		t.Errorf("tagged %+v", got)
	}
}

// The safety valve: more than the fraction AND more than ten (hosted spec
// §9.4).
func TestPlanSafetyValve(t *testing.T) {
	repo := &config.Repo{Name: "tools", Type: config.TypeHosted, Format: config.FormatRaw, RetentionMaxFraction: 0.5,
		Retention: []config.RetentionRule{{Match: pattern(`old/.*`), KeepDays: 1}}}
	var units []Unit
	add := func(prefix string, n int) {
		for i := 0; i < n; i++ {
			units = append(units, unitAt(fmt.Sprintf("%s/%02d", prefix, i), 30, -1))
		}
	}
	add("old", 10)
	add("new", 1)
	if p := plan(repo, units, now); p.Deletes != 10 || p.Stopped {
		t.Errorf("ten deletions never stop a pass: %d %v", p.Deletes, p.Stopped)
	}
	units = nil
	add("old", 11)
	add("new", 12)
	if p := plan(repo, units, now); p.Deletes != 11 || p.Stopped {
		t.Errorf("11 of 23 is under the fraction: %v", p.Stopped)
	}
	add("old2", 0)
	units = append(units, unitAt("old/extra", 30, -1))
	if p := plan(repo, units, now); p.Deletes != 12 || p.Total != 24 || p.Stopped {
		t.Errorf("12 of 24 is the fraction, not over it: %v", p.Stopped)
	}
	units = append(units, unitAt("old/more", 30, -1))
	if p := plan(repo, units, now); !p.Stopped {
		t.Errorf("13 of 25 is over half: %+v", p.Stopped)
	}
}

// retentionRig is the service's rig with a hosted raw repo carrying rules,
// its objects published at given ages.
func retentionRig(t *testing.T, rules ...config.RetentionRule) *rig {
	t.Helper()
	return newRig(t, func(r *config.Repo) {
		r.Retention = rules
		r.RetentionMaxFraction = 0.5
	})
}

// publishAt publishes key with the rig's clock set days in the past, then
// brings the clock back.
func (g *rig) publishAt(key string, daysOld int) {
	g.t.Helper()
	g.clock.advance(-time.Duration(daysOld) * 24 * time.Hour)
	g.mustPublish(key, "bytes of "+key)
	g.clock.advance(time.Duration(daysOld) * 24 * time.Hour)
}

var system = authz.Caller{Principal: auth.System, Via: audit.ViaSystem}

// The dry run shows exactly what the pass that follows deletes, and retention
// deletes only what its plan listed: the other objects, their rows and the
// absence of tombstones are untouched (hosted spec §12.2, criterion 5).
func TestRunDeletesExactlyWhatThePlanListed(t *testing.T) {
	g := retentionRig(t, config.RetentionRule{Match: pattern(`ci/.*`), KeepDays: 15}, config.RetentionRule{Match: pattern(`rel/.*`), KeepLast: 1})
	g.publishAt("ci/old-1", 40)
	g.publishAt("ci/old-2", 20)
	g.publishAt("ci/new", 2)
	g.publishAt("rel/1.0", 90)
	g.publishAt("rel/2.0", 30)
	g.publishAt("other/keep", 400)
	g.audit.reset()

	p, err := g.svc.Plan(ctx, g.repo)
	if err != nil {
		t.Fatal(err)
	}
	var planned []string
	for _, d := range p.Units {
		if d.Delete {
			planned = append(planned, d.Name)
		}
	}
	if want := []string{"ci/old-1", "ci/old-2", "rel/1.0"}; !slices.Equal(planned, want) {
		t.Fatalf("plan deletes %v, want %v", planned, want)
	}
	if len(g.audit.recorded()) != 0 {
		t.Fatal("the dry run wrote an audit record")
	}

	rep, err := g.svc.Run(ctx, system, g.repo, false)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Deleted != 3 || rep.Keys != 3 || rep.Units != 6 || rep.Stopped || rep.Failed != 0 || rep.Skipped != 0 {
		t.Fatalf("report %+v", rep)
	}
	var deleted []string
	for _, key := range []string{"ci/old-1", "ci/old-2", "ci/new", "rel/1.0", "rel/2.0", "other/keep"} {
		if _, ok := g.held(key); !ok {
			deleted = append(deleted, key)
		}
		gone, err := g.svc.Tombstoned(ctx, "tools", key)
		if err != nil {
			t.Fatal(err)
		}
		if gone == slices.Contains(planned, key) {
			continue
		}
		t.Errorf("%s: tombstone %v", key, gone)
	}
	if !slices.Equal(deleted, planned) {
		t.Errorf("deleted %v, planned %v", deleted, planned)
	}
	// One retention.delete per key, before its object went, and one
	// retention.pass with the counts.
	var actions []string
	for _, c := range g.audit.recorded() {
		actions = append(actions, c.action+" "+c.key)
		if c.actor != auth.SystemName {
			t.Errorf("record by %q", c.actor)
		}
	}
	want := []string{"retention.delete ci/old-1", "retention.delete ci/old-2", "retention.delete rel/1.0", "retention.pass "}
	if !slices.Equal(actions, want) {
		t.Errorf("audit %v, want %v", actions, want)
	}
	pass := g.audit.recorded()[3]
	if pass.detail["deleted"] != 3 || pass.detail["bytes"] != p.DeleteBytes || pass.result != audit.ResultOK {
		t.Errorf("pass record %+v", pass)
	}
	if n := g.svc.retained.Value("tools"); n != 3 {
		t.Errorf("kissmirror_retention_deleted_units_total %d", n)
	}
	// The next plan has nothing left to delete.
	if p2, _ := g.svc.Plan(ctx, g.repo); p2.Deletes != 0 || p2.Total != 3 {
		t.Errorf("second plan %+v", p2)
	}
}

// The safety valve stops the pass, audits retention.stopped and raises an
// event; --confirm runs it.
func TestRunStopsAtTheSafetyValveUntilConfirmed(t *testing.T) {
	g := retentionRig(t, config.RetentionRule{KeepDays: 10})
	for i := 0; i < 12; i++ {
		g.publishAt(fmt.Sprintf("f%02d", i), 30)
	}
	g.publishAt("young", 1)
	g.audit.reset()
	rep, err := g.svc.Run(ctx, system, g.repo, false)
	if err != nil {
		t.Fatal(err)
	}
	if !rep.Stopped || rep.Would != 12 || rep.Deleted != 0 {
		t.Fatalf("report %+v", rep)
	}
	for i := 0; i < 12; i++ {
		if _, ok := g.held(fmt.Sprintf("f%02d", i)); !ok {
			t.Fatal("a stopped pass deleted something")
		}
	}
	calls := g.audit.recorded()
	if len(calls) != 1 || calls[0].action != audit.ActionRetentionStopped || calls[0].detail["would_delete"] != 12 {
		t.Fatalf("audit %+v", calls)
	}
	found := false
	for _, e := range g.events.Recent() {
		found = found || e.Repo == "tools" && strings.Contains(e.Message, "retention stopped") && strings.Contains(e.Message, "--confirm")
	}
	if !found {
		t.Error("no event for the stopped pass")
	}

	rep, err = g.svc.Run(ctx, system, g.repo, true)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Stopped || !rep.Confirmed || rep.Deleted != 12 {
		t.Fatalf("confirmed report %+v", rep)
	}
	if _, ok := g.held("young"); !ok {
		t.Error("the young file went")
	}
}

// A retention.delete record that cannot be written stops the pass: that unit
// and every later one stay, with no tombstone (Plan P ruling R17).
func TestRunStopsWhenTheAuditLogFails(t *testing.T) {
	g := retentionRig(t, config.RetentionRule{KeepDays: 10})
	g.publishAt("a", 30)
	g.publishAt("b", 30)
	g.publishAt("c", 30)
	n := 0
	g.audit.before = func(c auditCall) {
		if c.action == audit.ActionRetentionDelete {
			// The record of the first key is written; every one after
			// it fails.
			if n++; n == 1 {
				g.audit.failing(audit.ResultOK, true)
			}
		}
	}
	rep, err := g.svc.Run(ctx, system, g.repo, false)
	if !errors.Is(err, ErrUnaudited) {
		t.Fatalf("err %v", err)
	}
	if rep.Deleted != 1 || rep.Failed != 1 {
		t.Errorf("report %+v", rep)
	}
	for key, want := range map[string]bool{"a": false, "b": true, "c": true} {
		if _, ok := g.held(key); ok != want {
			t.Errorf("%s held %v, want %v", key, ok, want)
		}
		if gone, _ := g.svc.Tombstoned(ctx, "tools", key); gone == want {
			t.Errorf("%s tombstone %v", key, gone)
		}
	}
}

// A unit held after the plan was made is kept by the pass: Delete reads the
// hold under the package lock (hosted spec §9.5).
func TestRunKeepsAUnitHeldAfterThePlan(t *testing.T) {
	g := retentionRig(t, config.RetentionRule{KeepDays: 10})
	// Two directories: the hold takes the package lock of b's, while the
	// delete of a holds a's.
	g.publishAt("x/a", 30)
	g.publishAt("y/b", 30)
	holding := false
	g.audit.before = func(c auditCall) {
		if c.action == audit.ActionRetentionDelete && c.key == "x/a" && !holding {
			holding = true
			if err := g.svc.Hold(ctx, admin, g.repo, "y/b", "found a bug"); err != nil {
				t.Errorf("hold: %v", err)
			}
		}
	}
	rep, err := g.svc.Run(ctx, system, g.repo, false)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Deleted != 1 || rep.Skipped != 1 {
		t.Errorf("report %+v", rep)
	}
	if _, ok := g.held("y/b"); !ok {
		t.Error("the held file went")
	}
	if err := g.svc.Delete(ctx, system, g.repo, "y/b", store.TombstoneRetention); !errors.Is(err, ErrHeld) {
		t.Errorf("retention delete of a held file: %v", err)
	}
	// Nor does a client's DELETE, with the delete level (Plan P ruling R28).
	if err := g.svc.Delete(ctx, ci, g.repo, "y/b", store.TombstoneDelete); !errors.Is(err, ErrHeld) {
		t.Errorf("client delete of a held file: %v", err)
	}
}

// A repo without rules has no pass and no record; a plan needs the index.
func TestRunWithoutRulesAndPlanWithoutIndex(t *testing.T) {
	g := newRig(t)
	g.mustPublish("a", "x")
	if rep, err := g.svc.Run(ctx, system, g.repo, false); err != nil || rep.Deleted != 0 || len(g.audit.recorded()) != 1 {
		// The publish is the one record.
		t.Errorf("run without rules: %+v %v %d", rep, err, len(g.audit.recorded()))
	}
	if p, err := g.svc.Plan(ctx, g.repo); err != nil || p.Total != 1 || p.Units[0].Reason != "kept: no rule matches" {
		t.Errorf("plan %+v %v", p, err)
	}
	g.svc.d.Index = notReady{g.ix}
	if _, err := g.svc.Plan(ctx, g.repo); !errors.Is(err, ErrIndexNotReady) {
		t.Errorf("plan without index: %v", err)
	}
	proxy := &config.Repo{Name: "pypi", Format: config.FormatPyPI}
	if _, err := g.svc.Plan(ctx, proxy); err == nil {
		t.Error("a proxy repo has no retention")
	}
}

// The raw source: a unit per file, grouped by directory, with its publish
// time, its last use and its hold, read page by page.
func TestRawUnits(t *testing.T) {
	g := newRig(t)
	g.mustPublish("top.txt", "t")
	g.mustPublish("dir/sub/f.txt", "ff")
	used := g.clock.now().Add(time.Hour)
	if err := g.ix.ApplyAccess([]index.Access{{Repo: "tools", Upstream: store.HostedUpstream, Key: "top.txt", At: used, Hits: 1}}); err != nil {
		t.Fatal(err)
	}
	if err := g.svc.Hold(ctx, admin, g.repo, "dir/sub/f.txt", "release 1"); err != nil {
		t.Fatal(err)
	}
	units, err := g.svc.Units(ctx, g.repo)
	if err != nil {
		t.Fatal(err)
	}
	if len(units) != 2 {
		t.Fatalf("units %+v", units)
	}
	f, top := units[0], units[1]
	if f.Name != "dir/sub/f.txt" || f.Group != "dir/sub" || f.Size != 2 || f.Protected != "hold: release 1" ||
		!f.Time.Equal(g.clock.now()) || len(f.Keys) != 1 || f.Keys[0].ID != g.id("dir/sub/f.txt") ||
		f.Keys[0].SHA256 != sum("ff") || !f.Keys[0].PublishedAt.Equal(g.clock.now()) {
		t.Errorf("f %+v", f)
	}
	if top.Group != "" || !top.LastUse.Equal(used) || top.Protected != "" {
		t.Errorf("top %+v", top)
	}
}

var admin = authz.Caller{Principal: auth.Principal{Name: "alice", Kind: auth.KindUser}, Via: audit.ViaUI, IP: "10.0.0.9"}

func (a *fakeAuditor) reset() {
	a.mu.Lock()
	a.calls = nil
	a.mu.Unlock()
}

// keep_last ranks by the publish time to the nanosecond: files a CI job
// publishes within one second keep their order, and the most recent stay
// whatever their names.
func TestKeepLastWithinOneSecond(t *testing.T) {
	g := retentionRig(t, config.RetentionRule{KeepLast: 2})
	for _, key := range []string{"n/a", "n/b", "n/c"} {
		g.mustPublish(key, "bytes of "+key)
		g.clock.advance(time.Millisecond)
	}
	p, err := g.svc.Plan(ctx, g.repo)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, d := range p.Units {
		got[d.Name] = d.Delete
	}
	if !got["n/a"] || got["n/b"] || got["n/c"] {
		t.Fatalf("the plan deletes %v, want the first published, n/a, alone", got)
	}
}

// A pass deletes a key only if it is still what its plan saw (review I2): a
// file published again between the plan and its turn, here while the pass
// deletes another, is another object, and the pass skips it, counted with
// its reason, audited in the pass record.
func TestRunSkipsWhatChangedSinceThePlan(t *testing.T) {
	g := newRig(t, func(r *config.Repo) {
		r.Overwrite = true
		r.Retention = []config.RetentionRule{{KeepDays: 7}}
		r.RetentionMaxFraction = 1
	})
	g.mustPublish("x/a", "old-a")
	g.mustPublish("y/b", "old-b")
	g.clock.advance(30 * 24 * time.Hour)
	g.audit.before = func(c auditCall) {
		if c.action == audit.ActionRetentionDelete && c.key == "x/a" {
			g.audit.before = nil
			if _, err := g.svc.Publish(ctx, g.upload("y/b", "fresh-b")); err != nil {
				t.Errorf("republish b: %v", err)
			}
		}
	}
	rep, err := g.svc.Run(ctx, system, g.repo, false)
	if err != nil {
		t.Fatal(err)
	}
	if body, ok := g.held("y/b"); !ok || body != "fresh-b" {
		t.Fatalf("retention deleted y/b, published a moment ago (keep_days 7): %q %v", body, ok)
	}
	if _, ok := g.held("x/a"); ok {
		t.Error("x/a was not deleted")
	}
	if rep.Deleted != 1 || rep.Skipped != 1 || rep.SkipReasons[SkipChanged] != 1 {
		t.Errorf("report %+v", rep)
	}
	calls := g.audit.recorded()
	last := calls[len(calls)-1]
	if last.action != audit.ActionRetentionPass || last.detail["skip_reasons"] == nil {
		t.Errorf("pass record %+v", last)
	}

	// The same bytes published again are another object too: a delete and
	// a publish of the same file between the plan and its turn.
	g.clock.advance(30 * 24 * time.Hour)
	p, _ := g.svc.Plan(ctx, g.repo)
	if len(p.Units) != 1 || !p.Units[0].Delete {
		t.Fatalf("plan %+v", p.Units)
	}
	g.clock.advance(time.Second)
	if err := g.svc.Delete(ctx, ci, g.repo, "y/b", store.TombstoneDelete); err != nil {
		t.Fatal(err)
	}
	g.mustPublish("y/b", "fresh-b") // overwrite: true reuses the key
	err = g.svc.delete(ctx, system, g.repo, "y/b", store.TombstoneRetention, &p.Units[0].Keys[0])
	wantErr(t, err, ErrChanged)
	if _, ok := g.held("y/b"); !ok {
		t.Error("the republished file was deleted by the plan of the one before")
	}
}

// An object that does not match its sidecar is never deleted by retention
// (review M9): it counts as skipped with the reason that says what to run,
// and one event per pass says it.
func TestRunSkipsUndescribedObjects(t *testing.T) {
	g := retentionRig(t, config.RetentionRule{KeepDays: 1})
	g.publishAt("a/one", 30)
	g.publishAt("a/two", 30)
	old := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, k := range []string{"one", "two"} {
		if err := os.Chtimes(filepath.Join(g.st.Root(), "objects", "tools", store.HostedUpstream, "a", k), old, old); err != nil {
			t.Fatal(err)
		}
	}
	rep, err := g.svc.Run(ctx, system, g.repo, true)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Deleted != 0 || rep.Failed != 0 || rep.Skipped != 2 || rep.SkipReasons[SkipUndescribed] != 2 {
		t.Errorf("report %+v", rep)
	}
	for _, k := range []string{"a/one", "a/two"} {
		if m, err := g.st.Stat(ctx, g.id(k)); m == nil || !errors.Is(err, store.ErrNotDescribed) {
			t.Errorf("%s: %v", k, err)
		}
	}
	n := 0
	for _, ev := range g.events.Recent() {
		if strings.Contains(ev.Message, "run kissmirror index restamp") {
			n++
		}
	}
	if n != 1 {
		t.Errorf("%d events, want one per pass", n)
	}
}

func TestSkippedText(t *testing.T) {
	if got := (RetentionReport{}).SkippedText(); got != "0 skipped" {
		t.Errorf("%q", got)
	}
	r := RetentionReport{Skipped: 3, SkipReasons: map[string]int{SkipHeld: 1, SkipChanged: 2}}
	if got := r.SkippedText(); got != "3 skipped (2 changed since the plan; 1 held since the plan)" {
		t.Errorf("%q", got)
	}
}

// read_only freezes retention (review I6): the plan keeps every unit and
// says why, a pass is refused, and a retention delete of a key is refused
// like a client's.
func TestReadOnlyFreezesRetention(t *testing.T) {
	g := retentionRig(t, config.RetentionRule{KeepDays: 1})
	g.publishAt("a/old", 30)
	g.repo.ReadOnly = true
	g.audit.reset()
	p, err := g.svc.Plan(ctx, g.repo)
	if err != nil {
		t.Fatal(err)
	}
	// Never downloaded, so never used: a publish is not a use (hosted spec
	// §9.1, Plan P final review M1).
	if !p.Frozen || p.Deletes != 0 || p.Units[0].Delete ||
		p.Units[0].Reason != "kept: the repo is read-only, retention is frozen (delete: rule 1, 30 days old, never used)" {
		t.Errorf("plan %+v", p)
	}
	_, err = g.svc.Run(ctx, system, g.repo, true)
	wantErr(t, err, ErrFrozen)
	wantErr(t, err, ErrInvalid)
	wantErr(t, g.svc.Delete(ctx, system, g.repo, "a/old", store.TombstoneRetention), ErrReadOnly)
	if _, ok := g.held("a/old"); !ok {
		t.Error("deleted from a read-only repo")
	}
	if c := g.audit.recorded(); len(c) != 0 {
		t.Errorf("audit %+v", c)
	}
}

// A unit whose sidecar cannot be read is never deleted by retention: it is
// skipped with the reason that says what to do, and both files stay (Plan
// P final review M3).
func TestRunSkipsUnreadableSidecars(t *testing.T) {
	g := retentionRig(t, config.RetentionRule{KeepDays: 1})
	g.publishAt("a/one", 30)
	if err := os.WriteFile(g.sidecarPath("a/one"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	rep, err := g.svc.Run(ctx, system, g.repo, true)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Deleted != 0 || rep.Failed != 0 || rep.Skipped != 1 || rep.SkipReasons[SkipUnreadable] != 1 {
		t.Errorf("report %+v", rep)
	}
	for _, p := range []string{g.objectPath("a/one"), g.sidecarPath("a/one")} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("%s went: %v", p, err)
		}
	}
}
