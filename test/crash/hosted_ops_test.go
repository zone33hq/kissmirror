//go:build crash

package crash

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/audit"
	"github.com/jonhicks/kissmirror/internal/guides"
	"github.com/jonhicks/kissmirror/internal/store"
)

// The operations of hosted repos (hosted spec §9.3 to §9.5, §11, Plan P
// rulings R10, R16, R17, R28) against the real binary, driven by the CLI
// as an operator drives them. They live in this suite rather than in the
// client matrix because retention needs a file older than its rule, and
// making one means stopping the instance, rewriting a record and starting
// again, which the matrix's shared instances cannot do while their rows
// run; this suite's instances are started and stopped at will.
//
// The repos are the Hosted guide's lifecycle layout, its hosted.layout
// snippet as it stands (tools-ci, tools-snapshots, tools), and one proxy
// raw repo for the refusals.

// proxyFiles is a proxy raw repo appended to the layout: the operations
// refuse it. Its upstream is never asked anything.
const proxyFiles = `  files:
    format: raw
    upstreams:
      - name: up
        url: http://127.0.0.1:9/
`

// hostedSnippet is one snippet of the Hosted guide, rendered for host.
func hostedSnippet(t *testing.T, host, id string) string {
	t.Helper()
	g, err := guides.HostedGuide(guides.Data{Host: host})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range g.Snippets {
		if s.ID == id {
			return s.Body
		}
	}
	t.Fatalf("the Hosted guide has no snippet %s", id)
	return ""
}

// cliRun runs one command of this build against the running instance's
// admin listener and returns its exit code and both streams, for the
// commands that must fail.
func (in *instance) cliRun(args ...string) (int, string, string) {
	in.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, in.bin, append(args, "--admin", "http://"+in.admin)...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return 0, stdout.String(), stderr.String()
	case errors.As(err, &exit):
		return exit.ExitCode(), stdout.String(), stderr.String()
	}
	in.t.Fatalf("kissmirror %s: %v", strings.Join(args, " "), err)
	return 0, "", ""
}

// auditedRepo counts the records of one action and result on a repo,
// whatever their key: a pass, a stop and an acceptance name no key.
func auditedRepo(t *testing.T, data, action, result, repo string) int {
	t.Helper()
	n := 0
	for cursor := ""; ; {
		recs, next, err := audit.ReadDir(context.Background(), filepath.Join(data, "audit"),
			audit.Query{Action: action, Result: result, Cursor: cursor})
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range recs {
			if r.Target == "repo:"+repo {
				n++
			}
		}
		if next == "" {
			return n
		}
		cursor = next
	}
}

// scrape reads /_metrics with a token: once a hosted repo is configured it
// answers only an account that reads every repo (the Tokens guide).
func (in *instance) scrape(token string) map[string]float64 {
	in.t.Helper()
	return parseMetrics(in.expect(http.StatusOK, http.MethodGet, "/_metrics", token, nil))
}

