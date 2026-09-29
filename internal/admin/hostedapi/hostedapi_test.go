package hostedapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/admin"
	"github.com/jonhicks/kissmirror/internal/audit"
	"github.com/jonhicks/kissmirror/internal/auth"
	"github.com/jonhicks/kissmirror/internal/authz"
	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/hosted"
	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/metrics"
	"github.com/jonhicks/kissmirror/internal/store"
	"github.com/jonhicks/kissmirror/internal/workers"
)

var ctx = context.Background()

// passes runs retention through the hosted service directly and counts the
// reconcile passes: the workers' locks are theirs to test.
type passes struct {
	svc        *hosted.Service
	cfg        *config.Config
	reconciles int
}

func (p *passes) RunRetention(ctx context.Context, c authz.Caller, repo string, confirm bool) (hosted.RetentionReport, error) {
	return p.svc.Run(ctx, c, p.cfg.Repo(repo), confirm)
}

func (p *passes) RunReconcile(context.Context) (workers.ReconcileReport, error) {
	p.reconciles++
	return workers.ReconcileReport{Walked: 1}, nil
}

// rig is the operations over a real store, index, engine, hosted service,
// authz and audit log, with a hosted raw repo "files" whose rule keeps ten
// days, and the socket's handler acting as root.
type rig struct {
	t      *testing.T
	ops    *Ops
	az     *authz.Service
	log    *audit.Log
	svc    *hosted.Service
	st     *store.FS
	ix     *index.Index
	client *admin.Client
	w      *passes
	data   string
}

func newRig(t *testing.T) *rig {
	t.Helper()
	data := t.TempDir()
	st, err := store.OpenFS(data, store.FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	ix, err := index.Open(filepath.Join(data, index.FileName))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ix.Close() })
	if _, err := ix.Rebuild(ctx, st, time.Now()); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		Auth: config.AuthSettings{TokenDefaultDays: 90, TokenMaxDays: 365, PasswordMinLength: 12, AuditKeepDays: 400},
		Repos: []*config.Repo{
			{Name: "files", Type: config.TypeHosted, Format: config.FormatRaw, MaxUpload: 1 << 20, RetentionMaxFraction: 0.5,
				Retention: []config.RetentionRule{{Match: &config.Pattern{Source: "ci/.*", RE: regexp.MustCompile(`^(?:ci/.*)$`)}, KeepDays: 10}}},
			{Name: "pypi", Format: config.FormatPyPI},
			{Name: "libs", Type: config.TypeHosted, Format: config.FormatPyPI, MaxUpload: 1 << 20, RetentionMaxFraction: 0.5},
			{Name: "frozen", Type: config.TypeHosted, Format: config.FormatPyPI, MaxUpload: 1 << 20, RetentionMaxFraction: 0.5, ReadOnly: true},
			{Name: "js", Type: config.TypeHosted, Format: config.FormatNPM, MaxUpload: 1 << 20, RetentionMaxFraction: 0.5},
			{Name: "images", Type: config.TypeHosted, Format: config.FormatOCI, MaxUpload: 1 << 20, RetentionMaxFraction: 0.5,
				ImmutableTags: &config.Pattern{Source: `v.*`, RE: regexp.MustCompile(`^(?:v.*)$`)}},
		},
	}
	authStore, err := auth.OpenFileStore(filepath.Join(data, "auth"), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	log, err := audit.Open(filepath.Join(data, "audit"), audit.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { log.Close() })
	az := authz.New(authz.Options{Store: authStore, Audit: log, Config: cfg, PasswordIterations: 1})
	if err := az.Bootstrap(ctx); err != nil {
		t.Fatal(err)
	}
	reg := metrics.NewRegistry()
	eng, err := cache.New(cache.Options{Config: cfg, Store: st, Index: ix, Registry: reg, Tallies: metrics.NewTallies(), Events: metrics.NewEvents()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(eng.Close)
	svc, err := hosted.New(hosted.Deps{Config: cfg, Store: st, Index: ix, Engine: eng, Audit: az, Metrics: reg})
	if err != nil {
		t.Fatal(err)
	}
	w := &passes{svc: svc, cfg: cfg}
	g := &rig{t: t, az: az, log: log, svc: svc, st: st, ix: ix, w: w, data: data,
		ops: &Ops{Authz: az, Hosted: svc, Workers: w, Config: cfg}}
	root := authz.Caller{Principal: auth.Root, Via: audit.ViaCLI, IP: "127.0.0.1"}
	h := Handler(g.ops, cfg)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeHTTP(w, r.WithContext(authz.WithCaller(r.Context(), root)))
	}))
	t.Cleanup(srv.Close)
	g.client = &admin.Client{Base: srv.URL}
	return g
}

