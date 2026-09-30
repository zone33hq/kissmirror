package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/audit"
	"github.com/zone33hq/kissmirror/internal/auth"
	"github.com/zone33hq/kissmirror/internal/authz"
	cfgpkg "github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/hosted"
	"github.com/zone33hq/kissmirror/internal/index"
	"github.com/zone33hq/kissmirror/internal/store"
)

// The usage of the hosted repos' commands is one reviewable file.
func TestHostedCommandsUsage(t *testing.T) {
	var all strings.Builder
	for _, cmd := range [][]string{{"retention"}, {"hold"}, {"release"}, {"tombstone"},
		{"oci"}} {
		code, out, errs := runCLI(cmd...)
		if code != 2 || out != "" {
			t.Errorf("%s: code %d, stdout %q", cmd, code, out)
		}
		all.WriteString(errs + "\n")
	}
	golden(t, "hosted-usage.golden", all.String())
	for _, args := range [][]string{
		{"retention", "plan"}, {"retention", "nope", "files"}, {"retention", "plan", "a", "b"},
		{"hold", "files", "a.txt"}, {"hold", "files", "--reason", "x"}, {"release", "files"},
		{"tombstone", "files", "a.txt"}, {"tombstone", "rm", "files"}, {"admin", "reconcile", "extra"},
		{"oci", "delete", "images"}, {"oci", "rm", "images", "app:1"}, {"oci", "delete", "images", "app:1", "extra"},
	} {
		if code, _, _ := runCLI(args...); code != 2 {
			t.Errorf("%v: code %d, want 2", args, code)
		}
	}
}

