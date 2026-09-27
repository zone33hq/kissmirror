package workers

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/store"
)

// contextDone returns a context that is already over.
func contextDone() (context.Context, context.CancelFunc) {
	c, cancel := context.WithCancel(ctx)
	cancel()
	return c, cancel
}

func configClockTime(hour, minute int) config.ClockTime {
	return config.ClockTime{Hour: hour, Minute: minute}
}

func TestCleanupRule1DeletesWhatWentUnused(t *testing.T) {
	g := newRig(t)
	old := g.put("tools", "up", "old.txt", 100)
	fresh := g.put("tools", "up", "fresh.txt", 100)
	// Every row was last read a hundred days ago; the fresh one was read
	// again this morning.
	g.index(base.Add(-100 * 24 * time.Hour))
	g.touch(fresh, base)
	w := g.start()

	rep, err := w.RunCleanup(ctx, ReasonNightly)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Deleted != 1 || rep.Bytes != 100 || rep.ByRule[RuleUnused].Deleted != 1 {
		t.Fatalf("report = %+v", rep)
	}
	if g.has(old) {
		t.Error("the object nobody read for a hundred days is still there")
	}
	if !g.has(fresh) {
		t.Error("the object read this morning was deleted")
	}
	if _, ok := g.row(old); ok {
		t.Error("the row of the deleted object is still in the index")
	}
	if v := g.metric(`kissmirror_cleanup_deleted_objects_total{repo="tools",reason="unused"}`); v != "1" {
		t.Errorf("deleted objects counter = %q", v)
	}
	if v := g.metric(`kissmirror_cleanup_deleted_bytes_total{repo="tools",reason="unused"}`); v != "100" {
		t.Errorf("deleted bytes counter = %q", v)
	}
}

func TestCleanupRule1KeepsForEverWithUnusedDaysZero(t *testing.T) {
	g := newRig(t)
	g.cfg.Repos[0].UnusedDays = 0
	id := g.put("tools", "up", "old.txt", 100)
	g.index(base.Add(-1000 * 24 * time.Hour))
	w := g.start()

	rep, err := w.RunCleanup(ctx, ReasonNightly)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Deleted != 0 || !g.has(id) {
		t.Fatalf("unused_days 0 keeps for ever: %+v", rep)
	}
}

func TestCleanupRule2StopsAtNinetyPerCentOfMaxSize(t *testing.T) {
	g := newRig(t)
	// Ten objects of 100 bytes against a limit of 500: the store must come
	// down to 450, which is four objects, and the four least recently read
	// must be the ones that go.
	g.cfg.Cleanup.MaxSize = 500
	g.cfg.Repos[0].UnusedDays = 0 // rule 1 must not do rule 2's work
	var ids []store.ID
	for _, key := range []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j"} {
		ids = append(ids, g.put("tools", "up", key+".txt", 100))
	}
	g.index(base)
	for i, id := range ids {
		g.touch(id, base.Add(time.Duration(i)*time.Minute))
	}
	w := g.start()

	rep, err := w.RunCleanup(ctx, ReasonSize)
	if err != nil {
		t.Fatal(err)
	}
	if total := g.totalSize(); total > 450 {
		t.Fatalf("the store holds %d bytes, want at most 90%% of 500", total)
	}
	if total := g.totalSize(); total != 400 {
		t.Fatalf("the store holds %d bytes, want 400: one object more than the target", total)
	}
	if rep.ByRule[RuleSize].Deleted != 6 || rep.Deleted != 6 {
		t.Fatalf("report = %+v", rep)
	}
	for _, id := range ids[:6] {
		if g.has(id) {
			t.Errorf("%s was read longest ago and is still there", id)
		}
	}
	for _, id := range ids[6:] {
		if !g.has(id) {
			t.Errorf("%s was read most recently and was deleted", id)
		}
	}
}

func TestCleanupRule2DoesNothingUnderMaxSize(t *testing.T) {
	g := newRig(t)
	g.cfg.Cleanup.MaxSize = 500
	g.cfg.Repos[0].UnusedDays = 0
	g.put("tools", "up", "a.txt", 100)
	g.index(base)
	w := g.start()

	rep, err := w.RunCleanup(ctx, ReasonSize)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Deleted != 0 {
		t.Fatalf("report = %+v", rep)
	}
}

