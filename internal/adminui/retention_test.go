package adminui

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/jonhicks/kissmirror/internal/auth"
	"github.com/jonhicks/kissmirror/internal/authz"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/hosted"
	"github.com/jonhicks/kissmirror/internal/store"
)

// fakeHosted is the hosted operations over one plan; it records the calls,
// with the caller's name.
type fakeHosted struct {
	mu    sync.Mutex
	cfg   *config.Config
	plan  hosted.RetentionPlan
	calls []string
	// pypi is the plan of the repo "pypi", when a test makes it hosted.
	pypi *hosted.RetentionPlan
	// npm is the plan of the hosted npm repo "js", when a test adds it.
	npm *hosted.RetentionPlan
	// oci is the plan of the hosted oci repo "images", when a test adds
	// it, and ociRun the report of its pass.
	oci    *hosted.RetentionPlan
	ociRun hosted.RetentionReport
}

func (f *fakeHosted) Repos() []*config.Repo {
	var out []*config.Repo
	for _, r := range f.cfg.Repos {
		if r.Hosted() {
			out = append(out, r)
		}
	}
	return out
}

func (f *fakeHosted) note(c authz.Caller, format string, args ...any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, c.Principal.Name+" "+fmt.Sprintf(format, args...))
}

func (f *fakeHosted) recorded() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func (f *fakeHosted) Plan(_ context.Context, _ authz.Caller, repo string) (hosted.RetentionPlan, error) {
	switch {
	case repo == "tools":
		return f.plan, nil
	case repo == "pypi" && f.pypi != nil:
		return *f.pypi, nil
	case repo == "js" && f.npm != nil:
		return *f.npm, nil
	case repo == "images" && f.oci != nil:
		return *f.oci, nil
	}
	return hosted.RetentionPlan{}, fmt.Errorf("%w: %q", hosted.ErrInvalid, repo)
}

func (f *fakeHosted) Run(_ context.Context, c authz.Caller, repo string, confirm bool) (hosted.RetentionReport, error) {
	f.note(c, "run %s %v", repo, confirm)
	if repo == "images" {
		return f.ociRun, nil
	}
	return hosted.RetentionReport{Repo: repo, Deleted: 1, Keys: 1, Bytes: 2048, Units: 3}, nil
}

func (f *fakeHosted) Hold(_ context.Context, c authz.Caller, repo, unit, reason string) error {
	if reason == "" {
		return fmt.Errorf("%w: a hold needs a reason", hosted.ErrInvalid)
	}
	f.note(c, "hold %s %s %s", repo, unit, reason)
	return nil
}

func (f *fakeHosted) Release(_ context.Context, c authz.Caller, repo, unit string) error {
	if unit == "free.txt" {
		return fmt.Errorf("%w: %s", hosted.ErrNotHeld, unit)
	}
	f.note(c, "release %s %s", repo, unit)
	return nil
}

func (f *fakeHosted) Yank(_ context.Context, c authz.Caller, repo, project, version, reason string) (string, error) {
	if version == "9.9" {
		return "", fmt.Errorf("%w: %s==%s", hosted.ErrNotFound, project, version)
	}
	f.note(c, "yank %s %s %s %s", repo, project, version, reason)
	return project + "==" + version, nil
}

func (f *fakeHosted) Unyank(_ context.Context, c authz.Caller, repo, project, version string) (string, error) {
	if version == "2.0" {
		return "", fmt.Errorf("%w: %s==%s", hosted.ErrNotYanked, project, version)
	}
	f.note(c, "unyank %s %s %s", repo, project, version)
	return project + "==" + version, nil
}