// ageRecord moves a hosted object's publish time back by days, with the
// instance stopped, as time would have: the record is the truth, and the
// index is rebuilt from it at the next start.
func ageRecord(t *testing.T, data, repo, key string, days int) {
	t.Helper()
	st, err := store.OpenFS(data, store.FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	id := store.ID{Repo: repo, Upstream: store.HostedUpstream, Key: key}
	m, err := st.Stat(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	m.Record.PublishedAt = m.Record.PublishedAt.Add(-time.Duration(days) * 24 * time.Hour)
	if err := st.PutMeta(context.Background(), id, m); err != nil {
		t.Fatal(err)
	}
}

// TestHostedOperations runs the operations in the order an operator meets
// them: the retention plan as text and as JSON, a hold the plan shows and
// that a client's DELETE cannot get past, a release, the Hosted guide's
// retention snippet as it stands, the tombstone retention leaves and its
// removal, the safety valve and --confirm, a lost object reconcile reports
// and --accept-missing accepts, and the refusal of every operation on a
// repo that is not hosted. Each change is in the audit log.
func TestHostedOperations(t *testing.T) {
	// The host only matters to the snippets' URLs, which these do not use.
	layout := hostedSnippet(t, "http://localhost", "hosted.layout")
	in := newInstanceWith(t, strings.TrimRight(layout, "\n")+"\n"+proxyFiles)
	in.start()
	for _, args := range [][]string{
		{"sa", "create", "ci-ops"},
		{"group", "create", "ops"},
		{"group", "grant", "ops", "tools-ci", "delete"},
		{"group", "grant", "ops", "tools-snapshots", "delete"},
		{"group", "grant", "ops", "tools", "delete"},
		{"sa", "groups", "ci-ops", "ops"},
		{"sa", "create", "prometheus"},
		{"group", "create", "readers"},
		{"group", "grant", "readers", "*", "read"},
		{"sa", "groups", "prometheus", "readers"},
	} {
		in.cli(args...)
	}
	token := strings.TrimSpace(in.cli("token", "create", "ci-ops", "--name", "ops"))
	metricsToken := strings.TrimSpace(in.cli("token", "create", "prometheus", "--name", "scrape"))

	body := func(key string) []byte { return []byte("bytes of " + key + "\n") }
	put := func(want int, path string) {
		t.Helper()
		in.expect(want, http.MethodPut, path, token, body(path))
	}
	put(http.StatusCreated, "/tools-ci/ci/old.bin")
	put(http.StatusCreated, "/tools-ci/ci/new.bin")
	for i := range 22 {
		put(http.StatusCreated, fmt.Sprintf("/tools-snapshots/nightly/n-%02d.bin", i))
	}
	put(http.StatusCreated, "/tools/rel/1.0.bin")
	put(http.StatusCreated, "/tools/rel/2.0.bin")
	in.stop()
	ageRecord(t, in.data, "tools-ci", "ci/old.bin", 30)
	removeIndex(t, in.data)
	in.start()

	// The plan, once the index is rebuilt: the dry run changes nothing.
	var plan string
	deadline := time.Now().Add(30 * time.Second)
	for {
		code, out, errs := in.cliRun("retention", "plan", "tools-ci")
		if code == 0 {
			plan = out
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("retention plan: %d %s%s", code, out, errs)
		}
		time.Sleep(50 * time.Millisecond)
	}
	for _, want := range []string{
		"UNIT", "DECISION", "REASON",
		"ci/old.bin", "delete: rule 1, 30 days old",
		"ci/new.bin", "kept: 0 days old, within keep_days 15",
		"2 units, ", "the next pass deletes 1 unit, ",
	} {
		if !strings.Contains(plan, want) {
			t.Errorf("the plan does not say %q:\n%s", want, plan)
		}
	}
	if out := in.cli("retention", "plan", "tools-ci", "--json"); !strings.Contains(out, `"deletes": 1`) || !strings.Contains(out, `"ci/old.bin"`) {
		t.Errorf("plan --json:\n%s", out)
	}

	// A hold: the plan keeps the file and says why, and a client with the
	// delete level cannot delete it either (Plan P ruling R28).
	if code, _, errs := in.cliRun("hold", "tools-ci", "ci/old.bin", "--reason", "incident 7"); code != 0 || !strings.Contains(errs, "is held") {
		t.Fatalf("hold: %d %s", code, errs)
	}
	if out := in.cli("retention", "plan", "tools-ci"); !strings.Contains(out, "kept: hold: incident 7") || !strings.Contains(out, "deletes 0 units") {
		t.Errorf("the plan with the hold:\n%s", out)
	}
	if code, msg := in.do(http.MethodDelete, "/tools-ci/ci/old.bin", token, nil); code != http.StatusConflict ||
		!strings.Contains(msg, "ci/old.bin is held (incident 7): release it first") {
		t.Errorf("DELETE of a held file: %d %s", code, msg)
	}
	if got := in.expect(http.StatusOK, http.MethodGet, "/tools-ci/ci/old.bin", token, nil); got != string(body("/tools-ci/ci/old.bin")) {
		t.Errorf("the held file serves %q", got)
	}
	if n := audited(t, in.data, audit.ActionDelete, audit.ResultRefused, "tools-ci", "ci/old.bin"); n != 1 {
		t.Errorf("%d refused delete records for the held file, want 1", n)
	}
	if n := audited(t, in.data, audit.ActionHold, audit.ResultOK, "tools-ci", "ci/old.bin"); n != 1 {
		t.Errorf("%d hold records, want 1", n)
	}
	in.cli("release", "tools-ci", "ci/old.bin")
	if code, _, errs := in.cliRun("release", "tools-ci", "ci/old.bin"); code != 1 || !strings.Contains(errs, "not held") {
		t.Errorf("a second release: %d %s", code, errs)
	}

	// The Hosted guide's retention snippet as it stands: the plan, then a
	// pass now (Plan P ruling R23).
	out := in.snippet("hosted.retention", "--admin http://"+in.admin)
	if !strings.Contains(out, "delete: rule 1, 30 days old") || !strings.Contains(out, "deleted 1 unit (1 objects, ") {
		t.Errorf("the hosted.retention snippet printed:\n%s", out)
	}
	if code, _ := in.do(http.MethodGet, "/tools-ci/ci/old.bin", token, nil); code != http.StatusNotFound {
		t.Errorf("GET of what retention deleted: %d", code)
	}
	in.expect(http.StatusOK, http.MethodGet, "/tools-ci/ci/new.bin", token, nil)
	if code, msg := in.do(http.MethodPut, "/tools-ci/ci/old.bin", token, body("again")); code != http.StatusConflict || !strings.Contains(msg, "tombstone") {
		t.Errorf("PUT over retention's tombstone: %d %s", code, msg)
	}
	if n := audited(t, in.data, audit.ActionRetentionDelete, audit.ResultOK, "tools-ci", "ci/old.bin"); n != 1 {
		t.Errorf("%d retention.delete records, want 1", n)
	}
	if n := auditedRepo(t, in.data, audit.ActionRetentionPass, audit.ResultOK, "tools-ci"); n != 1 {
		t.Errorf("%d retention.pass records, want 1", n)
	}

	// The tombstone, removed by an admin, frees the name once.
	in.cli("tombstone", "rm", "tools-ci", "ci/old.bin")
	put(http.StatusCreated, "/tools-ci/ci/old.bin")
	if code, _, errs := in.cliRun("tombstone", "rm", "tools-ci", "ci/old.bin"); code != 1 || !strings.Contains(errs, "no tombstone") {
		t.Errorf("a second tombstone rm: %d %s", code, errs)
	}
	if n := audited(t, in.data, audit.ActionTombstoneRemove, audit.ResultOK, "tools-ci", "ci/old.bin"); n != 1 {
		t.Errorf("%d tombstone.remove records, want 1", n)
	}

	// The safety valve: keep_last 10 of 22 nightly files deletes 12, more
	// than half of the repo and more than ten. The pass deletes nothing
	// until --confirm.
	if out := in.cli("retention", "plan", "tools-snapshots"); !strings.Contains(out, "the next pass deletes 12 units") ||
		!strings.Contains(out, "The safety valve stops this pass") {
		t.Errorf("the plan of tools-snapshots:\n%s", out)
	}
	code, _, errs := in.cliRun("retention", "run", "tools-snapshots")
	if code != 1 || !strings.Contains(errs, "the safety valve stopped the pass: it would delete 12 of 22 units") ||
		!strings.Contains(errs, "kissmirror retention run tools-snapshots --confirm") {
		t.Fatalf("a run past the valve: %d %s", code, errs)
	}
	in.expect(http.StatusOK, http.MethodGet, "/tools-snapshots/nightly/n-00.bin", token, nil)
	if n := auditedRepo(t, in.data, audit.ActionRetentionStopped, audit.ResultRefused, "tools-snapshots"); n != 1 {
		t.Errorf("%d retention.stopped records, want 1", n)
	}
	if out := in.cli("retention", "run", "tools-snapshots", "--confirm"); !strings.HasPrefix(out, "deleted 12 units (12 objects, ") {
		t.Errorf("run --confirm: %s", out)
	}
	if code, _ := in.do(http.MethodGet, "/tools-snapshots/nightly/n-11.bin", token, nil); code != http.StatusNotFound {
		t.Errorf("the oldest nightly files are still served: %d", code)
	}
	in.expect(http.StatusOK, http.MethodGet, "/tools-snapshots/nightly/n-12.bin", token, nil)
	in.expect(http.StatusOK, http.MethodGet, "/tools-snapshots/nightly/n-21.bin", token, nil)

	// A lost object: reported with its gauge, kept, then accepted.
	object, _, _ := hostedPaths(in.data, "tools", "rel/1.0.bin")
	if err := os.Remove(object); err != nil {
		t.Fatal(err)
	}
	out = in.cli("admin", "reconcile")
	if !strings.Contains(out, "hosted data loss: 1 objects missing") ||
		!strings.Contains(out, "tools: 1 missing; restore them from a backup, or run kissmirror admin reconcile --accept-missing tools") {
		t.Fatalf("reconcile:\n%s", out)
	}
	if v := metric(in.scrape(metricsToken), "kissmirror_hosted_missing_objects", `repo="tools"`); v != 1 {
		t.Errorf("kissmirror_hosted_missing_objects{repo=\"tools\"} = %g, want 1", v)
	}
	out = in.cli("admin", "reconcile", "--accept-missing", "tools")
	if !strings.Contains(out, "accepted the loss in tools: 1 objects and 0 pointers removed") || !strings.Contains(out, "rel/1.0.bin") {
		t.Fatalf("accept-missing:\n%s", out)
	}
	// One record before the removal, with the candidates, and one after,
	// with what was removed (review M8).
	if n := auditedRepo(t, in.data, audit.ActionReconcileAcceptMissing, audit.ResultOK, "tools"); n != 2 {
		t.Errorf("%d reconcile.accept_missing records, want 2", n)
	}
	if out := in.cli("admin", "reconcile"); strings.Contains(out, "hosted data loss") {
		t.Errorf("the accepted loss is still reported:\n%s", out)
	}
	if v := metric(in.scrape(metricsToken), "kissmirror_hosted_missing_objects", `repo="tools"`); v != 0 {
		t.Errorf("kissmirror_hosted_missing_objects{repo=\"tools\"} = %g after the acceptance, want 0", v)
	}
	in.expect(http.StatusOK, http.MethodGet, "/tools/rel/2.0.bin", token, nil)

	// A repo that is not hosted has none of these operations.
	for _, args := range [][]string{
		{"retention", "plan", "files"},
		{"retention", "run", "files"},
		{"hold", "files", "a.bin", "--reason", "x"},
		{"release", "files", "a.bin"},
		{"tombstone", "rm", "files", "a.bin"},
		{"admin", "reconcile", "--accept-missing", "files"},
	} {
		if code, _, errs := in.cliRun(args...); code != 1 || !strings.Contains(errs, "not a hosted repo") {
			t.Errorf("%s: %d %s", strings.Join(args, " "), code, errs)
		}
	}
}