// The commands against a running instance, as root through the socket: the
// plan of a repo whose file is past its rule, a hold the plan shows, a
// release, a run that deletes what the plan listed, the tombstone removed
// and the key published again, and a reconcile that reports a lost object
// and then accepts it (hosted spec §9.3 to §9.5, §11). Every change is in
// the audit log.
func TestHostedCommandsAgainstARunningInstance(t *testing.T) {
	data := t.TempDir()
	config := fmt.Sprintf(`listen: "127.0.0.1:0"
admin_listen: "127.0.0.1:0"
data: %q
shutdown_drain: 0s
repos:
  files:
    type: hosted
    format: raw
    retention:
      - match: 'ci/.*'
        keep_days: 7
`, data)
	in := startServeConfig(t, data, config)
	for _, args := range [][]string{
		{"group", "create", "publishers"},
		{"group", "grant", "publishers", "files", "delete"},
		{"sa", "create", "ci-build"},
		{"sa", "groups", "ci-build", "publishers"},
	} {
		if code, out, errs := authRun(in, args...); code != 0 {
			t.Fatalf("%v: %d\n%s%s", args, code, out, errs)
		}
	}
	code, secret, errs := authRun(in, "token", "create", "ci-build", "--name", "runners", "--expires", "30d")
	if code != 0 {
		t.Fatalf("token create: %d %s", code, errs)
	}
	secret = strings.TrimSpace(secret)
	do := func(in *instance, method, path, body string) int {
		t.Helper()
		req, _ := http.NewRequest(method, "http://"+in.addr+path, strings.NewReader(body))
		req.SetBasicAuth("token", secret)
		resp, err := harnessClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		return resp.StatusCode
	}
	for _, key := range []string{"ci/old.txt", "ci/new.txt", "rel/1.0.txt"} {
		if st := do(in, http.MethodPut, "/files/"+key, "bytes of "+key); st != http.StatusCreated {
			t.Fatalf("PUT %s: %d", key, st)
		}
	}
	in.stop()

	// ci/old.txt was published thirty days ago: its record says so, and the
	// index is rebuilt from the records at the next start.
	st, err := store.OpenFS(data, store.FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	old := store.ID{Repo: "files", Upstream: store.HostedUpstream, Key: "ci/old.txt"}
	m, err := st.Stat(context.Background(), old)
	if err != nil {
		t.Fatal(err)
	}
	m.Record.PublishedAt = m.Record.PublishedAt.Add(-30 * 24 * time.Hour)
	if err := st.PutMeta(context.Background(), old, m); err != nil {
		t.Fatal(err)
	}
	st.Close()
	if err := os.Remove(filepath.Join(data, index.FileName)); err != nil {
		t.Fatal(err)
	}
	in = startServeConfig(t, data, config)

	var plan string
	deadline := time.Now().Add(10 * time.Second)
	for {
		code, out, errs := authRun(in, "retention", "plan", "files")
		if code == 0 {
			plan = out
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("retention plan: %d %s%s", code, out, errs)
		}
		time.Sleep(20 * time.Millisecond)
	}
	for _, want := range []string{
		"UNIT", "REASON",
		"ci/old.txt", "delete: rule 1, 30 days old",
		"ci/new.txt", "kept: 0 days old, within keep_days 7",
		"rel/1.0.txt", "kept: no rule matches",
		"3 units, ", "the next pass deletes 1 unit, ",
	} {
		if !strings.Contains(plan, want) {
			t.Errorf("the plan does not say %q:\n%s", want, plan)
		}
	}
	if code, out, _ := authRun(in, "retention", "plan", "files", "--json"); code != 0 || !strings.Contains(out, `"deletes": 1`) {
		t.Errorf("plan --json: %d %s", code, out)
	}

	if code, _, errs := authRun(in, "hold", "files", "ci/old.txt", "--reason", "incident 7"); code != 0 || !strings.Contains(errs, "is held") {
		t.Fatalf("hold: %d %s", code, errs)
	}
	if _, out, _ := authRun(in, "retention", "plan", "files"); !strings.Contains(out, "kept: hold: incident 7") || !strings.Contains(out, "deletes 0 units") {
		t.Errorf("plan with the hold:\n%s", out)
	}
	if code, _, errs := authRun(in, "release", "files", "ci/old.txt"); code != 0 {
		t.Fatalf("release: %d %s", code, errs)
	}
	if code, _, errs := authRun(in, "release", "files", "ci/old.txt"); code != 1 || !strings.Contains(errs, "not held") {
		t.Errorf("second release: %d %s", code, errs)
	}
	if code, out, errs := authRun(in, "retention", "run", "files"); code != 0 || !strings.HasPrefix(out, "deleted 1 unit (1 objects, ") {
		t.Fatalf("run: %d %q %s", code, out, errs)
	}
	if st := do(in, http.MethodGet, "/files/ci/old.txt", ""); st != http.StatusNotFound {
		t.Errorf("GET after retention: %d", st)
	}
	if st := do(in, http.MethodPut, "/files/ci/old.txt", "again"); st != http.StatusConflict {
		t.Errorf("PUT over retention's tombstone: %d", st)
	}
	if code, _, errs := authRun(in, "tombstone", "rm", "files", "ci/old.txt"); code != 0 {
		t.Fatalf("tombstone rm: %d %s", code, errs)
	}
	if st := do(in, http.MethodPut, "/files/ci/old.txt", "again"); st != http.StatusCreated {
		t.Errorf("PUT after tombstone rm: %d", st)
	}
	if code, _, errs := authRun(in, "tombstone", "rm", "files", "ci/old.txt"); code != 1 || !strings.Contains(errs, "no tombstone") {
		t.Errorf("second tombstone rm: %d %s", code, errs)
	}

	// A lost object: reconcile reports it and keeps it; accept-missing
	// removes what is left.
	if err := os.Remove(filepath.Join(data, "objects", "files", store.HostedUpstream, "ci", "new.txt")); err != nil {
		t.Fatal(err)
	}
	code, out, errs := authRun(in, "admin", "reconcile")
	if code != 0 || !strings.Contains(out, "hosted data loss: 1 objects missing") ||
		!strings.Contains(out, "files: 1 missing; restore them from a backup, or run kissmirror admin reconcile --accept-missing files") {
		t.Fatalf("reconcile: %d %s%s", code, out, errs)
	}
	code, out, errs = authRun(in, "admin", "reconcile", "--accept-missing", "files")
	if code != 0 || !strings.Contains(out, "accepted the loss in files: 1 objects and 0 pointers removed") || !strings.Contains(out, "ci/new.txt") {
		t.Fatalf("accept-missing: %d %s%s", code, out, errs)
	}
	if _, out, _ := authRun(in, "admin", "reconcile"); strings.Contains(out, "hosted data loss") {
		t.Errorf("the loss is still reported: %s", out)
	}
	if code, _, errs := authRun(in, "retention", "plan", "nope"); code != 1 || !strings.Contains(errs, "not a hosted repo") {
		t.Errorf("plan of an unknown repo: %d %s", code, errs)
	}
	in.stop()

	var got []string
	for _, r := range auditOf(t, data) {
		switch r.Action {
		case audit.ActionHold, audit.ActionRelease, audit.ActionRetentionDelete, audit.ActionRetentionPass,
			audit.ActionTombstoneRemove, audit.ActionReconcileAcceptMissing:
			if r.Actor != "root" || r.Target != "repo:files" {
				t.Errorf("record %+v", r)
			}
			got = append(got, r.Action+" "+r.Result)
		}
	}
	// accept-missing is recorded before (the candidates) and after (what
	// went) its removals (review M8).
	want := "hold ok|release ok|retention.delete ok|retention.pass ok|tombstone.remove ok|reconcile.accept_missing ok|reconcile.accept_missing ok"
	if strings.Join(got, "|") != want {
		t.Errorf("audit %q, want %q", strings.Join(got, "|"), want)
	}
}

// The usage of `pypi` is one reviewable file.
func TestPyPICommandUsage(t *testing.T) {
	code, out, errs := runCLI("pypi")
	if code != 2 || out != "" {
		t.Errorf("pypi: code %d, stdout %q", code, out)
	}
	golden(t, "pypi-usage.golden", errs+"\n")
	for _, args := range [][]string{
		{"pypi", "yank", "libs", "demo"}, {"pypi", "yank", "libs", "demo", "1.0", "extra"}, {"pypi", "nope", "libs", "demo", "1.0"},
		{"pypi", "unyank", "libs", "demo", "1.0", "--reason", "x"}, {"pypi", "yank", "--nope", "libs", "demo", "1.0"},
		{"pypi", "delete", "libs", "demo", "1.0", "--reason", "x"}, {"pypi", "delete", "libs", "demo"},
	} {
		if code, _, _ := runCLI(args...); code != 2 {
			t.Errorf("%v: code %d, want 2", args, code)
		}
	}
}

// Yank and unyank against a running instance, as root through the socket
// (hosted spec §8.2, Plan Q ruling Q13): the version as a person types it
// names the unit the plan lists, which the plan then shows yanked; a hold
// and a release name it the same way; an unyank of a version not yanked, a
// version not there and a repo that is not a hosted pypi one are refused.
// Every change is in the audit log. The files are published through the
// hosted service itself: the upload is the pypi format's, tested with it.
func TestPyPICommandsAgainstARunningInstance(t *testing.T) {
	data := t.TempDir()
	config := fmt.Sprintf(`listen: "127.0.0.1:0"
admin_listen: "127.0.0.1:0"
data: %q
shutdown_drain: 0s
repos:
  libs:
    type: hosted
    format: pypi
  files:
    type: hosted
    format: raw
`, data)
	var svc *hosted.Service
	var libs *cfgpkg.Repo
	in := startServeHooks(t, data, config, serveHooks{hosted: func(s *hosted.Service, cfg *cfgpkg.Config) { svc, libs = s, cfg.Repo("libs") }})
	ci := authz.Caller{Principal: auth.Principal{Name: "ci-build", Kind: auth.KindServiceAccount}, Via: audit.ViaAPI, IP: "127.0.0.1"}
	for _, f := range []struct{ file, version string }{
		{"demo_pkg-1.0-py3-none-any.whl", "1.0"}, {"demo_pkg-1.0.tar.gz", "1.0"}, {"demo_pkg-2.0.tar.gz", "2.0"},
	} {
		key := "files/demo-pkg/" + f.file
		body := "bytes of " + f.file
		// A pypi publish reads the release's files from the index (Plan Q
		// rulings Q28, Q31), which the instance builds as it starts.
		deadline := time.Now().Add(10 * time.Second)
		for {
			_, err := svc.Publish(context.Background(), hosted.Upload{Repo: libs, Key: key, Package: hosted.PackageOf(libs, key),
				Name: "demo-pkg", Version: f.version, Body: strings.NewReader(body), Length: int64(len(body)), Caller: ci, Kind: store.KindFile})
			if err == nil {
				break
			}
			if !errors.Is(err, hosted.ErrIndexNotReady) || time.Now().After(deadline) {
				t.Fatalf("publish %s: %v", f.file, err)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}

	var plan string
	deadline := time.Now().Add(10 * time.Second)
	for {
		code, out, errs := authRun(in, "retention", "plan", "libs")
		if code == 0 {
			plan = out
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("retention plan: %d %s%s", code, out, errs)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !strings.Contains(plan, "demo-pkg==1.0 ") || !strings.Contains(plan, "demo-pkg==2.0 ") || !strings.Contains(plan, "2 units, ") {
		t.Errorf("the plan:\n%s", plan)
	}

	code, out, errs := authRun(in, "pypi", "yank", "libs", "Demo_Pkg", "v1.0", "--reason", "CVE-2026-1234: use 2.0")
	if code != 0 || out != "" || errs != "demo-pkg==1.0 in libs is yanked: pip and uv skip it unless it is pinned with ==\n" {
		t.Fatalf("yank: %d %q %q", code, out, errs)
	}
	if _, out, _ := authRun(in, "retention", "plan", "libs", "--json"); strings.Count(out, `"state": "yanked"`) != 1 {
		t.Errorf("the plan does not show one unit yanked:\n%s", out)
	}
	if code, _, errs := authRun(in, "hold", "libs", "DEMO.pkg==2.0", "--reason", "release candidate"); code != 0 ||
		errs != "DEMO.pkg==2.0 in libs is held: retention keeps it until it is released\n" {
		t.Errorf("hold: %d %q", code, errs)
	}
	if _, out, _ := authRun(in, "retention", "plan", "libs"); !strings.Contains(out, "kept: hold: release candidate") {
		t.Errorf("the plan does not show the hold:\n%s", out)
	}
	if code, _, errs := authRun(in, "release", "libs", "demo-pkg==2.0"); code != 0 {
		t.Errorf("release: %d %s", code, errs)
	}
	code, out, errs = authRun(in, "pypi", "unyank", "libs", "demo-pkg", "1.0")
	if code != 0 || out != "" || errs != "demo-pkg==1.0 in libs is no longer yanked\n" {
		t.Fatalf("unyank: %d %q %q", code, out, errs)
	}
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"pypi", "unyank", "libs", "demo-pkg", "1.0"}, "kissmirror: admin: hosted: the unit is not yanked: demo-pkg==1.0\n"},
		{[]string{"pypi", "yank", "libs", "demo-pkg", "3.0"}, "kissmirror: admin: hosted: not found: demo-pkg==3.0\n"},
		{[]string{"pypi", "yank", "libs", "demo-pkg", "not-a-version"}, "not a valid PEP 440 version"},
		{[]string{"pypi", "yank", "files", "demo-pkg", "1.0"}, "only the versions of a pypi repo are yanked"},
		{[]string{"pypi", "yank", "nope", "demo-pkg", "1.0"}, "not a hosted repo"},
		{[]string{"pypi", "delete", "files", "demo-pkg", "1.0"}, "only the releases of a pypi repo are deleted whole"},
		{[]string{"pypi", "delete", "libs", "demo-pkg", "3.0"}, "kissmirror: admin: hosted: not found: demo-pkg==3.0\n"},
	} {
		if code, _, errs := authRun(in, c.args...); code != 1 || !strings.Contains(errs, c.want) {
			t.Errorf("%v: %d %q, want %q", c.args, code, errs, c.want)
		}
	}
	// A release deleted whole (Plan Q ruling Q33): both its files.
	code, out, errs = authRun(in, "pypi", "delete", "libs", "Demo.Pkg", "1.0.0")
	if code != 0 || out != "" || errs != "demo-pkg==1.0 in libs is deleted (2 files): its file names are never published again\n" {
		t.Fatalf("delete: %d %q %q", code, out, errs)
	}
	if _, out, _ := authRun(in, "retention", "plan", "libs"); strings.Contains(out, "demo-pkg==1.0 ") || !strings.Contains(out, "1 unit, ") {
		t.Errorf("the plan after the delete:\n%s", out)
	}
	in.stop()

	var got []string
	for _, r := range auditOf(t, data) {
		switch r.Action {
		case audit.ActionYank, audit.ActionUnyank, audit.ActionHold, audit.ActionRelease, audit.ActionDelete:
			if r.Actor != "root" || r.Target != "repo:libs" {
				t.Errorf("record %+v", r)
			}
			got = append(got, r.Action+" "+r.Result)
		}
	}
	if want := "yank ok|hold ok|release ok|unyank ok|delete ok|delete ok"; strings.Join(got, "|") != want {
		t.Errorf("audit %q, want %q", strings.Join(got, "|"), want)
	}
}