// retentionRig is the rig with tools hosted and a plan of three units: one
// deleted, one held, one kept by its rule.
func retentionRig(t *testing.T, stopped bool) (*rig, *fakeHosted) {
	t.Helper()
	fh := &fakeHosted{plan: hosted.RetentionPlan{Repo: "tools", At: testTime, Rules: 1, Total: 3, Bytes: 3000,
		Deletes: 1, DeleteBytes: 1000, MaxFraction: 0.5, Stopped: stopped,
		Units: []hosted.Decision{
			{Unit: hosted.Unit{Name: "ci/old.tgz", Size: 1000, Time: testTime.AddDate(0, 0, -30)}, Delete: true, Rule: 1,
				Reason: "delete: rule 1, 30 days old, never used"},
			{Unit: hosted.Unit{Name: "ci/held.tgz", Size: 1000, Time: testTime.AddDate(0, 0, -30), Protected: "hold: bisect"}, Rule: 1,
				Reason: "kept: hold: bisect"},
			{Unit: hosted.Unit{Name: "free.txt", Size: 1000, Time: testTime.AddDate(0, 0, -1), LastUse: testTime.AddDate(0, 0, -1)},
				Reason: "kept: no rule matches"},
		}}}
	g := newRig(t, hostedTools, func(d *Deps) {
		d.Config.Repos[1].Retention = []config.RetentionRule{{KeepDays: 7}}
		fh.cfg = d.Config
		d.Hosted = fh
	})
	return g, fh
}

// An admin finds the retention pages in the top bar, the list with what the
// next pass deletes, and a repo's plan with a hold form per unit and a
// release for the held one; a hold, a release and a run go to the hosted
// operations as the session's principal.
func TestRetentionPages(t *testing.T) {
	g, fh := retentionRig(t, false)
	s, token := g.signIn()
	body := wantPage(t, g.get(pathRetention, s), http.StatusOK)
	for _, want := range []string{`href="/_admin/retention"`, `href="/_admin/retention/tools"`, "1 rule", "3 units, 2.9 KiB", "1 unit, 1000 B"} {
		if !strings.Contains(body, want) {
			t.Errorf("the list has no %q:\n%s", want, body)
		}
	}
	body = wantPage(t, g.get(pathRetention+"/tools", s), http.StatusOK)
	for _, want := range []string{
		"1. every unit, keep_days 7", "delete: rule 1, 30 days old, never used", "kept: hold: bisect", "30 days",
		`name="do" value="release"`, `name="do" value="hold"`, `name="unit" value="ci/old.tgz"`, "1 day ago",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the repo page has no %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "safety valve stops this pass") {
		t.Error("a pass under the valve is said to be stopped")
	}

	w := g.post(pathRetention+"/tools", s, form(token, "do", "hold", "unit", "ci/old.tgz", "reason", "incident 9"))
	wantRedirect(t, w, pathRetention+"/tools?done=held")
	w = g.post(pathRetention+"/tools", s, form(token, "do", "release", "unit", "ci/held.tgz"))
	wantRedirect(t, w, pathRetention+"/tools?done=released")
	if body := wantPage(t, g.get(pathRetention+"/tools?done=held", s), http.StatusOK); !strings.Contains(body, "retention keeps it until it is released") {
		t.Error("no notice after a hold")
	}
	body = wantPage(t, g.post(pathRetention+"/tools", s, form(token, "do", "run-ask")), http.StatusOK)
	if !strings.Contains(body, "Run the retention pass of tools now?") || !strings.Contains(body, "1 unit of 3, 1000 B") || strings.Contains(body, `name="confirm"`) {
		t.Errorf("the confirmation:\n%s", body)
	}
	body = wantPage(t, g.post(pathRetention+"/tools", s, form(token, "do", "run")), http.StatusOK)
	if !strings.Contains(body, "The pass deleted 1 unit (2.0 KiB); 0 skipped, 0 failed.") {
		t.Errorf("after the run:\n%s", body)
	}
	want := []string{"root hold tools ci/old.tgz incident 9", "root release tools ci/held.tgz", "root run tools false"}
	if got := fh.recorded(); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("calls %q, want %q", got, want)
	}

	// A hold without a reason, a release of a unit not held, a repo that is
	// not hosted: the operations' refusals, with their statuses.
	if body := wantPage(t, g.post(pathRetention+"/tools", s, form(token, "do", "hold", "unit", "ci/old.tgz")), http.StatusBadRequest); !strings.Contains(body, "A hold needs a reason") {
		t.Errorf("hold without a reason:\n%s", body)
	}
	wantPage(t, g.post(pathRetention+"/tools", s, form(token, "do", "release", "unit", "free.txt")), http.StatusConflict)
	wantPage(t, g.get(pathRetention+"/pypi", s), http.StatusBadRequest)
	wantPage(t, g.post(pathRetention+"/tools", s, form(token, "do", "nope")), http.StatusBadRequest)
	// A form without the session's token changes nothing.
	n := len(fh.recorded())
	wantPage(t, g.post(pathRetention+"/tools", s, form("wrong", "do", "run")), http.StatusForbidden)
	if len(fh.recorded()) != n {
		t.Error("a forged form ran")
	}
}

