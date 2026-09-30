package index

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/metrics"
	"github.com/zone33hq/kissmirror/internal/store"
)

// shortRetry makes the retry ticker fire at once, so that no test waits on a
// clock. It is restored when the test ends.
func shortRetry(t *testing.T) {
	t.Helper()
	old := RetryInterval
	RetryInterval = time.Millisecond
	t.Cleanup(func() { RetryInterval = old })
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// newLate builds a Late over a store, with a path a test can make openable or
// not, and returns it with its registry.
func newLate(t *testing.T, path string, st store.Store) (*Late, *metrics.Registry) {
	t.Helper()
	reg := metrics.NewRegistry()
	l := NewLate(path, st, nil, metrics.NewEvents(), reg, time.Now)
	t.Cleanup(l.Close)
	return l, reg
}

// rebuildCount reads kissmirror_index_rebuilds_total out of the registry's
// text, which is the only way in: asking for the counter again would register
// it a second time.
func rebuildCount(t *testing.T, reg *metrics.Registry) int {
	t.Helper()
	var b strings.Builder
	if err := reg.WriteText(&b); err != nil {
		t.Fatal(err)
	}
	for line := range strings.SplitSeq(b.String(), "\n") {
		name, value, ok := strings.Cut(line, " ")
		if !ok || name != "kissmirror_index_rebuilds_total" {
			continue
		}
		n, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
		if err != nil {
			t.Fatalf("%q: %v", line, err)
		}
		return int(n)
	}
	return 0
}

// TestLateWithoutAnIndexDropsWrites: an index that cannot be opened must not
// keep the process from serving. Writes go nowhere, listings are empty, and
// Ready says so.
func TestLateWithoutAnIndexDropsWrites(t *testing.T) {
	st := newStore(t)
	// A directory where the file should be: Open cannot make a database of it,
	// and it is not the "unreadable file" case Open repairs by itself.
	dir := filepath.Join(t.TempDir(), "index.sqlite")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	l, _ := newLate(t, dir, st)
	l.Start(context.Background())

	if l.Ready() {
		t.Error("Ready without an index")
	}
	if err := l.Upsert(Row{Repo: "pypi", Upstream: "up", Key: "a"}); err != nil {
		t.Errorf("Upsert without an index: %v", err)
	}
	if err := l.Delete("pypi", "up", "a"); err != nil {
		t.Errorf("Delete without an index: %v", err)
	}
	names, err := l.Names("pypi")
	if err != nil || len(names) != 0 {
		t.Errorf("Names = %v, %v", names, err)
	}
	// The two writes whose content exists nowhere else say so, instead: their
	// callers keep the period and the batch and write them after the open.
	if err := l.AddStats(1, map[string]Counters{"pypi": {ClientRequests: 1}}); !errors.Is(err, ErrNoIndex) {
		t.Errorf("AddStats without an index = %v, want ErrNoIndex", err)
	}
	if err := l.ApplyAccess([]Access{{Repo: "pypi", Upstream: "up", Key: "a"}}); !errors.Is(err, ErrNoIndex) {
		t.Errorf("ApplyAccess without an index = %v, want ErrNoIndex", err)
	}
}

// The weekly reconcile's schedule outlives the process: it is the data
// directory's, or an instance restarted every week never reconciles.
func TestReconciledAtIsRemembered(t *testing.T) {
	path := filepath.Join(t.TempDir(), "index.sqlite")
	ix, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if at, err := ix.ReconciledAt(); err != nil || !at.IsZero() {
		t.Fatalf("a new index = %s, %v, want the zero time", at, err)
	}
	when := time.Date(2026, 9, 18, 11, 30, 0, 0, time.UTC)
	if err := ix.SetReconciledAt(when); err != nil {
		t.Fatal(err)
	}
	ix.Close()

	again, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	if at, err := again.ReconciledAt(); err != nil || !at.Equal(when) {
		t.Fatalf("after a restart = %s, %v, want %s", at, err, when)
	}
}

// The heart of the ruling: an index that opens late missed every write since
// the process started, so it must be rebuilt even though the file on disk
// calls itself ready. Without that, everything committed during the outage
// stays out of the listing until a much later worker notices.
func TestLateOpenRebuildsEvenWhenTheIndexSaysItIsReady(t *testing.T) {
	shortRetry(t)
	st := newStore(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "index.sqlite")

	// An index that is already complete: built once, closed, left on disk.
	first, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := first.Rebuild(context.Background(), st, time.Now()); err != nil {
		t.Fatal(err)
	}
	if !first.Ready() {
		t.Fatal("the index did not become ready")
	}
	first.Close()

	// Put it aside and leave a directory in its place, which Open cannot make
	// a database of and does not replace by itself.
	aside := filepath.Join(dir, "aside")
	moveIndex(t, path, aside)
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}

	l, reg := newLate(t, path, st)
	l.Start(context.Background())
	if l.Ready() {
		t.Fatal("the index opened although its path is a directory")
	}
	// An object committed during the outage: its Upsert goes nowhere.
	putObject(t, st, store.ID{Repo: "pypi", Upstream: "up", Key: "files/requests/r-1.whl"}, store.KindFile, "requests", "wheel")
	if err := l.Upsert(Row{Repo: "pypi", Upstream: "up", Key: "files/requests/r-1.whl", Name: "requests"}); err != nil {
		t.Fatal(err)
	}

	// The index arrives, ready and stale. The rebuild must run all the same.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	moveIndex(t, aside, path)

	eventually(t, "the late open", l.Ready)
	eventually(t, "the rebuild after the late open", func() bool { return rebuildCount(t, reg) == 1 })

	names, err := l.Names("pypi")
	if err != nil {
		t.Fatal(err)
	}
	if len(names) != 1 || names[0] != "requests" {
		t.Errorf("names %v: the object committed during the outage is missing", names)
	}
}

