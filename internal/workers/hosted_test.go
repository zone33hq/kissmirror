package workers

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/store"
)

// newHostedRig is newRig with a hosted raw repo, "releases", beside the proxy
// repo "tools". Its unused_days is set on purpose: configuration never gives
// a hosted repo one, and rule 1 must skip the repo even when it has one.
func newHostedRig(t *testing.T) *rig {
	t.Helper()
	g := newRig(t)
	g.cfg.Repos = append(g.cfg.Repos, &config.Repo{
		Name: "releases", Type: config.TypeHosted, Format: config.FormatRaw, UnusedDays: 1,
		MaxUpload: 1 << 30, RetentionMaxFraction: 0.5,
	})
	return g
}

// putHosted commits a hosted object with its record, as a publish does.
func (g *rig) putHosted(repo, key string, size int) store.ID {
	g.t.Helper()
	id := store.ID{Repo: repo, Upstream: store.HostedUpstream, Key: key}
	body := strings.Repeat(key+"-", size/(len(key)+1)+1)[:size]
	tmp, err := g.fs.TempFile()
	if err != nil {
		g.t.Fatal(err)
	}
	if _, err := tmp.WriteString(body); err != nil {
		g.t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(body))
	m := &store.Meta{
		Kind: store.KindRaw, Size: int64(size), SHA256: hex.EncodeToString(sum[:]), ContentType: "application/octet-stream",
		FetchedAt: g.clock.Now(),
		Record:    &store.Record{PublishedAt: g.clock.Now(), PublishedBy: store.Publisher{Actor: "ci-bot"}},
	}
	if err := g.fs.Commit(ctx, id, tmp, m); err != nil {
		g.t.Fatal(err)
	}
	return id
}

// Rule 1 skips a hosted repo whatever its unused_days, and never takes the
// hosted objects a proxy repo of the same name still holds, while it deletes
// the proxy objects nobody read (hosted spec §6.2).
func TestCleanupRule1NeverEvictsAHostedObject(t *testing.T) {
	g := newHostedRig(t)
	proxyOld := g.put("tools", "up", "old.txt", 100)
	published := g.putHosted("releases", "app/app-1.0.tgz", 100)
	leftBehind := g.putHosted("tools", "was-hosted.bin", 100)
	g.index(base.Add(-1000 * 24 * time.Hour))
	w := g.start()

	rep, err := w.RunCleanup(ctx, ReasonNightly)
	if err != nil {
		t.Fatal(err)
	}
	if g.has(proxyOld) || rep.ByRule[RuleUnused].Deleted != 1 {
		t.Fatalf("the unused proxy object: still there %v, report %+v", g.has(proxyOld), rep)
	}
	for _, id := range []store.ID{published, leftBehind} {
		if !g.has(id) {
			t.Errorf("rule 1 deleted the hosted object %s", id)
		}
		if _, ok := g.row(id); !ok {
			t.Errorf("rule 1 dropped the row of %s", id)
		}
	}
}

