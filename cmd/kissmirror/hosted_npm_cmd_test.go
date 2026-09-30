package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/audit"
	"github.com/zone33hq/kissmirror/internal/auth"
	"github.com/zone33hq/kissmirror/internal/authz"
	cfgpkg "github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/hosted"
	"github.com/zone33hq/kissmirror/internal/store"
)

// The plan's table of an npm repo (Plan R rulings R10, R13) has a DIST-TAGS
// column, latest first, and a STATE column, a deprecation with its message
// cut to one short line; a raw repo's table has neither.
func TestPrintPlanShowsDistTagsAndState(t *testing.T) {
	at := time.Date(2026, 9, 28, 12, 0, 0, 0, time.UTC)
	long := strings.Repeat("é", 40) + " tail"
	p := hosted.RetentionPlan{Repo: "js", At: at, Total: 3, Units: []hosted.Decision{
		{Unit: hosted.Unit{Name: "@corp/lib@1.0.0", Time: at, Tags: []string{"latest", "next"}, Protected: "hold: legal"}, Reason: "kept: hold: legal"},
		{Unit: hosted.Unit{Name: "@corp/lib@1.1.0", Time: at, State: store.StateDeprecated, StateReason: "use 2.x\tnow"}, Reason: "kept: no rule matches"},
		{Unit: hosted.Unit{Name: "demo@0.1.0", Time: at, State: store.StateDeprecated, StateReason: long}, Reason: "kept: no rule matches"},
	}}
	var out bytes.Buffer
	printPlan(&out, p)
	lines := strings.Split(out.String(), "\n")
	for i, want := range [][]string{
		{"UNIT", "DECISION", "DIST-TAGS", "STATE", "REASON"},
		{"@corp/lib@1.0.0", "latest,next", " - ", "kept: hold: legal"},
		{"@corp/lib@1.1.0", " - ", "deprecated: use 2.x now", "kept: no rule matches"},
		{"demo@0.1.0", "deprecated: " + strings.Repeat("é", 30) + "...  "},
	} {
		for _, w := range want {
			if !strings.Contains(lines[i], w) {
				t.Errorf("line %d has no %q:\n%s", i, w, out.String())
			}
		}
	}
	if strings.Contains(out.String(), "tail") || strings.Contains(out.String(), "\tnow") {
		t.Errorf("the message is not cut to one line:\n%s", out.String())
	}

	out.Reset()
	printPlan(&out, hosted.RetentionPlan{Repo: "files", At: at, Total: 1, Units: []hosted.Decision{
		{Unit: hosted.Unit{Name: "a.txt", Time: at}, Reason: "kept: no rule matches"}}})
	if first := strings.SplitN(out.String(), "\n", 2)[0]; strings.Contains(first, "DIST-TAGS") || strings.Contains(first, "STATE") {
		t.Errorf("a raw repo's table: %q", first)
	}
}