func TestCleanupRule3FreesWhatTheDiskIsMissing(t *testing.T) {
	g := newRig(t)
	g.cfg.Repos[0].UnusedDays = 0
	var ids []store.ID
	for _, key := range []string{"a", "b", "c", "d"} {
		ids = append(ids, g.put("tools", "up", key+".txt", 100))
	}
	g.index(base)
	for i, id := range ids {
		g.touch(id, base.Add(time.Duration(i)*time.Minute))
	}
	// min_free is 5% of 1000, the margin another 1%: 60 bytes must be free,
	// and 10 are. Deleting the two least recently read gives back 200, which
	// is more than the 50 that were missing, so the pass stops after them.
	g.st.setUsage(store.Usage{FreeBytes: 10, TotalBytes: 1000, FreeInodes: 900, TotalInodes: 1000})
	g.st.mu.Lock()
	g.st.freeing = true
	g.st.mu.Unlock()
	w := g.start()

	rep, err := w.RunCleanup(ctx, ReasonDisk)
	if err != nil {
		t.Fatal(err)
	}
	if rep.ByRule[RuleDisk].Deleted != 1 || rep.Bytes != 100 {
		t.Fatalf("report = %+v: one object of 100 bytes covers the 50 that were missing", rep)
	}
	if g.has(ids[0]) {
		t.Error("the object read longest ago is still there")
	}
	if !g.has(ids[1]) {
		t.Error("the pass deleted more than the disk was missing")
	}
	if v := g.metric(`kissmirror_cleanup_deleted_objects_total{repo="tools",reason="disk"}`); v != "1" {
		t.Errorf("deleted objects counter = %q", v)
	}
}

func TestCleanupRule3StopsOnAStoreWhoseFiguresDoNotMove(t *testing.T) {
	g := newRig(t)
	g.cfg.Repos[0].UnusedDays = 0
	for _, key := range []string{"a", "b", "c", "d", "e"} {
		g.put("tools", "up", key+".txt", 100)
	}
	g.index(base)
	// The free space never moves, whatever is deleted. The pass must stop
	// once it has deleted what was missing instead of emptying the store.
	g.st.setUsage(store.Usage{FreeBytes: 10, TotalBytes: 1000, FreeInodes: 900, TotalInodes: 1000})
	w := g.start()

	rep, err := w.RunCleanup(ctx, ReasonDisk)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Deleted != 1 {
		t.Fatalf("report = %+v, want one object deleted and no second round", rep)
	}
}

// Rule 3 has an inode target beside the byte one: a cache of many small files
// runs out of inodes while the free space still looks healthy, and a rule that
// only freed bytes would leave that filesystem in pass-through for ever, with
// a cleanup every minute that deletes nothing.
func TestCleanupRule3FreesInodesOnAFilesystemThatHasTheBytes(t *testing.T) {
	g := newRig(t)
	g.cfg.Repos[0].UnusedDays = 0
	var ids []store.ID
	for _, key := range []string{"a", "b", "c", "d"} {
		ids = append(ids, g.put("tools", "up", key+".txt", 100))
	}
	g.index(base)
	for i, id := range ids {
		g.touch(id, base.Add(time.Duration(i)*time.Minute))
	}
	// Plenty of bytes, no inodes: 50 of the 1000 are wanted (min_free is 5 %)
	// plus a margin of 10, and 55 are free, so 5 are missing. Each object
	// deleted gives back two — its own and its sidecar's — so three objects
	// must go, and the pass must stop there.
	g.st.setUsage(store.Usage{FreeBytes: 900, TotalBytes: 1000, FreeInodes: 55, TotalInodes: 1000})
	w := g.start()

	rep, err := w.RunCleanup(ctx, ReasonDisk)
	if err != nil {
		t.Fatal(err)
	}
	if rep.ByRule[RuleDisk].Deleted != 3 {
		t.Fatalf("report = %+v: three objects give back the six inodes that cover the five missing", rep)
	}
	if rep.DiskTarget != "inodes" {
		t.Errorf("disk_target = %q, want inodes: a pass that frees no measurable space must say why it ran", rep.DiskTarget)
	}
	if !g.has(ids[3]) {
		t.Error("the pass deleted more than the inode target asked for")
	}
}