// When the safety valve stops the pass, the page says so, and the
// confirmation carries the checkbox that runs it anyway.
func TestRetentionRunPastTheValve(t *testing.T) {
	g, fh := retentionRig(t, true)
	s, token := g.signIn()
	if body := wantPage(t, g.get(pathRetention+"/tools", s), http.StatusOK); !strings.Contains(body, "The safety valve stops this pass") {
		t.Errorf("no warning:\n%s", body)
	}
	body := wantPage(t, g.post(pathRetention+"/tools", s, form(token, "do", "run-ask")), http.StatusOK)
	if !strings.Contains(body, `name="confirm" value="on"`) {
		t.Errorf("no confirmation box:\n%s", body)
	}
	wantPage(t, g.post(pathRetention+"/tools", s, form(token, "do", "run", "confirm", "on")), http.StatusOK)
	if got := fh.recorded(); len(got) != 1 || got[0] != "root run tools true" {
		t.Errorf("calls %q", got)
	}
}

// The pages are an admin's: a reader is refused them and has no link; an
// instance without a hosted repo has neither.
func TestRetentionPagesAreAdminOnly(t *testing.T) {
	g, fh := retentionRig(t, false)
	g.group("readers", false, map[string]auth.Level{"tools": auth.Delete})
	pw := g.user("bob", "readers")
	s, token := g.signInAs("bob", pw)
	wantPage(t, g.get(pathRetention, s), http.StatusForbidden)
	wantPage(t, g.post(pathRetention+"/tools", s, form(token, "do", "run")), http.StatusForbidden)
	if body := wantPage(t, g.get(pathObjects, s), http.StatusOK); strings.Contains(body, `href="/_admin/retention"`) {
		t.Error("a reader has the retention link")
	}
	if len(fh.recorded()) != 0 {
		t.Error("a reader reached the operations")
	}

	g = newRig(t)
	s, _ = g.signIn()
	if body := wantPage(t, g.get(pathObjects, s), http.StatusOK); strings.Contains(body, `href="/_admin/retention"`) {
		t.Error("the link without a hosted repo")
	}
	wantPage(t, g.get(pathRetention, s), http.StatusNotFound)
}

// pypiRetentionRig is the rig with the repo "pypi" hosted too and a plan of
// two versions of a project, 1.0 yanked; frozen makes the repo read_only.
func pypiRetentionRig(t *testing.T, frozen bool) (*rig, *fakeHosted) {
	t.Helper()
	fh := &fakeHosted{pypi: &hosted.RetentionPlan{Repo: "pypi", At: testTime, Total: 2, Bytes: 2000, MaxFraction: 0.5, Frozen: frozen,
		Units: []hosted.Decision{
			{Unit: hosted.Unit{Name: "demo-pkg==1.0", Match: "1.0", Group: "demo-pkg", Size: 1000, Time: testTime.AddDate(0, 0, -3),
				State: store.StateYanked}, Reason: "kept: no rule matches"},
			{Unit: hosted.Unit{Name: "demo-pkg==2.0", Match: "2.0", Group: "demo-pkg", Size: 1000, Time: testTime.AddDate(0, 0, -1)},
				Reason: "kept: no rule matches"},
		}}}
	g := newRig(t, hostedTools, func(d *Deps) {
		d.Config.Repos[0].Type = config.TypeHosted
		d.Config.Repos[0].ReadOnly = frozen
		fh.cfg = d.Config
		d.Hosted = fh
	})
	return g, fh
}