// The unit commands of an npm repo against a running instance, as root
// through the socket (Plan R ruling R13): the plan lists each version as
// <package>@<version> with its dist-tags and its deprecation; hold and
// release take a scoped unit as a person types it; tombstone rm takes a
// deleted version's unit; a unit that is not one, and a pypi command on the
// npm repo, are refused with what to do. Every change is in the audit log.
// The versions are published through the hosted service itself: the
// publish is the npm format's, tested with it.
func TestNPMUnitCommandsAgainstARunningInstance(t *testing.T) {
	data := t.TempDir()
	config := fmt.Sprintf(`listen: "127.0.0.1:0"
admin_listen: "127.0.0.1:0"
data: %q
shutdown_drain: 0s
repos:
  js:
    type: hosted
    format: npm
`, data)
	var svc *hosted.Service
	var js *cfgpkg.Repo
	in := startServeHooks(t, data, config, serveHooks{hosted: func(s *hosted.Service, cfg *cfgpkg.Config) { svc, js = s, cfg.Repo("js") }})
	ci := authz.Caller{Principal: auth.Principal{Name: "ci-build", Kind: auth.KindServiceAccount}, Via: audit.ViaAPI, IP: "127.0.0.1"}
	for _, v := range []struct {
		pkg, version string
		tags         []string
	}{
		{"@corp/lib", "1.0.0", []string{"latest"}}, {"@corp/lib", "1.1.0", []string{"next"}}, {"demo", "0.1.0", nil},
	} {
		key := hosted.NPMKey(v.pkg, v.version)
		body := "tarball of " + key
		// An npm publish reads the package's rows (Plan R ruling R3),
		// which the instance indexes as it starts.
		deadline := time.Now().Add(10 * time.Second)
		for {
			_, err := svc.Publish(context.Background(), hosted.Upload{Repo: js, Key: key, Package: hosted.PackageOf(js, key), Name: v.pkg,
				Version: v.version, Body: strings.NewReader(body), Length: int64(len(body)), Caller: ci, Kind: store.KindFile, Tags: v.tags})
			if err == nil {
				break
			}
			if !errors.Is(err, hosted.ErrIndexNotReady) || time.Now().After(deadline) {
				t.Fatalf("publish %s: %v", key, err)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	if err := svc.SetState(context.Background(), ci, js, "@corp/lib@1.1.0", store.StateDeprecated, "use 1.0.0"); err != nil {
		t.Fatal(err)
	}

	code, plan, errs := authRun(in, "retention", "plan", "js")
	if code != 0 {
		t.Fatalf("retention plan: %d %s", code, errs)
	}
	for _, want := range []string{"DIST-TAGS", "STATE", "@corp/lib@1.0.0 ", "latest", "@corp/lib@1.1.0 ", "deprecated: use 1.0.0",
		"kept: dist-tag: next", "demo@0.1.0 ", "3 units, "} {
		if !strings.Contains(plan, want) {
			t.Errorf("the plan does not say %q:\n%s", want, plan)
		}
	}
	if _, out, _ := authRun(in, "retention", "plan", "js", "--json"); !strings.Contains(out, `"dist_tags": [`) ||
		!strings.Contains(out, `"state_reason": "use 1.0.0"`) {
		t.Errorf("plan --json:\n%s", out)
	}

	if code, _, errs := authRun(in, "hold", "js", "@corp/lib@v1.0.0", "--reason", "the mobile app 4.1 lockfile"); code != 0 {
		t.Fatalf("hold: %d %s", code, errs)
	}
	if _, out, _ := authRun(in, "retention", "plan", "js"); !strings.Contains(out, "kept: hold: the mobile app 4.1 lockfile") {
		t.Errorf("the plan does not show the hold:\n%s", out)
	}
	if code, _, errs := authRun(in, "release", "js", "@corp/lib@1.0.0"); code != 0 {
		t.Fatalf("release: %d %s", code, errs)
	}
	root := authz.Caller{Principal: auth.Root, Via: audit.ViaCLI, IP: "127.0.0.1"}
	// The deleted version is one no latest points to: moving latest is the
	// npm format's to decide (hosted.SetLatestOf), and not this test's.
	if _, err := svc.DeleteUnit(context.Background(), root, js, "@corp/lib@1.1.0"); err != nil {
		t.Fatal(err)
	}
	if code, _, errs := authRun(in, "tombstone", "rm", "js", "@corp/lib@v1.1.0"); code != 0 {
		t.Fatalf("tombstone rm: %d %s", code, errs)
	}
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"hold", "js", "@corp/lib", "--reason", "x"}, "is not a unit of an npm repo, which is named <package>@<version>"},
		{[]string{"hold", "js", "@corp/lib@2.0.0", "--reason", "x"}, "kissmirror: admin: hosted: not found: @corp/lib@2.0.0\n"},
		{[]string{"tombstone", "rm", "js", "@corp/lib@1.1.0"}, "no tombstone"},
		{[]string{"tombstone", "rm", "js", "@corp/lib"}, "is not a unit of an npm repo"},
		{[]string{"pypi", "yank", "js", "demo", "0.1.0"}, "npm deprecate <package>@<version> <message>"},
		{[]string{"pypi", "delete", "js", "demo", "0.1.0"}, "npm unpublish <package>@<version>"},
	} {
		if code, _, errs := authRun(in, c.args...); code != 1 || !strings.Contains(errs, c.want) {
			t.Errorf("%v: %d %q, want %q", c.args, code, errs, c.want)
		}
	}
	in.stop()

	var got []string
	for _, r := range auditOf(t, data) {
		switch r.Action {
		case audit.ActionHold, audit.ActionRelease, audit.ActionTombstoneRemove:
			if r.Actor != "root" || r.Target != "repo:js" {
				t.Errorf("record %+v", r)
			}
			got = append(got, r.Action+" "+r.Result)
		}
	}
	if want := "hold ok|release ok|tombstone.remove ok"; strings.Join(got, "|") != want {
		t.Errorf("audit %q, want %q", strings.Join(got, "|"), want)
	}
}