var ci = authz.Caller{Principal: auth.Principal{Name: "ci-bot", Kind: auth.KindServiceAccount}, Via: audit.ViaAPI, IP: "10.0.0.7"}

// publish stores a file published daysOld days ago: the record's time is
// rewritten, as a clock would have set it.
func (g *rig) publish(key string, daysOld int) {
	g.t.Helper()
	repo := g.ops.Config.Repo("files")
	if _, err := g.svc.Publish(ctx, hosted.Upload{Repo: repo, Key: key, Package: hosted.PackageOf(repo, key), Body: strings.NewReader("bytes of " + key),
		Length: int64(len("bytes of " + key)), Caller: ci, Kind: store.KindRaw}); err != nil {
		g.t.Fatal(err)
	}
	if daysOld == 0 {
		return
	}
	id := store.ID{Repo: "files", Upstream: store.HostedUpstream, Key: key}
	m, err := g.st.Stat(ctx, id)
	if err != nil {
		g.t.Fatal(err)
	}
	m.Record.PublishedAt = m.Record.PublishedAt.Add(-time.Duration(daysOld) * 24 * time.Hour)
	if err := g.st.PutMeta(ctx, id, m); err != nil {
		g.t.Fatal(err)
	}
	if err := g.ix.Upsert(index.RowFromMeta(m, m.Record.PublishedAt)); err != nil {
		g.t.Fatal(err)
	}
}

// publishPyPI stores a file of a version of a project of the hosted pypi
// repo "libs", as the pypi format writes it: the key files/<project>/<file>,
// the project its package, the normalised version its version.
func (g *rig) publishPyPI(project, file, version string) {
	g.t.Helper()
	repo := g.ops.Config.Repo("libs")
	key := "files/" + project + "/" + file
	if _, err := g.svc.Publish(ctx, hosted.Upload{Repo: repo, Key: key, Package: hosted.PackageOf(repo, key), Name: project, Version: version,
		Body: strings.NewReader("bytes of " + file), Length: int64(len("bytes of " + file)), Caller: ci, Kind: store.KindFile}); err != nil {
		g.t.Fatal(err)
	}
}

// state is the record's state of a file of libs, and its reason.
func (g *rig) state(key string) (string, string) {
	g.t.Helper()
	m, err := g.st.Stat(ctx, store.ID{Repo: "libs", Upstream: store.HostedUpstream, Key: key})
	if err != nil {
		g.t.Fatal(err)
	}
	return m.Record.State, m.Record.StateReason
}

func (g *rig) post(path string, body, out any) error {
	g.t.Helper()
	return g.client.Do(ctx, http.MethodPost, path, nil, body, out)
}

func status(err error) int {
	var e *admin.Error
	if errors.As(err, &e) {
		return e.Status
	}
	return 0
}

