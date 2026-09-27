package workers

import (
	"context"
	"errors"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/audit"
	"github.com/jonhicks/kissmirror/internal/auth"
	"github.com/jonhicks/kissmirror/internal/authz"
	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/hosted"
	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/store"
)

// hostedAudit records what the hosted service audits.
type hostedAudit struct {
	mu      sync.Mutex
	records []string
}

func (a *hostedAudit) Audit(_ context.Context, c authz.Caller, action, repo, key, result string, _ map[string]any) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.records = append(a.records, strings.Join([]string{c.Principal.Name, action, repo, key, result}, " "))
	return nil
}

func (a *hostedAudit) all() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.records...)
}

// withHosted gives the rig's workers the real hosted service, over the real
// store and index, before they start.
func (g *rig) withHosted() (*hosted.Service, *hostedAudit) {
	g.t.Helper()
	a := &hostedAudit{}
	svc, err := hosted.New(hosted.Deps{
		Config: g.cfg, Store: g.fs, Index: g.ix, Engine: g.eng.Engine.(*cache.Engine), Audit: a,
		Events: g.events, Metrics: g.reg, Now: g.clock.Now,
	})
	if err != nil {
		g.t.Fatal(err)
	}
	g.deps.Hosted = svc
	return svc, a
}

// putHostedAt commits a hosted object published daysOld days before base.
func (g *rig) putHostedAt(repo, key string, daysOld int) store.ID {
	g.t.Helper()
	g.clock.set(base.Add(-time.Duration(daysOld) * 24 * time.Hour))
	defer g.clock.set(base)
	return g.putHosted(repo, key, 10)
}

func keepDays(n int) []config.RetentionRule {
	return []config.RetentionRule{{Match: &config.Pattern{Source: ".*", RE: regexp.MustCompile(`^(?:.*)$`)}, KeepDays: n}}
}

// Retention runs in the nightly pass only, after the three rules, as the
// system: never in a pass for the disk or for max_size (Plan P ruling R17),
// nor in `admin cleanup`, which is cleanup only (review M4); its deletions
// leave tombstones and are in the report.
func TestRetentionRunsInTheNightlyPassOnly(t *testing.T) {
	g := newHostedRig(t)
	g.cfg.Repos[1].Retention = keepDays(10)
	old := g.putHostedAt("releases", "old.tgz", 30)
	young := g.putHostedAt("releases", "young.tgz", 2)
	g.index(base)
	_, a := g.withHosted()
	w := g.start()

	for _, reason := range []string{ReasonDisk, ReasonSize, ReasonAdmin} {
		rep, err := w.RunCleanup(ctx, reason)
		if err != nil || rep.Retention != nil || !g.has(old) {
			t.Fatalf("%s pass: %+v %v, old there %v", reason, rep, err, g.has(old))
		}
	}
	rep, err := w.RunCleanup(ctx, ReasonNightly)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Retention) != 1 || rep.Retention[0].Repo != "releases" || rep.Retention[0].Deleted != 1 || rep.Retention[0].Error != "" {
		t.Fatalf("report %+v", rep.Retention)
	}
	if rep.Deleted != 0 {
		t.Errorf("retention's deletions are not the cache's: %+v", rep)
	}
	if g.has(old) || !g.has(young) {
		t.Errorf("old there %v, young there %v", g.has(old), g.has(young))
	}
	if _, err := g.fs.GetRecord(ctx, store.TombstoneKey("releases", "old.tgz")); err != nil {
		t.Errorf("no tombstone: %v", err)
	}
	got := a.all()
	if len(got) != 2 || got[0] != "system retention.delete releases old.tgz ok" || got[1] != "system retention.pass releases  ok" {
		t.Errorf("audit %q", got)
	}
	if v := g.metric(`kissmirror_retention_deleted_units_total{repo="releases"}`); v != "1" {
		t.Errorf("kissmirror_retention_deleted_units_total = %q", v)
	}
}

