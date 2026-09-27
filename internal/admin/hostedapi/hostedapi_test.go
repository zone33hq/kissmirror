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
	want := "retention.pass refused|hold refused|release refused|tombstone.remove refused|reconcile.accept_missing refused"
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