// The socket's endpoints, as root: a plan, a hold that the plan shows, a
// release, a run that deletes what the plan listed, a tombstone removed, a
// reconcile pass, and accept-missing; each refusal with its status.
func TestSocketEndpoints(t *testing.T) {
	g := newRig(t)
	g.publish("ci/old", 30)
	g.publish("ci/held", 30)
	g.publish("ci/new", 0)

	if err := g.post(PathHold, HoldRequest{Repo: "files", Unit: "ci/held", Reason: "bisecting"}, nil); err != nil {
		t.Fatal(err)
	}
	var p hosted.RetentionPlan
	if err := g.post(PathRetentionPlan, RepoRequest{Repo: "files"}, &p); err != nil {
		t.Fatal(err)
	}
	reasons := map[string]string{}
	for _, d := range p.Units {
		reasons[d.Name] = d.Reason
	}
	if p.Deletes != 1 || reasons["ci/held"] != "kept: hold: bisecting" || !strings.HasPrefix(reasons["ci/old"], "delete: rule 1, 30 days old") {
		t.Fatalf("plan %+v", p)
	}
	var rep hosted.RetentionReport
	if err := g.post(PathRetentionRun, RepoRequest{Repo: "files"}, &rep); err != nil || rep.Deleted != 1 {
		t.Fatalf("run %+v %v", rep, err)
	}
	if err := g.post(PathRelease, HoldRequest{Repo: "files", Unit: "ci/held"}, nil); err != nil {
		t.Fatal(err)
	}
	if err := g.post(PathRelease, HoldRequest{Repo: "files", Unit: "ci/held"}, nil); status(err) != http.StatusConflict {
		t.Errorf("release of a unit not held: %v", err)
	}
	if err := g.post(PathTombstoneRemove, TombstoneRequest{Repo: "files", Key: "ci/old"}, nil); err != nil {
		t.Fatal(err)
	}
	if gone, _ := g.svc.Tombstoned(ctx, "files", "ci/old"); gone {
		t.Error("the tombstone is still there")
	}
	var rr ReconcileResult
	if err := g.post(PathReconcile, ReconcileRequest{}, &rr); err != nil || rr.Reconcile == nil || g.w.reconciles != 1 {
		t.Fatalf("reconcile %+v %v", rr, err)
	}
	rr = ReconcileResult{}
	if err := g.post(PathReconcile, ReconcileRequest{AcceptMissing: "files"}, &rr); err != nil || rr.Accepted == nil || rr.Accepted.Objects != 0 {
		t.Fatalf("accept-missing %+v %v", rr, err)
	}

	for _, c := range []struct {
		path string
		body any
		want int
	}{
		{PathRetentionPlan, RepoRequest{Repo: "pypi"}, http.StatusBadRequest},
		{PathRetentionPlan, RepoRequest{Repo: "nothing"}, http.StatusBadRequest},
		{PathHold, HoldRequest{Repo: "files", Unit: "ci/new"}, http.StatusBadRequest},
		{PathHold, HoldRequest{Repo: "files", Unit: "nothing", Reason: "x"}, http.StatusNotFound},
		{PathTombstoneRemove, TombstoneRequest{Repo: "files", Key: "never"}, http.StatusNotFound},
		{PathReconcile, ReconcileRequest{AcceptMissing: "pypi"}, http.StatusBadRequest},
	} {
		if err := g.post(c.path, c.body, nil); status(err) != c.want {
			t.Errorf("%s %+v: %v, want %d", c.path, c.body, err, c.want)
		}
	}
	// A GET is not a POST.
	if err := g.client.Do(ctx, http.MethodGet, PathRetentionPlan, nil, nil, nil); status(err) != http.StatusMethodNotAllowed {
		t.Errorf("GET: %v", err)
	}
}