// RunRetention runs one repo's pass now, as the caller, past the valve when
// confirmed; it refuses a repo that is not hosted and an index being built.
func TestRunRetention(t *testing.T) {
	g := newHostedRig(t)
	g.cfg.Repos[1].Retention = keepDays(10)
	for _, key := range []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j", "k"} {
		g.putHostedAt("releases", key, 30)
	}
	g.putHostedAt("releases", "young", 1)
	g.index(base)
	_, a := g.withHosted()
	w := g.start()
	alice := authz.Caller{Principal: auth.Principal{Name: "alice", Kind: auth.KindUser}, Via: audit.ViaCLI}

	if _, err := w.RunRetention(ctx, alice, "tools", false); !errors.Is(err, ErrNotHosted) {
		t.Errorf("proxy repo: %v", err)
	}
	if _, err := w.RunRetention(ctx, alice, "nothing", false); !errors.Is(err, ErrNotHosted) {
		t.Errorf("unknown repo: %v", err)
	}
	rep, err := w.RunRetention(ctx, alice, "releases", false)
	if err != nil || !rep.Stopped || rep.Would != 11 {
		t.Fatalf("11 of 12 stops at the valve: %+v %v", rep, err)
	}
	rep, err = w.RunRetention(ctx, alice, "releases", true)
	if err != nil || rep.Deleted != 11 || !rep.Confirmed {
		t.Fatalf("confirmed: %+v %v", rep, err)
	}
	if got := a.all(); got[0] != "alice retention.stopped releases  refused" || !strings.HasPrefix(got[1], "alice retention.delete releases a ok") {
		t.Errorf("audit %q", got[:2])
	}

	// A rig whose index was never built.
	g2 := newHostedRig(t)
	g2.cfg.Repos[1].Retention = keepDays(10)
	g2.withHosted()
	w2 := g2.start()
	if _, err := w2.RunRetention(ctx, alice, "releases", false); !errors.Is(err, ErrIndexNotReady) {
		t.Errorf("without the index: %v", err)
	}
}