// The other half of the same ruling: a rebuild after a late open that is cut
// short by a shutdown must be retried at the next start. The file on disk said
// "complete" before the walk began, so the flag has to go down first, or the
// next process opens an index that calls itself ready and has no row for
// anything committed during the outage.
func TestARebuildInterruptedAfterALateOpenIsRetried(t *testing.T) {
	st := newStore(t)
	path := filepath.Join(t.TempDir(), "index.sqlite")
	putObject(t, st, store.ID{Repo: "pypi", Upstream: "up", Key: "files/requests/r-1.whl"}, store.KindFile, "requests", "wheel")

	// An index that was built once and calls itself complete.
	first, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := first.Rebuild(context.Background(), st, time.Now()); err != nil {
		t.Fatal(err)
	}
	first.Close()

	l, _ := newLate(t, path, st)
	// What a late open leaves behind: a ready index, and every write made
	// while it was absent gone.
	if err := l.open(true); err != nil {
		t.Fatal(err)
	}
	putObject(t, st, store.ID{Repo: "pypi", Upstream: "up", Key: "files/flask/f-1.whl"}, store.KindFile, "flask", "wheel")

	// The rebuild is cut short, the way a SIGTERM cuts it.
	stopped, cancel := context.WithCancel(context.Background())
	cancel()
	l.Fill(stopped)
	l.Close()

	again, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	if again.Ready() {
		t.Fatal("the index opened ready after a rebuild that never finished")
	}
	// The rows of the interrupted rebuild are kept: upserts are idempotent and
	// the hits of what is there are worth more than a clean slate.
	names, err := again.Names("pypi")
	if err != nil {
		t.Fatal(err)
	}
	if len(names) != 1 || names[0] != "requests" {
		t.Errorf("names %v: the rows of the interrupted rebuild were dropped", names)
	}
}

// moveIndex moves a SQLite database and whatever journal files it left.
func moveIndex(t *testing.T, from, to string) {
	t.Helper()
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if _, err := os.Stat(from + suffix); err != nil {
			continue
		}
		if err := os.Rename(from+suffix, to+suffix); err != nil {
			t.Fatal(err)
		}
	}
}

