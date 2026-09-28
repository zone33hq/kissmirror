package workers

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/audit"
	"github.com/jonhicks/kissmirror/internal/auth"
	"github.com/jonhicks/kissmirror/internal/authz"
	"github.com/jonhicks/kissmirror/internal/hosted"
	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/store"
)

// A failed hosted index write stops the hosted checks, and nothing else
// (Plan Q final review I2): the index stays ready, cleanup still evicts
// proxy objects on a disk that may be full of the very writes that failed,
// retention waits, and the rebuild worker's pass resyncs the hosted part,
// which lets the checks through again.
func TestAFailedHostedWriteLeavesCleanupRunning(t *testing.T) {
	g := newHostedRig(t)
	svc, _ := g.withHosted()
	g.cfg.Cleanup.MaxSize = 500
	g.cfg.Repos[0].UnusedDays = 0
	var ids []store.ID
	for _, key := range []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j"} {
		ids = append(ids, g.put("tools", "up", key+".txt", 100))
	}
	g.putHosted("releases", "app.tgz", 10)
	g.index(base)
	for i, id := range ids {
		g.touch(id, base.Add(time.Duration(i)*time.Minute))
	}
	w := g.start()
	releases := g.cfg.Repo("releases")
	alice := authz.Caller{Principal: auth.Principal{Name: "alice", Kind: auth.KindUser}, Via: audit.ViaCLI}

	g.ix.setUpsertErr(errors.New("index: disk I/O error"))
	if err := svc.Hold(ctx, alice, releases, "app.tgz", "legal"); err != nil {
		t.Fatal(err)
	}
	g.ix.setUpsertErr(nil)
	if !g.ix.Ready() || !g.ix.HostedStale() {
		t.Fatalf("after a failed hosted write: ready %v, hosted stale %v; want true, true", g.ix.Ready(), g.ix.HostedStale())
	}
	if _, err := svc.List("releases", "", 0); !errors.Is(err, hosted.ErrIndexNotReady) {
		t.Errorf("a hosted listing: %v", err)
	}
	if _, err := w.RunRetention(ctx, alice, "releases", false); !errors.Is(err, ErrIndexNotReady) {
		t.Errorf("retention: %v", err)
	}
	rep, err := w.RunCleanup(ctx, ReasonSize)
	if err != nil {
		t.Fatalf("cleanup while the hosted part is stale: %v", err)
	}
	if rep.Deleted != 6 {
		t.Errorf("cleanup evicted %d proxy objects; want 6", rep.Deleted)
	}

	w.RunRebuild(ctx)
	if g.ix.HostedStale() {
		t.Fatal("the rebuild worker's pass did not resync")
	}
	rows, err := svc.List("releases", "", 0)
	if err != nil || len(rows) != 1 || rows[0].Hold != "legal" {
		t.Fatalf("after the resync: %+v, %v", rows, err)
	}
}

// The mark is kept in the database: a process stopped before its resync
// leaves it to the next, whose first rebuild pass resyncs (Plan Q final
// review I2), removing the ghost row of a delete whose row removal failed.
func TestThePersistedHostedMarkIsResyncedAfterARestart(t *testing.T) {
	g := newHostedRig(t)
	ghost := g.putHosted("releases", "ghost.tgz", 10)
	kept := g.putHosted("releases", "kept.tgz", 10)
	g.index(base)
	for _, p := range []string{"objects", "meta"} {
		name := filepath.Join(g.dir, p, "releases", store.HostedUpstream, ghost.Key)
		if p == "meta" {
			name += ".json"
		}
		if err := os.Remove(name); err != nil {
			t.Fatal(err)
		}
	}
	if err := g.ix.MarkHostedStale(); err != nil {
		t.Fatal(err)
	}
	// The restart: the index is opened again from its file.
	g.ix.Index.Close()
	again, err := index.Open(filepath.Join(g.dir, index.FileName))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { again.Close() })
	g.ix.Index = again
	if !again.HostedStale() {
		t.Fatal("the mark did not survive the restart")
	}
	g.withHosted()
	w := g.start()
	w.RunRebuild(ctx)
	if again.HostedStale() {
		t.Fatal("the first rebuild pass after the restart did not resync")
	}
	if _, ok := g.row(ghost); ok {
		t.Error("the ghost row is still there")
	}
	if _, ok := g.row(kept); !ok {
		t.Error("the row of the object that is there went")
	}
}