// Every operation needs the admin right; a refused change is audited, and
// nothing is changed.
func TestOpsNeedTheAdminRight(t *testing.T) {
	g := newRig(t)
	g.publish("ci/a", 30)
	alice := authz.Caller{Principal: auth.Principal{Name: "alice", Kind: auth.KindUser}, Via: audit.ViaUI}
	checks := map[string]error{}
	_, checks["plan"] = g.ops.Plan(ctx, alice, "files")
	_, checks["run"] = g.ops.Run(ctx, alice, "files", false)
	checks["hold"] = g.ops.Hold(ctx, alice, "files", "ci/a", "x")
	checks["release"] = g.ops.Release(ctx, alice, "files", "ci/a")
	checks["tombstone"] = g.ops.RemoveTombstone(ctx, alice, "files", "ci/a")
	g.publishPyPI("demo", "demo-1.0.tar.gz", "1.0")
	_, checks["yank"] = g.ops.Yank(ctx, alice, "libs", "demo", "1.0", "x")
	_, checks["unyank"] = g.ops.Unyank(ctx, alice, "libs", "demo", "1.0")
	_, checks["delete"] = g.ops.DeleteRelease(ctx, alice, "libs", "demo", "1.0")
	_, checks["reconcile"] = g.ops.Reconcile(ctx, alice)
	_, checks["accept"] = g.ops.AcceptMissing(ctx, alice, "files")
	for op, err := range checks {
		if Status(err) != http.StatusForbidden {
			t.Errorf("%s: %v", op, err)
		}
	}
	if g.w.reconciles != 0 {
		t.Error("a refused reconcile ran")
	}
	if _, err := g.st.Stat(ctx, store.ID{Repo: "files", Upstream: store.HostedUpstream, Key: "ci/a"}); err != nil {
		t.Errorf("a refused run deleted: %v", err)
	}
	// A refused release delete leaves the release (Plan Q final review M6).
	if _, err := g.st.Stat(ctx, store.ID{Repo: "libs", Upstream: store.HostedUpstream, Key: "files/demo/demo-1.0.tar.gz"}); err != nil {
		t.Errorf("a refused release delete deleted: %v", err)
	}
	var refused []string
	records, _, err := audit.ReadDir(ctx, filepath.Join(g.data, "audit"), audit.Query{})
	if err != nil {
		t.Fatal(err)
	}
	slices.Reverse(records)
	for _, r := range records {
		if r.Actor == "alice" {
			refused = append(refused, r.Action+" "+r.Result)
		}
	}
	if st, _ := g.state("files/demo/demo-1.0.tar.gz"); st != "" {
		t.Errorf("a refused yank yanked: %q", st)
	}
	want := "retention.pass refused|hold refused|release refused|tombstone.remove refused|yank refused|unyank refused|delete refused|reconcile.accept_missing refused"
	if strings.Join(refused, "|") != want {
		t.Errorf("audit %q, want %q", strings.Join(refused, "|"), want)
	}
}

// A reconcile asked for while one runs is a conflict (review M5), and a
// retention pass of a read-only repo a request to correct (review I6).
func TestStatusOfTheRefusedPasses(t *testing.T) {
	if got := Status(fmt.Errorf("x: %w", workers.ErrReconcileRunning)); got != http.StatusConflict {
		t.Errorf("a reconcile already running: %d", got)
	}
	if got := Status(fmt.Errorf("x: %w", hosted.ErrInvalid)); got != http.StatusBadRequest {
		t.Errorf("an invalid request: %d", got)
	}
	// A hold or a release of a unit whose sidecar cannot be read (Plan P
	// re-review N4).
	if got := Status(&hosted.UnreadableError{Key: "d/f"}); got != http.StatusConflict {
		t.Errorf("an unreadable sidecar: %d", got)
	}
}