func TestCleanupMakesProgressWhenADeleteFails(t *testing.T) {
	g := newRig(t)
	stuck := g.put("tools", "up", "stuck.txt", 100)
	other := g.put("tools", "up", "other.txt", 100)
	g.index(base.Add(-100 * 24 * time.Hour))
	g.eng.refuse(stuck)
	w := g.start()

	rep, err := w.RunCleanup(ctx, ReasonNightly)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Deleted != 1 || rep.Failed != 1 {
		t.Fatalf("report = %+v: the pass walks past what it cannot delete", rep)
	}
	if g.has(other) {
		t.Error("the object that could go is still there")
	}
	if !g.has(stuck) {
		t.Error("the object that could not go was deleted after all")
	}
	if _, ok := g.row(stuck); !ok {
		t.Error("the row of an object that could not be deleted must stay for the next pass")
	}
}

// An object that cannot be deleted comes back at the head of the next page a
// rule reads, because the delete that would have removed it is the one that
// failed. It must be counted and warned about once per pass, not once per
// round, or a pass over a large store logs it every batch it frees.
func TestCleanupWarnsAboutAnUndeletableObjectOncePerPass(t *testing.T) {
	defer func(n int) { cleanupBatch = n }(cleanupBatch)
	cleanupBatch = 2

	g := newRig(t)
	stuck := g.put("tools", "up", "stuck.txt", 100)
	other := g.put("tools", "up", "other.txt", 100)
	g.index(base.Add(-100 * 24 * time.Hour))
	// The stuck one is read longest ago, so it heads every page.
	g.touch(stuck, base.Add(-100*24*time.Hour))
	g.touch(other, base.Add(-99*24*time.Hour))
	g.eng.refuse(stuck)
	w := g.start()

	rep, err := w.RunCleanup(ctx, ReasonNightly)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Deleted != 1 || rep.Failed != 1 {
		t.Fatalf("report = %+v: the object that could not go is counted once for the whole pass", rep)
	}
	if !g.has(stuck) || g.has(other) {
		t.Error("the wrong objects went")
	}
}

func TestCleanupDropsARowWhoseObjectIsGone(t *testing.T) {
	g := newRig(t)
	id := g.put("tools", "up", "ghost.txt", 100)
	g.index(base.Add(-100 * 24 * time.Hour))
	// What a purge during a rebuild leaves behind: a row with no object.
	if err := g.fs.Delete(ctx, id); err != nil {
		t.Fatal(err)
	}
	w := g.start()

	rep, err := w.RunCleanup(ctx, ReasonNightly)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Failed != 0 {
		t.Fatalf("report = %+v: a missing object is not a failure", rep)
	}
	if _, ok := g.row(id); ok {
		t.Error("the row of an object that is gone must be dropped")
	}
}

func TestCleanupWaitsForTheIndex(t *testing.T) {
	g := newRig(t)
	id := g.put("tools", "up", "a.txt", 100)
	w := g.start() // nothing has rebuilt the index: it describes nothing

	if _, err := w.RunCleanup(ctx, ReasonNightly); !errors.Is(err, ErrIndexNotReady) {
		t.Fatalf("RunCleanup = %v, want ErrIndexNotReady", err)
	}
	if !g.has(id) {
		t.Fatal("an index that knows nothing must never be read as an empty store")
	}
}

func TestCleanupRunsOnePassAtATime(t *testing.T) {
	g := newRig(t)
	g.index(base)
	w := g.start()

	// The semaphore is the guard; a caller whose context is already over
	// must not wait for it for ever.
	w.cleanupSem <- struct{}{}
	over, cancel := contextDone()
	defer cancel()
	if _, err := w.RunCleanup(over, ReasonAdmin); !errors.Is(err, context.Canceled) {
		t.Fatalf("RunCleanup = %v, want the context's error", err)
	}
	<-w.cleanupSem
}