// A pypi repo's page has a yank column: Unyank for the yanked version, a
// Yank form with an optional reason for the other, each with the session's
// form token; both go to the hosted operations as the session's principal,
// and their refusals come back with their statuses (hosted spec §8.2, Plan Q
// ruling Q13). A raw repo's page has no such column.
func TestRetentionPageYanksPyPIVersions(t *testing.T) {
	g, fh := pypiRetentionRig(t, false)
	s, token := g.signIn()
	body := wantPage(t, g.get(pathRetention+"/pypi", s), http.StatusOK)
	for _, want := range []string{
		"<th>yank</th>", `name="do" value="unyank"`, `name="do" value="yank"`, `name="project" value="demo-pkg"`,
		`name="version" value="1.0"`, `name="version" value="2.0"`, `placeholder="why (optional)"`, `name="csrf" value="` + token + `"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the pypi page has no %q:\n%s", want, body)
		}
	}
	// One unyank form (1.0) and one yank form (2.0).
	if strings.Count(body, `value="unyank"`) != 1 || strings.Count(body, `value="yank"`) != 1 {
		t.Errorf("the forms:\n%s", body)
	}

	w := g.post(pathRetention+"/pypi", s, form(token, "do", "yank", "project", "demo-pkg", "version", "2.0", "reason", "CVE-2026-1234"))
	wantRedirect(t, w, pathRetention+"/pypi?done=yanked")
	w = g.post(pathRetention+"/pypi", s, form(token, "do", "unyank", "project", "demo-pkg", "version", "1.0"))
	wantRedirect(t, w, pathRetention+"/pypi?done=unyanked")
	if body := wantPage(t, g.get(pathRetention+"/pypi?done=yanked", s), http.StatusOK); !strings.Contains(body, "The version is yanked") {
		t.Error("no notice after a yank")
	}
	if body := wantPage(t, g.get(pathRetention+"/pypi?done=unyanked", s), http.StatusOK); !strings.Contains(body, "The yank is cleared") {
		t.Error("no notice after an unyank")
	}
	want := []string{"root yank pypi demo-pkg 2.0 CVE-2026-1234", "root unyank pypi demo-pkg 1.0"}
	if got := fh.recorded(); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("calls %q, want %q", got, want)
	}

	// An unyank of a version not yanked, a yank of a version not there.
	if body := wantPage(t, g.post(pathRetention+"/pypi", s, form(token, "do", "unyank", "project", "demo-pkg", "version", "2.0")), http.StatusConflict); !strings.Contains(body, "The unit is not yanked") {
		t.Errorf("unyank of a version not yanked:\n%s", body)
	}
	wantPage(t, g.post(pathRetention+"/pypi", s, form(token, "do", "yank", "project", "demo-pkg", "version", "9.9")), http.StatusNotFound)
	// A form without the session's token changes nothing.
	n := len(fh.recorded())
	wantPage(t, g.post(pathRetention+"/pypi", s, form("wrong", "do", "yank", "project", "demo-pkg", "version", "2.0")), http.StatusForbidden)
	if len(fh.recorded()) != n {
		t.Error("a forged yank ran")
	}

	// The raw repo's page has no yank column.
	if body := wantPage(t, g.get(pathRetention+"/tools", s), http.StatusOK); strings.Contains(body, "<th>yank</th>") || strings.Contains(body, `value="yank"`) {
		t.Errorf("the raw page has a yank column:\n%s", body)
	}
}

// A read_only pypi repo's page shows which version is yanked, with no yank
// or unyank form: the repo's writes are frozen, a yank's with them.
func TestRetentionPageOfAFrozenPyPIRepo(t *testing.T) {
	g, _ := pypiRetentionRig(t, true)
	s, _ := g.signIn()
	body := wantPage(t, g.get(pathRetention+"/pypi", s), http.StatusOK)
	if !strings.Contains(body, "<th>yank</th>") || !strings.Contains(body, "<td>yanked") || strings.Contains(body, `value="yank"`) || strings.Contains(body, `value="unyank"`) {
		t.Errorf("the frozen page:\n%s", body)
	}
}

// A reader is refused a yank as every other change of these pages.
func TestRetentionYankIsAdminOnly(t *testing.T) {
	g, fh := pypiRetentionRig(t, false)
	g.group("readers", false, map[string]auth.Level{"pypi": auth.Delete})
	pw := g.user("bob", "readers")
	s, token := g.signInAs("bob", pw)
	wantPage(t, g.post(pathRetention+"/pypi", s, form(token, "do", "yank", "project", "demo-pkg", "version", "2.0")), http.StatusForbidden)
	wantPage(t, g.post(pathRetention+"/pypi", s, form(token, "do", "unyank", "project", "demo-pkg", "version", "1.0")), http.StatusForbidden)
	if len(fh.recorded()) != 0 {
		t.Error("a reader reached the operations")
	}
}