// A yank and an unyank through the socket, as root: the project and the
// version as a person types them are normalised to the unit the plan lists,
// every file of the version is yanked with the reason, the answer names the
// unit, and a hold and a release take the same spelling; each refusal has
// its status (hosted spec §8.2, Plan Q rulings Q5, Q13).
func TestYankEndpoints(t *testing.T) {
	g := newRig(t)
	g.publishPyPI("demo-pkg", "demo_pkg-1.0-py3-none-any.whl", "1.0")
	g.publishPyPI("demo-pkg", "demo_pkg-1.0.tar.gz", "1.0")
	g.publishPyPI("demo-pkg", "demo_pkg-2.0.tar.gz", "2.0")

	// 1.0.0-0 is 1.0.0.post0, the release demo-pkg==1.0.post0, which was never
	// published.
	if err := g.post(PathYank, YankRequest{Repo: "libs", Project: "Demo_Pkg", Version: "1.0.0-0"}, nil); status(err) != http.StatusNotFound ||
		!strings.Contains(err.Error(), "demo-pkg==1.0.post0") {
		t.Fatalf("yank of a version not there: %v", err)
	}
	var res UnitResult
	if err := g.post(PathYank, YankRequest{Repo: "libs", Project: "Demo_Pkg", Version: "1.0", Reason: "CVE-2026-1234"}, &res); err != nil {
		t.Fatal(err)
	}
	if res != (UnitResult{Repo: "libs", Unit: "demo-pkg==1.0"}) {
		t.Errorf("answer %+v", res)
	}
	for _, f := range []string{"demo_pkg-1.0-py3-none-any.whl", "demo_pkg-1.0.tar.gz"} {
		if st, why := g.state("files/demo-pkg/" + f); st != store.StateYanked || why != "CVE-2026-1234" {
			t.Errorf("%s: %q %q", f, st, why)
		}
	}
	if st, _ := g.state("files/demo-pkg/demo_pkg-2.0.tar.gz"); st != "" {
		t.Error("2.0 was yanked too")
	}
	units, err := g.svc.Units(ctx, g.ops.Config.Repo("libs"))
	if err != nil || len(units) != 2 || units[0].State != store.StateYanked || units[1].State != "" {
		t.Fatalf("units %+v %v", units, err)
	}

	// A hold and a release name the unit as a person types it.
	if err := g.post(PathHold, HoldRequest{Repo: "libs", Unit: "DEMO.pkg==v2.0", Reason: "release candidate"}, nil); err != nil {
		t.Fatal(err)
	}
	if err := g.post(PathRelease, HoldRequest{Repo: "libs", Unit: "demo-pkg==2.0"}, nil); err != nil {
		t.Fatal(err)
	}

	res = UnitResult{}
	if err := g.post(PathUnyank, YankRequest{Repo: "libs", Project: "demo.pkg", Version: "1.0"}, &res); err != nil || res.Unit != "demo-pkg==1.0" {
		t.Fatalf("unyank %+v %v", res, err)
	}
	if st, why := g.state("files/demo-pkg/demo_pkg-1.0.tar.gz"); st != "" || why != "" {
		t.Errorf("after the unyank: %q %q", st, why)
	}

	for _, c := range []struct {
		path string
		body any
		want int
	}{
		{PathUnyank, YankRequest{Repo: "libs", Project: "demo-pkg", Version: "1.0"}, http.StatusConflict},
		{PathYank, YankRequest{Repo: "libs", Project: "demo-pkg", Version: "3.0"}, http.StatusNotFound},
		{PathYank, YankRequest{Repo: "libs", Project: "nothing", Version: "1.0"}, http.StatusNotFound},
		{PathYank, YankRequest{Repo: "libs", Project: "demo-pkg", Version: "not a version"}, http.StatusBadRequest},
		{PathYank, YankRequest{Repo: "libs", Project: "demo/pkg", Version: "1.0"}, http.StatusBadRequest},
		{PathYank, YankRequest{Repo: "libs", Project: "-demo", Version: "1.0"}, http.StatusBadRequest},
		{PathYank, YankRequest{Repo: "libs", Project: "", Version: "1.0"}, http.StatusBadRequest},
		{PathYank, YankRequest{Repo: "libs", Project: strings.Repeat("a", maxProject+1), Version: "1.0"}, http.StatusBadRequest},
		{PathYank, YankRequest{Repo: "libs", Project: "demo-pkg", Version: "2.0", Reason: "two\nlines"}, http.StatusBadRequest},
		{PathYank, YankRequest{Repo: "files", Project: "demo-pkg", Version: "1.0"}, http.StatusBadRequest},
		{PathYank, YankRequest{Repo: "pypi", Project: "demo-pkg", Version: "1.0"}, http.StatusBadRequest},
		{PathYank, YankRequest{Repo: "frozen", Project: "demo-pkg", Version: "1.0"}, http.StatusConflict},
		{PathUnyank, YankRequest{Repo: "frozen", Project: "demo-pkg", Version: "1.0"}, http.StatusConflict},
		{PathHold, HoldRequest{Repo: "libs", Unit: "demo-pkg", Reason: "x"}, http.StatusBadRequest},
		{PathHold, HoldRequest{Repo: "libs", Unit: "demo-pkg==x y", Reason: "x"}, http.StatusBadRequest},
		{PathRelease, HoldRequest{Repo: "libs", Unit: "demo-pkg==2.0"}, http.StatusConflict},
	} {
		if err := g.post(c.path, c.body, nil); status(err) != c.want {
			t.Errorf("%s %+v: %v, want %d", c.path, c.body, err, c.want)
		}
	}
	if st, _ := g.state("files/demo-pkg/demo_pkg-2.0.tar.gz"); st != "" {
		t.Error("a refused yank yanked")
	}

	// Each change is audited as root, under the unit's normalised name; the
	// read_only repo's refusals are audited too.
	records, _, err := audit.ReadDir(ctx, filepath.Join(g.data, "audit"), audit.Query{})
	if err != nil {
		t.Fatal(err)
	}
	slices.Reverse(records)
	var got []string
	for _, r := range records {
		if r.Action == audit.ActionYank || r.Action == audit.ActionUnyank {
			got = append(got, r.Action+" "+r.Target+" "+r.Result)
		}
	}
	want := "yank repo:libs ok|unyank repo:libs ok|yank repo:frozen refused|unyank repo:frozen refused"
	if strings.Join(got, "|") != want {
		t.Errorf("audit %q, want %q", strings.Join(got, "|"), want)
	}
}