func TestTheNightlyRunIsDueOnceADay(t *testing.T) {
	at := configClockTime(3, 0)
	day := base.Truncate(24 * time.Hour)
	beforeIt := day.Add(2 * time.Hour)
	afterIt := day.Add(4 * time.Hour)
	if due(beforeIt, day, at) {
		t.Error("nothing is due before the hour comes round")
	}
	if !due(afterIt, day, at) {
		t.Error("the run is due once the hour has passed")
	}
	if due(afterIt.Add(time.Hour), afterIt, at) {
		t.Error("the run must not happen twice in a day")
	}
	if !due(afterIt.AddDate(0, 0, 1), afterIt, at) {
		t.Error("the run is due again the next day")
	}
}

// TestCleanupSeesTheAccessesStillInTheEnginesBatch: rule 1 evicts by
// last_access, and the engine holds up to ten seconds of stamps in memory. An
// object that came back into use five seconds ago must not be deleted as
// ninety days idle and fetched again on the next request.
func TestCleanupSeesTheAccessesStillInTheEnginesBatch(t *testing.T) {
	g := newRig(t)
	id := g.put("tools", "up", "back-in-use.txt", 100)
	idle := g.put("tools", "up", "really-idle.txt", 100)
	// Both rows were last read a hundred days ago, past unused_days.
	g.index(base.AddDate(0, 0, -100))
	w := g.start()

	// One of them was served a moment ago; the stamp is still in the batch.
	g.eng.Stamps().Record(id, g.clock.Now())

	rep, err := w.RunCleanup(ctx, ReasonNightly)
	if err != nil {
		t.Fatal(err)
	}
	if g.has(idle) {
		t.Error("an object nobody has read for a hundred days survived rule 1")
	}
	if !g.has(id) {
		t.Fatalf("an object served a moment ago was deleted as unused: %+v", rep)
	}
	if row, ok := g.row(id); !ok || !row.LastAccess.Equal(g.clock.Now().Truncate(time.Second)) {
		t.Errorf("row = %+v: the pass must flush the stamps before it reads them", row)
	}
}

// sharedLayer commits one layer under the given upstreams of the rig's repo,
// read in that order before anything else, and returns the references and
// the blob's path. It is the case where deleting a reference frees nothing
// until the last one goes (OCI spec §6.4).
func (g *rig) sharedLayer(size int, upstreams ...string) ([]store.ID, string) {
	g.t.Helper()
	layer := strings.Repeat("l", size)
	var refs []store.ID
	var digest string
	for _, up := range upstreams {
		var id store.ID
		id, digest = g.putBlob("tools", up, layer)
		refs = append(refs, id)
	}
	return refs, g.fs.BlobPath(digest)
}

// touchInOrder makes the ids read in the order given, a minute apart, so that
// the least recently used is the first.
func (g *rig) touchInOrder(ids ...store.ID) {
	g.t.Helper()
	for i, id := range ids {
		g.touch(id, base.Add(time.Duration(i)*time.Minute))
	}
}

// Rule 2 against a layer two upstreams share: deleting the first reference
// frees nothing, so the rule must not count its size and stop there with the
// store still over max_size. It goes on to the second, which takes the blob
// with it, and it measures the store again rather than trusting its own sum.
func TestCleanupRule2CountsABlobWhenItsLastReferenceGoes(t *testing.T) {
	g := newRig(t)
	g.cfg.Cleanup.MaxSize = 1800 // the target is 1620
	g.cfg.Repos[0].UnusedDays = 0
	refs, blob := g.sharedLayer(1000, "up", "mirror")
	r1 := g.put("tools", "up", "r1.txt", 500)
	r2 := g.put("tools", "up", "r2.txt", 500)
	g.index(base)
	g.touchInOrder(refs[0], refs[1], r1, r2)
	if total := g.totalSize(); total != 2000 {
		t.Fatalf("the store holds %d bytes, want 2000: the layer counts once", total)
	}
	w := g.start()

	rep, err := w.RunCleanup(ctx, ReasonSize)
	if err != nil {
		t.Fatal(err)
	}
	if total := g.totalSize(); total != 1000 {
		t.Fatalf("the store holds %d bytes, want 1000: both references, and so the layer, must go", total)
	}
	if _, err := os.Stat(blob); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the blob survived its last reference: %v", err)
	}
	if !g.has(r1) || !g.has(r2) {
		t.Error("the pass deleted more than it had to")
	}
	if got := rep.ByRule[RuleSize]; got.Deleted != 2 || got.Bytes != 1000 {
		t.Errorf("report = %+v: two references deleted, one layer freed", rep)
	}
	if v := g.metric(`kissmirror_cleanup_deleted_bytes_total{repo="tools",reason="size"}`); v != "1000" {
		t.Errorf("deleted bytes counter = %q, want the 1000 bytes actually freed", v)
	}
	if v := g.metric(`kissmirror_cleanup_deleted_objects_total{repo="tools",reason="size"}`); v != "2" {
		t.Errorf("deleted objects counter = %q", v)
	}
}