// Reconcile, every phase, never removes a hosted object that has its sidecar
// (hosted spec §11): a healthy one stays with its row; one whose bytes are
// gone keeps its row and its sidecar and is counted once, whether its row or
// its sidecar said so, with one event per repo and the gauge; an unreadable
// hosted sidecar stays; only a hosted object without a sidecar, past the
// grace period, goes; a pointer whose target is gone is reported.
func TestReconcileNeverRemovesAHostedObjectWithItsSidecar(t *testing.T) {
	g := newHostedRig(t)
	healthy := g.putHosted("releases", "dir/healthy.tgz", 10)
	lostRow := g.putHosted("releases", "dir/lost-row.tgz", 10)
	lostSidecar := g.putHosted("releases", "lost-sidecar.tgz", 10)
	proxy := g.put("tools", "up", "gone.txt", 10)
	g.index(base)
	// The bytes of two hosted objects are lost, one of them with its row
	// too (as after a rebuild); a proxy object's too.
	for _, id := range []store.ID{lostRow, lostSidecar, proxy} {
		object, sidecar := g.paths(id)
		if err := os.Remove(object); err != nil {
			t.Fatal(err)
		}
		old := time.Now().Add(-2 * store.OrphanGrace)
		if err := os.Chtimes(sidecar, old, old); err != nil {
			t.Fatal(err)
		}
	}
	if err := g.ix.Delete("releases", store.HostedUpstream, "lost-sidecar.tgz"); err != nil {
		t.Fatal(err)
	}
	_, healthySidecar := g.paths(healthy)
	old := time.Now().Add(-2 * store.OrphanGrace)
	if err := os.Chtimes(healthySidecar, old, old); err != nil {
		t.Fatal(err)
	}
	unreadable := g.stray("meta", "releases/_hosted/broken.tgz.json", "{not json", 2*store.OrphanGrace)
	crashed := g.stray("objects", "releases/_hosted/crashed.tgz", "bytes", 2*store.OrphanGrace)
	young := g.stray("objects", "releases/_hosted/young.tgz", "bytes", time.Minute)
	g.deps.Hosted = danglingStub{repo: "releases", pointers: []index.Pointer{{Repo: "releases", Kind: store.RecordTags, Scope: "app", Name: "v1", Target: "sha256:gone"}}}
	w := g.start()

	rep, err := w.RunReconcile(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Missing != 2 || rep.MissingByRepo["releases"] != 2 || rep.HostedUnreadable != 1 || rep.Dangling != 1 {
		t.Fatalf("report %+v", rep)
	}
	if rep.Removed != 1 {
		t.Errorf("the proxy row whose object is gone: removed %d", rep.Removed)
	}
	if !g.has(healthy) {
		t.Error("the healthy hosted object went")
	}
	for _, id := range []store.ID{healthy, lostRow} {
		if _, ok := g.row(id); !ok {
			t.Errorf("%s lost its row", id.Key)
		}
	}
	for _, id := range []store.ID{healthy, lostRow, lostSidecar} {
		if _, sidecar := g.paths(id); !exists(sidecar) {
			t.Errorf("%s lost its sidecar", id.Key)
		}
	}
	if !exists(unreadable) {
		t.Error("the unreadable hosted sidecar went")
	}
	if exists(crashed) {
		t.Error("the hosted object without a sidecar, past the grace, is still there")
	}
	if !exists(young) {
		t.Error("a young hosted object without a sidecar went")
	}
	if v := g.metric(`kissmirror_hosted_missing_objects{repo="releases"}`); v != "2" {
		t.Errorf("kissmirror_hosted_missing_objects = %q", v)
	}
	n := 0
	for _, e := range g.events.Recent() {
		if e.Repo == "releases" {
			n++
			want := "releases: 2 hosted objects are missing from the store; 1 hosted sidecar cannot be read; 1 tag or dist-tag points to nothing; see the log and kissmirror_hosted_missing_objects"
			if !strings.HasPrefix(e.Message, want) || e.Level != "warn" {
				t.Errorf("event %+v", e)
			}
		}
	}
	if n != 1 {
		t.Errorf("%d events for the repo, want one per pass", n)
	}

	// A second pass counts the same loss again, and nothing more goes.
	rep, err = w.RunReconcile(ctx)
	if err != nil || rep.Missing != 2 || rep.Orphans != 0 {
		t.Fatalf("second pass %+v %v", rep, err)
	}
	// Once accepted (here: the sidecars removed), the gauge falls to zero.
	for _, id := range []store.ID{lostRow, lostSidecar} {
		if err := g.fs.Delete(ctx, id); err != nil {
			t.Fatal(err)
		}
		if err := g.ix.Delete(id.Repo, id.Upstream, id.Key); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := w.RunReconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if v := g.metric(`kissmirror_hosted_missing_objects{repo="releases"}`); v != "0" {
		t.Errorf("after the loss was accepted: %q", v)
	}
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// danglingStub is a hosted service whose one repo has the given dangling
// pointers.
type danglingStub struct {
	repo     string
	pointers []index.Pointer
}

func (d danglingStub) Run(context.Context, authz.Caller, *config.Repo, bool) (hosted.RetentionReport, error) {
	return hosted.RetentionReport{}, nil
}

func (d danglingStub) FinishDeleted(context.Context, store.ID, string, time.Time) (bool, error) {
	return false, nil
}

func (d danglingStub) DanglingPointers(_ context.Context, repo *config.Repo) ([]index.Pointer, error) {
	if repo.Name == d.repo {
		return d.pointers, nil
	}
	return nil, nil
}

// The early warning: free space within a tenth of the disk above min_free
// while hosted bytes exceed proxy bytes raises one event, for admins, listing
// the hosted repos by size; one more when it ends (Plan P ruling R22).
func TestDiskWarnsEarlyWhenHostedReposFillIt(t *testing.T) {
	g := newHostedRig(t)
	g.cfg.Repos = append(g.cfg.Repos, &config.Repo{Name: "small", Type: config.TypeHosted, Format: config.FormatRaw})
	g.putHosted("releases", "a.bin", 3000)
	g.putHosted("small", "b.bin", 1000)
	g.put("tools", "up", "c.txt", 500)
	g.index(base)
	w := g.start()

	// min_free is 5 % of 100000: 5000. Free 12000 is within the tenth.
	g.st.setUsage(store.Usage{FreeBytes: 12000, TotalBytes: 100000})
	for i := 0; i < 3; i++ {
		if _, err := w.CheckDisk(ctx); err != nil {
			t.Fatal(err)
		}
	}
	warned := 0
	for _, e := range g.events.Recent() {
		if strings.Contains(e.Message, "hosted repos hold most of the store") {
			warned++
			if !e.AdminOnly || !strings.Contains(e.Message, "(releases 2.9 KiB, small 1000 B)") {
				t.Errorf("event %+v", e)
			}
		}
	}
	if warned != 1 {
		t.Fatalf("%d warnings, want one per state change", warned)
	}
	// Hysteresis (review M10): out of the tenth but under a fifth above
	// min_free it stays, and so it does back and forth across the line;
	// above the fifth, it ends, once.
	for _, free := range []uint64{15500, 17000, 14000, 24000} {
		g.st.setUsage(store.Usage{FreeBytes: free, TotalBytes: 100000})
		w.CheckDisk(ctx)
	}
	if g.eventsAbout("has room again") != 0 || g.eventsAbout("hosted repos hold most of the store") != 1 {
		t.Fatalf("flapped inside the margin: %+v", g.events.Recent())
	}
	g.st.setUsage(store.Usage{FreeBytes: 25000, TotalBytes: 100000})
	w.CheckDisk(ctx)
	w.CheckDisk(ctx)
	if g.eventsAbout("has room again") != 1 {
		t.Fatalf("events %+v", g.events.Recent())
	}
	// The hosted repos falling under the cache but above half of it do not
	// end the warning; under half, they do.
	g.st.setUsage(store.Usage{FreeBytes: 12000, TotalBytes: 100000})
	w.CheckDisk(ctx)                      // the warning again: 2
	g.put("tools", "up", "mid.txt", 4000) // cache 4500, hosted 4000
	g.index(base)
	w.CheckDisk(ctx)
	if g.eventsAbout("has room again") != 1 {
		t.Fatal("cleared with the hosted repos above half the cache")
	}
	g.put("tools", "up", "big.txt", 10000) // cache 14500, hosted 4000
	g.index(base)
	w.CheckDisk(ctx)
	if g.eventsAbout("has room again") != 2 {
		t.Fatalf("not cleared with the hosted repos under half the cache: %+v", g.events.Recent())
	}
	// A disk as full whose store is mostly cache raises nothing: cleanup
	// frees that.
	w.CheckDisk(ctx)
	if g.eventsAbout("hosted repos hold most of the store") != 2 {
		t.Error("a cache-heavy store raised the warning")
	}
}

// A hosted object restored by a backup that lost its stamp is neither lost
// nor an orphan: reconcile keeps the pair and its row, and counts it as
// undescribed, for `index restamp` (hosted spec §11).
func TestReconcileKeepsAHostedObjectThatLostItsStamp(t *testing.T) {
	g := newHostedRig(t)
	id := g.putHosted("releases", "restored.tgz", 10)
	g.index(base)
	object, sidecar := g.paths(id)
	old := time.Now().Add(-2 * store.OrphanGrace)
	for _, path := range []string{object, sidecar} {
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
	w := g.start()
	rep, err := w.RunReconcile(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Missing != 0 || rep.Orphans != 0 || rep.Undescribed != 1 {
		t.Fatalf("report %+v", rep)
	}
	if !exists(object) || !exists(sidecar) {
		t.Fatal("reconcile removed a restored hosted object")
	}
	if _, ok := g.row(id); !ok {
		t.Fatal("reconcile removed a restored hosted object's row")
	}
}

// read_only freezes a hosted repo, retention included (review I6): the
// nightly pass skips it with a note in its report and no audit record, and a
// pass asked for by hand is refused, ErrInvalid.
func TestRetentionSkipsAReadOnlyRepo(t *testing.T) {
	g := newHostedRig(t)
	g.cfg.Repos[1].Retention = keepDays(10)
	g.cfg.Repos[1].ReadOnly = true
	old := g.putHostedAt("releases", "old.tgz", 30)
	g.index(base)
	_, a := g.withHosted()
	w := g.start()
	rep, err := w.RunCleanup(ctx, ReasonNightly)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Retention) != 1 || rep.Retention[0].Repo != "releases" || rep.Retention[0].Note != NoteReadOnly || rep.Retention[0].Deleted != 0 {
		t.Fatalf("report %+v", rep.Retention)
	}
	if !g.has(old) {
		t.Error("retention deleted from a read-only repo")
	}
	if got := a.all(); len(got) != 0 {
		t.Errorf("audit %q", got)
	}
	alice := authz.Caller{Principal: auth.Principal{Name: "alice", Kind: auth.KindUser}, Via: audit.ViaCLI}
	_, err = w.RunRetention(ctx, alice, "releases", true)
	if !errors.Is(err, hosted.ErrFrozen) || !errors.Is(err, hosted.ErrInvalid) ||
		err.Error() != "hosted: repo releases is read-only: retention is frozen" {
		t.Errorf("a pass by hand: %v", err)
	}
	if !g.has(old) {
		t.Error("retention run deleted from a read-only repo")
	}
}

// Reconcile is tombstone-aware (review M2): a hosted key whose bytes are
// gone and whose tombstone names the same sha256 was deleted, the delete cut
// short by a crash (its sidecar left, or only its row): what is left goes,
// logged, and it is no data loss. A tombstone of other bytes is no excuse:
// that loss is reported and kept.
func TestReconcileFinishesADeleteACrashCutShort(t *testing.T) {
	g := newHostedRig(t)
	withSidecar := g.putHosted("releases", "a/with-sidecar.tgz", 10)
	rowOnly := g.putHosted("releases", "a/row-only.tgz", 10)
	otherBytes := g.putHosted("releases", "a/other-bytes.tgz", 10)
	g.index(base)
	tombstone := func(id store.ID, sha string) {
		t.Helper()
		tb := store.Tombstone{Repo: id.Repo, Key: id.Key, DeletedAt: base, DeletedBy: store.Publisher{Actor: "ci-bot"}, SHA256: sha, Reason: store.TombstoneDelete}
		doc, err := tb.Encode()
		if err != nil {
			t.Fatal(err)
		}
		if err := g.fs.PutRecord(ctx, tb.RecordKey(), doc); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []store.ID{withSidecar, rowOnly, otherBytes} {
		row, _ := g.row(id)
		sha := row.SHA256
		if id == otherBytes {
			sha = strings.Repeat("0", 64)
		}
		tombstone(id, sha)
		object, sidecar := g.paths(id)
		if err := os.Remove(object); err != nil {
			t.Fatal(err)
		}
		old := time.Now().Add(-2 * store.OrphanGrace)
		os.Chtimes(sidecar, old, old)
		if id == rowOnly {
			if err := os.Remove(sidecar); err != nil {
				t.Fatal(err)
			}
		}
	}
	// withSidecar has lost its row too, as after a rebuild: phase 3 finds it.
	if err := g.ix.Delete(withSidecar.Repo, withSidecar.Upstream, withSidecar.Key); err != nil {
		t.Fatal(err)
	}
	g.withHosted()
	w := g.start()
	rep, err := w.RunReconcile(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Missing != 1 || rep.MissingByRepo["releases"] != 1 || rep.FinishedDeletes != 2 {
		t.Fatalf("report %+v", rep)
	}
	for _, id := range []store.ID{withSidecar, rowOnly} {
		if _, ok := g.row(id); ok {
			t.Errorf("%s kept its row", id.Key)
		}
		if _, sidecar := g.paths(id); exists(sidecar) {
			t.Errorf("%s kept its sidecar", id.Key)
		}
		if _, err := g.fs.GetRecord(ctx, store.TombstoneKey(id.Repo, id.Key)); err != nil {
			t.Errorf("%s lost its tombstone: %v", id.Key, err)
		}
	}
	if _, sidecar := g.paths(otherBytes); !exists(sidecar) {
		t.Error("the evidence of a real loss went")
	}
	if v := g.metric(`kissmirror_hosted_missing_objects{repo="releases"}`); v != "1" {
		t.Errorf("kissmirror_hosted_missing_objects = %q", v)
	}
}

// A hosted object whose sidecar can no longer be read, while its bytes and
// its row are still there, is reported once, as an unreadable sidecar by the
// walk of phase 3: phase 2 does not also count it missing, and nothing of it
// is removed (hosted spec §11, Plan P fix round 2).
func TestReconcileCountsAnUnreadableSidecarOnce(t *testing.T) {
	g := newHostedRig(t)
	id := g.putHosted("releases", "dir/garbled.tgz", 10)
	g.index(base)
	object, sidecar := g.paths(id)
	if err := os.WriteFile(sidecar, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * store.OrphanGrace)
	if err := os.Chtimes(sidecar, old, old); err != nil {
		t.Fatal(err)
	}
	w := g.start()

	rep, err := w.RunReconcile(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Missing != 0 || rep.HostedUnreadable != 1 {
		t.Errorf("report %+v, want no missing object and one unreadable sidecar", rep)
	}
	if !exists(object) || !exists(sidecar) {
		t.Error("reconcile removed the bytes or the sidecar of an unreadable hosted object")
	}
	if _, ok := g.row(id); !ok {
		t.Error("the row of an unreadable hosted object went")
	}
}