// Rule 2 measures and evicts proxy objects only (Plan P ruling R4): hosted
// bytes far over max_size neither trigger it nor go, and the proxy objects
// come down to ninety per cent of the limit on their own.
func TestCleanupRule2NeverEvictsAHostedObject(t *testing.T) {
	g := newHostedRig(t)
	g.cfg.Cleanup.MaxSize = 500
	g.cfg.Repos[0].UnusedDays = 0
	hosted := []store.ID{g.putHosted("releases", "a.bin", 4000), g.putHosted("releases", "b.bin", 4000)}
	var proxy []store.ID
	for _, key := range []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j"} {
		proxy = append(proxy, g.put("tools", "up", key+".txt", 100))
	}
	// The hosted objects are the least recently read of the whole store.
	g.index(base.Add(-100 * 24 * time.Hour))
	for i, id := range proxy {
		g.touch(id, base.Add(time.Duration(i)*time.Minute))
	}
	w := g.start()

	d, err := w.CheckDisk(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !d.Over {
		t.Fatalf("1000 proxy bytes over a 500-byte limit: %+v", d)
	}
	rep, err := w.RunCleanup(ctx, ReasonSize)
	if err != nil {
		t.Fatal(err)
	}
	if rep.ByRule[RuleSize].Deleted != 6 {
		t.Fatalf("report = %+v, want six proxy objects", rep)
	}
	for _, id := range hosted {
		if !g.has(id) {
			t.Errorf("rule 2 deleted the hosted object %s", id)
		}
	}
	for _, id := range proxy[6:] {
		if !g.has(id) {
			t.Errorf("rule 2 deleted %s, read most recently", id)
		}
	}
	// Only hosted bytes over the limit: nothing to ask for, nothing done.
	for _, id := range proxy[6:] {
		if err := g.eng.Delete(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	if d, err := w.CheckDisk(ctx); err != nil || d.Over {
		t.Fatalf("hosted bytes alone over max_size: %+v, %v", d, err)
	}
	rep, err = w.RunCleanup(ctx, ReasonSize)
	if err != nil || rep.Deleted != 0 {
		t.Fatalf("report = %+v, %v", rep, err)
	}
	for _, id := range hosted {
		if !g.has(id) {
			t.Errorf("rule 2 deleted the hosted object %s", id)
		}
	}
}

// Rule 3 evicts from the proxy LRU only: with the disk short it deletes the
// proxy objects, and once they are gone it stops with the hosted objects
// untouched, which is the state in which uploads get 507 (hosted spec §6.2).
func TestCleanupRule3NeverEvictsAHostedObject(t *testing.T) {
	g := newHostedRig(t)
	g.cfg.Repos[0].UnusedDays = 0
	hosted := []store.ID{g.putHosted("releases", "a.bin", 300), g.putHosted("releases", "b.bin", 300)}
	proxy := []store.ID{g.put("tools", "up", "a.txt", 100), g.put("tools", "up", "b.txt", 100)}
	g.index(base.Add(-100 * 24 * time.Hour))
	for i, id := range proxy {
		g.touch(id, base.Add(time.Duration(i)*time.Minute))
	}
	// Far more missing than the proxy objects can give back.
	g.st.setUsage(store.Usage{FreeBytes: 10, TotalBytes: 100000, FreeInodes: 90000, TotalInodes: 100000})
	g.st.mu.Lock()
	g.st.freeing = true
	g.st.mu.Unlock()
	w := g.start()

	rep, err := w.RunCleanup(ctx, ReasonDisk)
	if err != nil {
		t.Fatal(err)
	}
	if rep.ByRule[RuleDisk].Deleted != 2 || rep.Failed != 0 {
		t.Fatalf("report = %+v, want both proxy objects and nothing else", rep)
	}
	for _, id := range proxy {
		if g.has(id) {
			t.Errorf("rule 3 left the proxy object %s", id)
		}
	}
	for _, id := range hosted {
		if !g.has(id) {
			t.Errorf("rule 3 deleted the hosted object %s", id)
		}
		if _, ok := g.row(id); !ok {
			t.Errorf("rule 3 dropped the row of %s", id)
		}
	}
}

// The backstop: a hosted row handed to cleanup's delete, by whatever query,
// is left alone and the object stays.
func TestCleanupDeleteRefusesAHostedRow(t *testing.T) {
	g := newHostedRig(t)
	id := g.putHosted("releases", "a.bin", 10)
	g.index(base)
	w := g.start()
	row, ok := g.row(id)
	if !ok {
		t.Fatal("no row")
	}
	p := &pass{failed: map[string]bool{}}
	if _, ok := w.delete(ctx, RuleSize, row, p); ok {
		t.Fatal("delete accepted a hosted row")
	}
	if _, ok := w.delete(ctx, RuleSize, index.Row{Repo: "releases", Upstream: store.HostedUpstream, Key: "a.bin"}, p); ok {
		t.Fatal("delete accepted a hosted row the second time")
	}
	if !g.has(id) || g.eng.deletes != 0 {
		t.Fatalf("the hosted object: there %v, engine deletes %d", g.has(id), g.eng.deletes)
	}
}

// kissmirror_hosted_bytes gives each hosted repo's bytes, zero from the start
// for a configured one, and the snapshot carries them for the dashboard.
func TestHostedBytesGauge(t *testing.T) {
	g := newHostedRig(t)
	g.putHosted("releases", "a.bin", 300)
	g.putHosted("releases", "b.bin", 200)
	g.put("tools", "up", "a.txt", 100)
	w := g.start()
	if v := g.metric(`kissmirror_hosted_bytes{repo="releases"}`); v != "0" {
		t.Fatalf("before the first figures: %q", v)
	}
	g.index(base)
	if err := w.RefreshAggregates(ctx); err != nil {
		t.Fatal(err)
	}
	if v := g.metric(`kissmirror_hosted_bytes{repo="releases"}`); v != "500" {
		t.Fatalf("kissmirror_hosted_bytes = %q, want 500", v)
	}
	if v := g.metric(`kissmirror_hosted_bytes{repo="tools"}`); v != "" {
		t.Fatalf("a proxy repo has a hosted series: %q", v)
	}
	snap := w.Snapshot()
	if snap.HostedBytes != 500 || FiguresOf(snap, "releases").HostedBytes != 500 || FiguresOf(snap, "tools").HostedBytes != 0 {
		t.Fatalf("snapshot: %d, %+v", snap.HostedBytes, snap.Repos)
	}
	// The store gauge keeps counting everything (Plan P ruling R4).
	if v := g.metric(`kissmirror_store_bytes{repo="releases"}`); v != "500" {
		t.Fatalf("kissmirror_store_bytes = %q", v)
	}
}