// The statuses of a yank's refusals: an unyank of a version not yanked and a
// yank of a read_only repo are conflicts with the repo's state.
func TestStatusOfTheYankRefusals(t *testing.T) {
	for err, want := range map[error]int{
		fmt.Errorf("x: %w", hosted.ErrNotYanked): http.StatusConflict,
		hosted.ErrReadOnly:                       http.StatusConflict,
		fmt.Errorf("x: %w", hosted.ErrNotFound):  http.StatusNotFound,
		fmt.Errorf("x: %w", hosted.ErrInvalid):   http.StatusBadRequest,
		fmt.Errorf("x: %w", hosted.ErrUnaudited): http.StatusServiceUnavailable,
		// A release too large for a unit operation, and one whose package
		// changed twice while its lock was taken (Plan Q review M3).
		fmt.Errorf("x: %w", hosted.ErrTooManyFiles): http.StatusInsufficientStorage,
		fmt.Errorf("x: %w", hosted.ErrChanged):      http.StatusConflict,
		fmt.Errorf("x: %w", hosted.ErrInternal):     http.StatusInternalServerError,
	} {
		if got := Status(err); got != want {
			t.Errorf("%v: %d, want %d", err, got, want)
		}
	}
}

// A release is deleted whole through the socket, as root (Plan Q ruling
// Q33): the project and the version as a person types them name the
// release, every file of it goes, each audited as a delete, and the answer
// says how many; a held release is 409, a read_only repo's 409, a raw repo
// 400, a release not there 404.
func TestPyPIDeleteEndpoint(t *testing.T) {
	g := newRig(t)
	g.publishPyPI("demo-pkg", "demo_pkg-1.0.tar.gz", "1.0")
	g.publishPyPI("demo-pkg", "demo_pkg-1.0.0-py3-none-any.whl", "1.0.0")
	g.publishPyPI("demo-pkg", "demo_pkg-2.0.tar.gz", "2.0")
	if err := g.post(PathHold, HoldRequest{Repo: "libs", Unit: "demo-pkg==2.0", Reason: "legal"}, nil); err != nil {
		t.Fatal(err)
	}
	var res DeleteResult
	if err := g.post(PathPyPIDelete, DeleteRequest{Repo: "libs", Project: "Demo_Pkg", Version: "v1.0"}, &res); err != nil {
		t.Fatal(err)
	}
	if res != (DeleteResult{Repo: "libs", Unit: "demo-pkg==1.0", Files: 2}) {
		t.Errorf("answer %+v", res)
	}
	for _, f := range []string{"demo_pkg-1.0.tar.gz", "demo_pkg-1.0.0-py3-none-any.whl"} {
		if _, err := g.st.Stat(ctx, store.ID{Repo: "libs", Upstream: store.HostedUpstream, Key: "files/demo-pkg/" + f}); err == nil {
			t.Errorf("%s is still there", f)
		}
	}
	for _, c := range []struct {
		body DeleteRequest
		want int
	}{
		{DeleteRequest{Repo: "libs", Project: "demo-pkg", Version: "2.0"}, http.StatusConflict},
		{DeleteRequest{Repo: "libs", Project: "demo-pkg", Version: "1.0"}, http.StatusNotFound},
		{DeleteRequest{Repo: "libs", Project: "demo-pkg", Version: "not a version"}, http.StatusBadRequest},
		{DeleteRequest{Repo: "files", Project: "demo-pkg", Version: "1.0"}, http.StatusBadRequest},
		{DeleteRequest{Repo: "frozen", Project: "demo-pkg", Version: "1.0"}, http.StatusConflict},
	} {
		if err := g.post(PathPyPIDelete, c.body, nil); status(err) != c.want {
			t.Errorf("%+v: %v, want %d", c.body, err, c.want)
		}
	}
	records, _, err := audit.ReadDir(ctx, filepath.Join(g.data, "audit"), audit.Query{})
	if err != nil {
		t.Fatal(err)
	}
	slices.Reverse(records)
	var got []string
	for _, r := range records {
		if r.Action == audit.ActionDelete {
			got = append(got, r.Target+" "+r.Result)
		}
	}
	want := "repo:libs ok|repo:libs ok|repo:libs refused|repo:frozen refused"
	if strings.Join(got, "|") != want {
		t.Errorf("audit %q, want %q", strings.Join(got, "|"), want)
	}
}

