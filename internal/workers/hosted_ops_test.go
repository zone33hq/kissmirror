package workers

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/audit"
	"github.com/zone33hq/kissmirror/internal/auth"
	"github.com/zone33hq/kissmirror/internal/authz"
	"github.com/zone33hq/kissmirror/internal/cache"
	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/hosted"
	"github.com/zone33hq/kissmirror/internal/index"
	"github.com/zone33hq/kissmirror/internal/store"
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
	svc, _ := g.withHosted()
	g.deps.Hosted = danglingStub{Hosted: svc, repo: "releases", pointers: []index.Pointer{{Repo: "releases", Kind: store.RecordTags, Scope: "app", Name: "v1", Target: "sha256:gone"}}}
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
// pointers; everything else is the real service's.
type danglingStub struct {
	Hosted
	repo     string
	pointers []index.Pointer
}

func (d danglingStub) Run(context.Context, authz.Caller, *config.Repo, bool) (hosted.RetentionReport, error) {
	return hosted.RetentionReport{}, nil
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

// lockedBuffer is a log sink the workers' goroutines can share.
type lockedBuffer struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// captureLogs gives the workers a logger, before they start, and returns
// what they have logged so far.
func (g *rig) captureLogs() func() string {
	b := &lockedBuffer{}
	g.deps.Logger = slog.New(slog.NewTextHandler(b, nil))
	return b.String
}

// putTombstone writes the tombstone of a hosted key, as a delete does
// before it removes anything.
func (g *rig) putTombstone(id store.ID, sha string, at time.Time) {
	g.t.Helper()
	tb := store.Tombstone{Repo: id.Repo, Key: id.Key, DeletedAt: at, DeletedBy: store.Publisher{Actor: "ci-bot"}, SHA256: sha, Reason: store.TombstoneDelete}
	doc, err := tb.Encode()
	if err != nil {
		g.t.Fatal(err)
	}
	if err := g.fs.PutRecord(ctx, tb.RecordKey(), doc); err != nil {
		g.t.Fatal(err)
	}
}

// dropSidecar removes the sidecar of a hosted object and ages its bytes
// past the grace period, leaving the bytes and the row.
func (g *rig) dropSidecar(id store.ID) (object string) {
	g.t.Helper()
	object, sidecar := g.paths(id)
	if err := os.Remove(sidecar); err != nil {
		g.t.Fatal(err)
	}
	old := time.Now().Add(-2 * store.OrphanGrace)
	if err := os.Chtimes(object, old, old); err != nil {
		g.t.Fatal(err)
	}
	return object
}

// A published hosted object whose sidecar is gone while its bytes and its
// row are there is an original, not an unanswered upload (Plan P Task 9
// review I1, hosted spec §14): with no tombstone, a tombstone of other
// bytes, or a tombstone older than its publish, reconcile keeps the bytes
// and the row, counts it as hosted_no_sidecar, not as missing, in one event
// for the repo, and logs the key with what repairs it. An object without a
// sidecar and without a row, an upload never answered, still goes.
func TestReconcileKeepsAPublishedHostedObjectThatLostItsSidecar(t *testing.T) {
	g := newHostedRig(t)
	noTombstone := g.putHosted("releases", "a/no-tombstone.tgz", 10)
	otherBytes := g.putHosted("releases", "a/other-bytes.tgz", 10)
	stale := g.putHosted("releases", "a/stale-tombstone.tgz", 10)
	g.index(base)
	row, _ := g.row(otherBytes)
	g.putTombstone(otherBytes, strings.Repeat("0", 64), base)
	row, _ = g.row(stale)
	g.putTombstone(stale, row.SHA256, base.Add(-time.Hour))
	kept := []store.ID{noTombstone, otherBytes, stale}
	objects := map[store.ID]string{}
	for _, id := range kept {
		objects[id] = g.dropSidecar(id)
	}
	unanswered := g.stray("objects", "releases/_hosted/unanswered.tgz", "bytes", 2*store.OrphanGrace)
	g.withHosted()
	logs := g.captureLogs()
	w := g.start()

	rep, err := w.RunReconcile(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if rep.HostedNoSidecar != 3 || rep.Missing != 0 || rep.FinishedDeletes != 0 || rep.Orphans != 1 || rep.Errors != 0 {
		t.Fatalf("report %+v", rep)
	}
	for _, id := range kept {
		if !exists(objects[id]) {
			t.Errorf("%s: the bytes of a published original went", id.Key)
		}
		if _, ok := g.row(id); !ok {
			t.Errorf("%s lost its row", id.Key)
		}
	}
	if exists(unanswered) {
		t.Error("an unanswered upload, no sidecar and no row, is still there")
	}
	if v := g.metric(`kissmirror_hosted_missing_objects{repo="releases"}`); v != "0" {
		t.Errorf("kissmirror_hosted_missing_objects = %q: nothing is missing", v)
	}
	n := 0
	for _, e := range g.events.Recent() {
		if e.Repo != "releases" {
			continue
		}
		n++
		// The gauge reads 0 for them: the event does not point at it (Plan
		// P final review F3).
		want := "releases: 3 published hosted objects have lost their sidecar, kept and not served; the log names their keys, restore their sidecars from a backup, then run kissmirror index restamp if the copy lost its times"
		if e.Message != want || e.Level != "warn" {
			t.Errorf("event %+v", e)
		}
	}
	if n != 1 {
		t.Errorf("%d events for the repo, want one per pass", n)
	}
	for _, id := range kept {
		if !strings.Contains(logs(), id.Key) {
			t.Errorf("no log line names %s", id.Key)
		}
	}
	if !strings.Contains(logs(), "restore its sidecar from a backup, then run kissmirror index restamp") {
		t.Error("the log does not say what repairs a hosted object that lost its sidecar")
	}

	// A second pass keeps them again.
	rep, err = w.RunReconcile(ctx)
	if err != nil || rep.HostedNoSidecar != 3 || rep.Orphans != 0 {
		t.Fatalf("second pass %+v %v", rep, err)
	}
	for _, id := range kept {
		if !exists(objects[id]) {
			t.Errorf("%s: the second pass removed the bytes", id.Key)
		}
	}
}

// A delete that removed the sidecar and stopped there, its bytes and its
// row left behind its tombstone, is finished by reconcile when the tombstone
// names the row's sha256 and is no older than the publish (Plan P Task 9
// review I1): the bytes and the row go, the tombstone stays, and it is
// neither a loss nor a kept object. Phase 2 does not report its present
// bytes as gone.
func TestReconcileFinishesADeleteCutShortAfterItsSidecar(t *testing.T) {
	g := newHostedRig(t)
	id := g.putHosted("releases", "a/deleted.tgz", 10)
	g.index(base)
	row, _ := g.row(id)
	g.putTombstone(id, row.SHA256, base)
	object := g.dropSidecar(id)
	g.withHosted()
	logs := g.captureLogs()
	w := g.start()

	rep, err := w.RunReconcile(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if rep.FinishedDeletes != 1 || rep.Missing != 0 || rep.HostedNoSidecar != 0 || rep.Errors != 0 {
		t.Fatalf("report %+v", rep)
	}
	if exists(object) {
		t.Error("the bytes of a deleted object are still there")
	}
	if _, ok := g.row(id); ok {
		t.Error("the row of a deleted object is still there")
	}
	if _, err := g.fs.GetRecord(ctx, store.TombstoneKey(id.Repo, id.Key)); err != nil {
		t.Errorf("the tombstone went: %v", err)
	}
	if strings.Contains(logs(), "its bytes are gone") {
		t.Error("present bytes were reported as gone")
	}
	for _, e := range g.events.Recent() {
		if e.Repo == "releases" {
			t.Errorf("a finished delete raised %+v", e)
		}
	}
}

// An index that cannot give a row in phase 3 costs that one file: it is
// counted as an error and kept, and the walk goes on to the rest of the
// store (Plan P Task 9 review Minor 1), for a hosted sidecar without its
// object and for a hosted object without its sidecar alike.
func TestReconcileWalksOnWhenTheIndexCannotGiveAHostedRow(t *testing.T) {
	g := newHostedRig(t)
	lost := g.putHosted("releases", "a/lost.tgz", 10)
	sidecarless := g.putHosted("releases", "b/sidecarless.tgz", 10)
	g.index(base)
	lostObject, lostSidecar := g.paths(lost)
	if err := os.Remove(lostObject); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * store.OrphanGrace)
	if err := os.Chtimes(lostSidecar, old, old); err != nil {
		t.Fatal(err)
	}
	// Its row gone too, as after a rebuild: phase 3 asks the index for it.
	if err := g.ix.Delete(lost.Repo, lost.Upstream, lost.Key); err != nil {
		t.Fatal(err)
	}
	unanswered := g.stray("objects", "releases/_hosted/z/unanswered.tgz", "bytes", 2*store.OrphanGrace)
	// Phase 1 walks complete objects only: phase 3's lookup is the first.
	g.ix.setGetErr(lost.Key, errors.New("index: disk I/O error"))
	g.withHosted()
	w := g.start()

	rep, err := w.RunReconcile(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Errors != 1 || rep.Missing != 0 || rep.Orphans != 1 {
		t.Fatalf("report %+v", rep)
	}
	if !exists(lostSidecar) {
		t.Error("the sidecar went")
	}
	if exists(unanswered) {
		t.Error("the walk stopped: the unanswered upload after the failure is still there")
	}

	// The same for a hosted object without its sidecar: kept, counted.
	g.ix.setGetErr(sidecarless.Key, errors.New("index: disk I/O error"))
	object := g.dropSidecar(sidecarless)
	rep, err = w.RunReconcile(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Errors != 1 || rep.HostedNoSidecar != 0 {
		t.Fatalf("second pass %+v", rep)
	}
	if !exists(object) {
		t.Error("the bytes of a hosted object whose row could not be read went")
	}
}

// Reconcile removes an unanswered hosted upload through the hosted service,
// under the key's package lock (Plan P final review I2): while a publish of
// the key holds that lock, the pass waits, and the bytes stay; once it is
// free, the upload goes.
func TestReconcileRemovesAnUnansweredUploadUnderItsPackageLock(t *testing.T) {
	g := newHostedRig(t)
	g.index(base)
	unanswered := g.stray("objects", "releases/_hosted/a/unanswered.tgz", "bytes", 2*store.OrphanGrace)
	g.withHosted()
	w := g.start()

	unlock := g.eng.Engine.(*cache.Engine).PackageLock("releases", "a/unanswered.tgz")
	type result struct {
		rep ReconcileReport
		err error
	}
	done := make(chan result, 1)
	go func() {
		rep, err := w.RunReconcile(ctx)
		done <- result{rep, err}
	}()
	select {
	case r := <-done:
		unlock()
		t.Fatalf("reconcile did not wait for the package lock: %+v %v", r.rep, r.err)
	case <-time.After(200 * time.Millisecond):
	}
	if !exists(unanswered) {
		unlock()
		t.Fatal("the upload went while its package lock was held")
	}
	unlock()
	r := <-done
	if r.err != nil || r.rep.Orphans != 1 || r.rep.Errors != 0 {
		t.Fatalf("report %+v %v", r.rep, r.err)
	}
	if exists(unanswered) {
		t.Error("the unanswered upload is still there")
	}
}

// age sets a file's modification time to now less d.
func age(t *testing.T, path string, d time.Duration) {
	t.Helper()
	when := time.Now().Add(-d)
	if err := os.Chtimes(path, when, when); err != nil {
		t.Fatal(err)
	}
}

// After a rebuild, a published hosted object that lost its sidecar before
// the rebuild has no row either (a rebuild indexes described objects only),
// and it is not an unanswered upload for that (Plan P final review I1):
// bytes older than the index's build are kept and reported, unless their
// tombstone names their sha256 and is no older than them, which finishes
// the delete a crash cut short. Bytes newer than the build, with neither
// sidecar nor row, are an upload never answered, and go.
func TestReconcileKeepsAHostedObjectWithoutSidecarAfterARebuild(t *testing.T) {
	g := newHostedRig(t)
	published := g.putHosted("releases", "a/published.tgz", 10)
	deleted := g.putHosted("releases", "a/deleted.tgz", 10)
	republished := g.putHosted("releases", "a/republished.tgz", 10)
	g.index(base)
	shas := map[store.ID]string{}
	objects := map[store.ID]string{}
	for _, id := range []store.ID{published, deleted, republished} {
		row, _ := g.row(id)
		shas[id] = row.SHA256
		objects[id] = g.dropSidecar(id)
		age(t, objects[id], 5*store.OrphanGrace)
		// The index is lost and rebuilt: the row goes with it.
		if err := g.ix.Delete(id.Repo, id.Upstream, id.Key); err != nil {
			t.Fatal(err)
		}
	}
	// The delete of one was cut short after its sidecar; the tombstone of
	// the other is older than its bytes, the same bytes published again.
	g.putTombstone(deleted, shas[deleted], time.Now())
	g.putTombstone(republished, shas[republished], time.Now().Add(-6*store.OrphanGrace))
	young := g.stray("objects", "releases/_hosted/b/unanswered.tgz", "bytes", 2*store.OrphanGrace)
	// The rebuild of a fresh index, started now: everything above is older.
	if _, err := g.ix.Rebuild(ctx, g.fs, time.Now()); err != nil {
		t.Fatal(err)
	}
	g.withHosted()
	w := g.start()

	rep, err := w.RunReconcile(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if rep.HostedNoSidecar != 3 || rep.FinishedDeletes != 1 || rep.Orphans != 0 || rep.Missing != 0 || rep.Errors != 0 {
		t.Fatalf("report %+v", rep)
	}
	for _, id := range []store.ID{published, republished} {
		if !exists(objects[id]) {
			t.Errorf("%s: the bytes of a published original went after a rebuild", id.Key)
		}
	}
	if !exists(young) {
		t.Error("bytes older than the index's build went as an unanswered upload")
	}
	if exists(objects[deleted]) {
		t.Error("the bytes of a delete whose tombstone names them are still there")
	}
	if _, err := g.fs.GetRecord(ctx, store.TombstoneKey(deleted.Repo, deleted.Key)); err != nil {
		t.Errorf("the tombstone went: %v", err)
	}

	// An index built before the upload: the same file is an upload that
	// was never answered, and goes; the older originals stay.
	if _, err := g.ix.Rebuild(ctx, g.fs, time.Now().Add(-3*store.OrphanGrace)); err != nil {
		t.Fatal(err)
	}
	rep, err = w.RunReconcile(ctx)
	if err != nil || rep.Orphans != 1 || rep.HostedNoSidecar != 2 {
		t.Fatalf("second pass %+v %v", rep, err)
	}
	if exists(young) {
		t.Error("an upload newer than the index, with neither sidecar nor row, is still there")
	}
	for _, id := range []store.ID{published, republished} {
		if !exists(objects[id]) {
			t.Errorf("%s: the second pass removed the bytes", id.Key)
		}
	}
}