// Rule 1 deletes every reference of an unused layer; the bytes freed are the
// layer's once, and that is what the counter and the report say.
func TestCleanupRule1CountsASharedLayerOnce(t *testing.T) {
	g := newRig(t)
	g.sharedLayer(1000, "up", "mirror")
	g.index(base.Add(-100 * 24 * time.Hour))
	w := g.start()

	rep, err := w.RunCleanup(ctx, ReasonNightly)
	if err != nil {
		t.Fatal(err)
	}
	if got := rep.ByRule[RuleUnused]; got.Deleted != 2 || got.Bytes != 1000 || rep.Bytes != 1000 {
		t.Fatalf("report = %+v: two references, one layer of 1000 bytes", rep)
	}
	if v := g.metric(`kissmirror_cleanup_deleted_bytes_total{repo="tools",reason="unused"}`); v != "1000" {
		t.Errorf("deleted bytes counter = %q, want 1000", v)
	}
}

// Rule 3's inode estimate: a reference that is not its blob's last gives back
// one inode, its sidecar; the last gives back two, the sidecar and the blob.
// Three inodes are missing here: the first two references give back one each,
// so the third, which takes the blob, must go too.
func TestCleanupRule3CountsTheInodesAReferenceGivesBack(t *testing.T) {
	g := newRig(t)
	g.cfg.Repos[0].UnusedDays = 0
	refs, blob := g.sharedLayer(100, "up", "mirror", "other")
	kept := g.put("tools", "up", "kept.txt", 100)
	g.index(base)
	g.touchInOrder(refs[0], refs[1], refs[2], kept)
	// 50 of the 1000 inodes are wanted (min_free is 5 %) plus a margin of 10,
	// and 57 are free: 3 are missing. The figures do not move with the
	// deletions, so the pass stops on its own estimate.
	g.st.setUsage(store.Usage{FreeBytes: 900, TotalBytes: 1000, FreeInodes: 57, TotalInodes: 1000})
	w := g.start()

	rep, err := w.RunCleanup(ctx, ReasonDisk)
	if err != nil {
		t.Fatal(err)
	}
	if rep.ByRule[RuleDisk].Deleted != 3 {
		t.Fatalf("report = %+v: 1 + 1 + 2 inodes cover the 3 missing, 2 + 2 would have stopped a reference early", rep)
	}
	if _, err := os.Stat(blob); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the blob survived its last reference: %v", err)
	}
	if !g.has(kept) {
		t.Error("the pass deleted more than the inode target asked for")
	}
}

// TryCleanup never waits for a pass already running (review I5): an upload
// short of room is answered at once, and runs its pass when none runs.
func TestTryCleanupDoesNotWaitForARunningPass(t *testing.T) {
	g := newRig(t)
	old := g.put("tools", "up", "old.txt", 100)
	g.index(base.Add(-100 * 24 * time.Hour))
	w := g.start()
	w.cleanupSem <- struct{}{} // a pass is running
	done := make(chan error, 1)
	go func() {
		_, err := w.TryCleanup(ctx, ReasonDisk)
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, ErrCleanupBusy) {
			t.Errorf("behind a running pass: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("TryCleanup waited for the running pass")
	}
	<-w.cleanupSem
	if _, err := w.TryCleanup(ctx, ReasonNightly); err != nil {
		t.Fatal(err)
	}
	if g.has(old) {
		t.Error("the pass TryCleanup ran deleted nothing")
	}
}