// recordFailingStore fails the PutRecord calls after the first ok ones.
type recordFailingStore struct {
	*store.FS
	mu sync.Mutex
	ok int
}

func (s *recordFailingStore) PutRecord(ctx context.Context, key string, doc []byte) error {
	s.mu.Lock()
	if s.ok == 0 {
		s.mu.Unlock()
		return errors.New("store: disk I/O error")
	}
	s.ok--
	s.mu.Unlock()
	return s.FS.PutRecord(ctx, key, doc)
}

// A release delete that fails after some of its files went says how many
// went, in the answer's error, which `kissmirror pypi delete` prints as it
// is (Plan Q final review M7): the operator knows the release is partly
// deleted, and that running the delete again finishes it.
func TestAPartialReleaseDeleteSaysWhatWent(t *testing.T) {
	g := newRig(t)
	g.publishPyPI("demo", "demo-1.0.tar.gz", "1.0")
	g.publishPyPI("demo", "demo-1.0-py3-none-any.whl", "1.0")
	eng, err := cache.New(cache.Options{Config: g.ops.Config, Store: g.st, Index: g.ix, Registry: metrics.NewRegistry(),
		Tallies: metrics.NewTallies(), Events: metrics.NewEvents()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(eng.Close)
	fs := &recordFailingStore{FS: g.st, ok: 1}
	svc, err := hosted.New(hosted.Deps{Config: g.ops.Config, Store: fs, Index: g.ix, Engine: eng, Audit: g.az})
	if err != nil {
		t.Fatal(err)
	}
	ops := &Ops{Authz: g.az, Hosted: svc, Workers: g.w, Config: g.ops.Config}
	root := authz.Caller{Principal: auth.Root, Via: audit.ViaCLI, IP: "127.0.0.1"}
	h := Handler(ops, g.ops.Config)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeHTTP(w, r.WithContext(authz.WithCaller(r.Context(), root)))
	}))
	t.Cleanup(srv.Close)
	client := &admin.Client{Base: srv.URL}
	var res DeleteResult
	err = client.Do(ctx, http.MethodPost, PathPyPIDelete, nil, DeleteRequest{Repo: "libs", Project: "demo", Version: "1.0"}, &res)
	if err == nil || !strings.Contains(err.Error(), "1 of the release's files was deleted before it stopped") {
		t.Fatalf("a partial delete: %v", err)
	}
	// Run again, it finishes.
	fs.mu.Lock()
	fs.ok = 10
	fs.mu.Unlock()
	if err := client.Do(ctx, http.MethodPost, PathPyPIDelete, nil, DeleteRequest{Repo: "libs", Project: "demo", Version: "1.0"}, &res); err != nil || res.Files != 1 {
		t.Fatalf("the second run: %+v, %v", res, err)
	}
}