// An index that opens at once and is already complete is not rebuilt: a
// restart of a healthy instance must not walk the whole store.
func TestFillDoesNothingForAReadyIndex(t *testing.T) {
	st := newStore(t)
	path := filepath.Join(t.TempDir(), "index.sqlite")
	l, reg := newLate(t, path, st)
	l.Start(context.Background())
	eventually(t, "the first fill", func() bool { return rebuildCount(t, reg) == 1 })

	// A second Fill on the same, now ready, index does nothing.
	l.Fill(context.Background())
	if got := rebuildCount(t, reg); got != 1 {
		t.Errorf("%v rebuilds, want the one at start", got)
	}
}

// Close must wait for what Start began: a retry that opens an index after
// Close returned would leak a handle, and a rebuild would write to a database
// that is closing.
func TestCloseStopsTheRetry(t *testing.T) {
	shortRetry(t)
	st := newStore(t)
	blocked := filepath.Join(t.TempDir(), "blocked.sqlite")
	if err := os.Mkdir(blocked, 0o755); err != nil {
		t.Fatal(err)
	}
	l := NewLate(blocked, st, nil, metrics.NewEvents(), metrics.NewRegistry(), time.Now)
	l.Start(context.Background())

	l.Close()
	// After Close the holder is empty and stays empty, however the retry was
	// scheduled: it can no longer install anything.
	l.mu.Lock()
	closed, ix := l.closed, l.ix
	l.mu.Unlock()
	if !closed || ix != nil {
		t.Fatalf("closed %v, index %v", closed, ix)
	}
	// A second Close is harmless, and so is a Start after one.
	l.Close()
	l.Start(context.Background())
	if l.Ready() {
		t.Error("a Start after Close opened an index")
	}
}

// A process killed with the index open (Plan S lane E): the next one's
// Late finds the running mark it left, and marks the hosted part stale, so
// that the hosted resync repairs a row the kill lost between a hosted
// commit and its row's write. A process that stopped leaves nothing to
// repair; tools that open the index of a stopped instance change nothing.
func TestAKilledProcessLeavesAHostedResync(t *testing.T) {
	root := t.TempDir()
	st, err := store.OpenFS(root, store.FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	path := filepath.Join(root, FileName)

	// The first process stops: the second opens clean.
	l := NewLate(path, st, nil, metrics.NewEvents(), metrics.NewRegistry(), time.Now)
	l.Start(context.Background())
	l.Close()
	l = NewLate(path, st, nil, metrics.NewEvents(), metrics.NewRegistry(), time.Now)
	t.Cleanup(l.Close)
	l.Start(context.Background())
	if l.HostedStale() {
		t.Fatal("hosted stale after a clean stop")
	}
	// The second is killed: its index is left open, as the kill leaves the
	// file. A tool that opens and closes it meanwhile changes nothing.
	ix, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	ix.Close()
	l3 := NewLate(path, st, nil, metrics.NewEvents(), metrics.NewRegistry(), time.Now)
	l3.Start(context.Background())
	defer l3.Close()
	if !l3.HostedStale() {
		t.Fatal("the process after a kill does not resync the hosted part")
	}
}

// A process whose shutdown did not drain every handler abandons the index
// before closing it (Plan S ruling S107, re-review 1 M-new-2): a handler
// cut after the grace may commit a hosted object once the index is closed,
// and its row write goes nowhere, so the stop is not recorded as clean and
// the next start resyncs the hosted part.
func TestAnAbandonedIndexLeavesAHostedResync(t *testing.T) {
	root := t.TempDir()
	st, err := store.OpenFS(root, store.FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	path := filepath.Join(root, FileName)
	l := NewLate(path, st, nil, metrics.NewEvents(), metrics.NewRegistry(), time.Now)
	l.Start(context.Background())
	l.Abandon()
	l.Close()
	l = NewLate(path, st, nil, metrics.NewEvents(), metrics.NewRegistry(), time.Now)
	l.Start(context.Background())
	defer l.Close()
	if !l.HostedStale() {
		t.Fatal("the start after an abandoned stop does not resync the hosted part")
	}
}
