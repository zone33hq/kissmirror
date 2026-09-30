package workers

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/cache"
	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/index"
	"github.com/zone33hq/kissmirror/internal/metrics"
	"github.com/zone33hq/kissmirror/internal/store"
)

var ctx = context.Background()

// base is where every test's clock starts. The hour is not a round one, so
// that a test that crosses an hour boundary does so on purpose.
var base = time.Date(2026, 9, 18, 11, 30, 0, 0, time.UTC)

// testClock is the workers' clock under a test's hand: it never moves by
// itself, and a tick happens only when the test says so.
type testClock struct {
	mu      sync.Mutex
	now     time.Time
	tickers []*testTicker
	slept   time.Duration
	sleeps  int
}

func newClock() *testClock { return &testClock{now: base} }

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) NewTicker(d time.Duration) Ticker {
	t := &testTicker{c: make(chan time.Time, 1), every: d}
	c.mu.Lock()
	c.tickers = append(c.tickers, t)
	c.mu.Unlock()
	return t
}

// Sleep returns at once: a test must never wait for the pacing of a walk.
func (c *testClock) Sleep(_ context.Context, d time.Duration) {
	c.mu.Lock()
	c.slept += d
	c.sleeps++
	c.mu.Unlock()
}

func (c *testClock) advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func (c *testClock) set(t time.Time) {
	c.mu.Lock()
	c.now = t
	c.mu.Unlock()
}

// tickAll fires every ticker once. A ticker whose buffer is still full is
// skipped, exactly as time.Ticker drops a tick nobody read.
func (c *testClock) tickAll() {
	c.mu.Lock()
	tickers := append([]*testTicker(nil), c.tickers...)
	now := c.now
	c.mu.Unlock()
	for _, t := range tickers {
		if t.stopped.Load() {
			continue
		}
		select {
		case t.c <- now:
		default:
		}
	}
}

func (c *testClock) pauses() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sleeps
}

type testTicker struct {
	c       chan time.Time
	every   time.Duration
	stopped atomic.Bool
}

func (t *testTicker) C() <-chan time.Time { return t.c }
func (t *testTicker) Stop()               { t.stopped.Store(true) }

// testIndex is the real index with three hooks: a failure per call that a
// test wants to see survived, and a Fill it can hold open.
type testIndex struct {
	*index.Index

	mu           sync.Mutex
	applyErr     error
	upsertErr    error
	addStatsErr  error
	getErr       error
	getErrKey    string
	fills        int
	fillBusy     bool
	fillEntered  chan struct{}
	fillRelease  chan struct{}
	fillsAtOnce  atomic.Int32
	fillsRunning atomic.Int32
	// applyEntered and applyRelease hold the next ApplyAccess open, once.
	applyEntered chan struct{}
	applyRelease chan struct{}
}

func (t *testIndex) ApplyAccess(batch []index.Access) error {
	t.mu.Lock()
	err := t.applyErr
	entered, release := t.applyEntered, t.applyRelease
	t.applyEntered, t.applyRelease = nil, nil
	t.mu.Unlock()
	if release != nil {
		close(entered)
		<-release
	}
	if err != nil {
		return err
	}
	return t.Index.ApplyAccess(batch)
}

// Upsert fails with upsertErr: a test sees a failed hosted write mark the
// hosted part of the index stale, and nothing else.
func (t *testIndex) Upsert(row index.Row) error {
	t.mu.Lock()
	err := t.upsertErr
	t.mu.Unlock()
	if err != nil {
		return err
	}
	return t.Index.Upsert(row)
}

func (t *testIndex) setUpsertErr(err error) {
	t.mu.Lock()
	t.upsertErr = err
	t.mu.Unlock()
}

// Get fails with getErr for getErrKey: a test sees reconcile survive an
// index that cannot give one row.
func (t *testIndex) Get(repo, upstream, key string) (index.Row, bool, error) {
	t.mu.Lock()
	var err error
	if key == t.getErrKey {
		err = t.getErr
	}
	t.mu.Unlock()
	if err != nil {
		return index.Row{}, false, err
	}
	return t.Index.Get(repo, upstream, key)
}

// setGetErr makes Get fail for key.
func (t *testIndex) setGetErr(key string, err error) {
	t.mu.Lock()
	t.getErrKey, t.getErr = key, err
	t.mu.Unlock()
}

func (t *testIndex) AddStats(hour int64, deltas map[string]index.Counters) error {
	t.mu.Lock()
	err := t.addStatsErr
	t.mu.Unlock()
	if err != nil {
		return err
	}
	return t.Index.AddStats(hour, deltas)
}

// Fill stands in for index.Late.Fill: it records the rebuilds and, when a
// test asked for it, holds one open. The single-flight guard is the real
// Late's — the rebuild worker only reports what Fill said — so this one
// answers whatever the test set, false standing for "another caller holds
// the guard".
func (t *testIndex) Fill(ctx context.Context) bool {
	if n := t.fillsRunning.Add(1); n > t.fillsAtOnce.Load() {
		t.fillsAtOnce.Store(n)
	}
	defer t.fillsRunning.Add(-1)
	t.mu.Lock()
	t.fills++
	entered, release, ran := t.fillEntered, t.fillRelease, !t.fillBusy
	t.mu.Unlock()
	if entered != nil {
		entered <- struct{}{}
		<-release
	}
	return ran
}

// setFillBusy makes Fill answer "another caller holds the guard".
func (t *testIndex) setFillBusy(busy bool) {
	t.mu.Lock()
	t.fillBusy = busy
	t.mu.Unlock()
}

func (t *testIndex) fillCount() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.fills
}

// setFillHooks installs, or removes, the pair of channels that hold a Fill
// open. It goes through the mutex Fill reads them under.
func (t *testIndex) setFillHooks(entered, release chan struct{}) {
	t.mu.Lock()
	t.fillEntered, t.fillRelease = entered, release
	t.mu.Unlock()
}

func (t *testIndex) setApplyErr(err error) {
	t.mu.Lock()
	t.applyErr = err
	t.mu.Unlock()
}

func (t *testIndex) setAddStatsErr(err error) {
	t.mu.Lock()
	t.addStatsErr = err
	t.mu.Unlock()
}

// testStore is the real store with an injectable DiskUsage, which is the
// only way a test can put a filesystem under min_free.
type testStore struct {
	store.Store

	mu    sync.Mutex
	usage *store.Usage
	// freeing says that deleting an object gives its bytes back to the
	// reported free space, as a real filesystem does.
	freeing bool
	err     error
}

// HasObject and Sidecar are the real store's: reconcile and the engine look
// at a hosted object's bytes and sidecar apart through them.
func (s *testStore) HasObject(ctx context.Context, id store.ID) (bool, error) {
	return s.Store.(*store.FS).HasObject(ctx, id)
}

func (s *testStore) Sidecar(ctx context.Context, id store.ID) (*store.Meta, error) {
	return s.Store.(*store.FS).Sidecar(ctx, id)
}

func (s *testStore) DiskUsage(ctx context.Context) (store.Usage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return store.Usage{}, s.err
	}
	if s.usage == nil {
		return s.Store.DiskUsage(ctx)
	}
	return *s.usage, nil
}

func (s *testStore) Delete(ctx context.Context, id store.ID) error {
	var size int64
	if m, err := s.Store.Stat(ctx, id); err == nil {
		size = m.Size
	}
	if err := s.Store.Delete(ctx, id); err != nil {
		return err
	}
	s.mu.Lock()
	if s.freeing && s.usage != nil {
		s.usage.FreeBytes += uint64(size)
	}
	s.mu.Unlock()
	return nil
}

func (s *testStore) setUsage(u store.Usage) {
	s.mu.Lock()
	s.usage = &u
	s.mu.Unlock()
}

// testEngine is the real engine with a set of objects whose delete fails, so
// that a test can see cleanup walk past one and keep going.
type testEngine struct {
	Engine
	mu       sync.Mutex
	unusable map[string]bool
	deletes  int
}

func (e *testEngine) Delete(ctx context.Context, id store.ID) error {
	e.mu.Lock()
	e.deletes++
	bad := e.unusable[id.String()]
	e.mu.Unlock()
	if bad {
		return errors.New("test: this object cannot be deleted")
	}
	return e.Engine.Delete(ctx, id)
}

func (e *testEngine) refuse(ids ...store.ID) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.unusable == nil {
		e.unusable = map[string]bool{}
	}
	for _, id := range ids {
		e.unusable[id.String()] = true
	}
}

// rig is a real store, a real index and a real engine in a temporary
// directory, with the workers' clock in the test's hand.
type rig struct {
	t       *testing.T
	dir     string
	fs      *store.FS
	st      *testStore
	ix      *testIndex
	eng     *testEngine
	reg     *metrics.Registry
	tallies *metrics.Tallies
	events  *metrics.Events
	clock   *testClock
	cfg     *config.Config
	deps    Deps
	w       *Workers
}

// newRig builds everything but the workers: a test may change the
// configuration or the dependencies before it calls start.
func newRig(t *testing.T) *rig {
	t.Helper()
	dir := t.TempDir()
	fs, err := store.OpenFS(dir, store.FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { fs.Close() })
	ixdb, err := index.Open(filepath.Join(dir, index.FileName))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ixdb.Close() })

	g := &rig{
		t: t, dir: dir, fs: fs,
		st:      &testStore{Store: fs},
		ix:      &testIndex{Index: ixdb},
		reg:     metrics.NewRegistry(),
		tallies: metrics.NewTallies(),
		events:  metrics.NewEvents(),
		clock:   newClock(),
	}
	g.cfg = &config.Config{
		Data: dir,
		Cleanup: config.Cleanup{
			UnusedDays: 90,
			MinFree:    config.MinFree{Percent: 5},
			At:         config.ClockTime{Hour: 3},
		},
		Repos: []*config.Repo{{
			Name: "tools", Format: config.FormatRaw, UnusedDays: 90,
			Upstreams: []*config.Upstream{{
				Name: "up", URL: "http://upstream.invalid/", TTL: config.TTL{D: time.Hour}, MaxDownloads: 4,
			}},
		}},
	}
	engine, err := cache.New(cache.Options{
		Config: g.cfg, Store: g.st, Index: g.ix, Registry: g.reg,
		Tallies: g.tallies, Events: g.events, Now: g.clock.Now,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(engine.Close)
	g.eng = &testEngine{Engine: engine}
	g.deps = Deps{
		Config: g.cfg, Store: g.st, Index: g.ix, Engine: g.eng,
		Registry: g.reg, Tallies: g.tallies, Events: g.events, Clock: g.clock,
	}
	return g
}

// start builds the workers and waits for the passes that run before their
// first tick, so that a test that sets a disk usage or reads a figure cannot
// race them. Close runs before the index and the store close, because the
// last flush writes to both.
func (g *rig) start() *Workers {
	g.t.Helper()
	w, err := Start(ctx, g.deps)
	if err != nil {
		g.t.Fatal(err)
	}
	g.t.Cleanup(func() { w.Close() })
	g.w = w
	w.firstPasses.Wait()
	return w
}

// put commits an object of the given size and returns its id. The content is
// deterministic, so two objects of the same size differ only by their key.
func (g *rig) put(repo, upstream, key string, size int) store.ID {
	g.t.Helper()
	id := store.ID{Repo: repo, Upstream: upstream, Key: key}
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
		Kind: store.KindRaw, Name: "", URL: "https://upstream.invalid/" + key,
		Size: int64(size), SHA256: hex.EncodeToString(sum[:]), ContentType: "application/octet-stream",
		FetchedAt: g.clock.Now(), CheckedAt: g.clock.Now(),
	}
	if err := g.fs.Commit(ctx, id, tmp, m); err != nil {
		g.t.Fatal(err)
	}
	return id
}

// index fills the index from the store and marks it ready, with every row
// last read at the given time.
func (g *rig) index(lastAccess time.Time) {
	g.t.Helper()
	if _, err := g.ix.Rebuild(ctx, g.fs, lastAccess); err != nil {
		g.t.Fatal(err)
	}
}

// touch moves an object's last access forward, the way serving it does.
func (g *rig) touch(id store.ID, at time.Time) {
	g.t.Helper()
	err := g.ix.Index.ApplyAccess([]index.Access{
		{Repo: id.Repo, Upstream: id.Upstream, Key: id.Key, At: at, Hits: 1},
	})
	if err != nil {
		g.t.Fatal(err)
	}
}

func (g *rig) has(id store.ID) bool {
	_, err := g.fs.Stat(ctx, id)
	return err == nil
}

func (g *rig) row(id store.ID) (index.Row, bool) {
	g.t.Helper()
	row, ok, err := g.ix.Index.Get(id.Repo, id.Upstream, id.Key)
	if err != nil {
		g.t.Fatal(err)
	}
	return row, ok
}

func (g *rig) rows() int {
	g.t.Helper()
	all, err := g.ix.Page(index.Row{}, 0)
	if err != nil {
		g.t.Fatal(err)
	}
	return len(all)
}

func (g *rig) totalSize() int64 {
	g.t.Helper()
	n, err := g.ix.TotalSize()
	if err != nil {
		g.t.Fatal(err)
	}
	return n
}

// metric returns the value of one series of the registry, by the line the
// text format writes for it.
func (g *rig) metric(line string) string {
	g.t.Helper()
	var b strings.Builder
	if err := g.reg.WriteText(&b); err != nil {
		g.t.Fatal(err)
	}
	for _, l := range strings.Split(b.String(), "\n") {
		if name, value, ok := strings.Cut(l, " "); ok && name == line {
			return value
		}
	}
	return ""
}

func (g *rig) eventsAbout(text string) int {
	n := 0
	for _, e := range g.events.Recent() {
		if strings.Contains(e.Message, text) {
			n++
		}
	}
	return n
}

// eventually waits for something another goroutine brings about. It is only
// ever used for the ticker loops; every pass is called directly.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

// fileCount counts the files under one tree of the data directory.
func (g *rig) fileCount(tree string) int {
	g.t.Helper()
	n := 0
	err := filepath.WalkDir(filepath.Join(g.dir, tree), func(_ string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			n++
		}
		return nil
	})
	if err != nil {
		g.t.Fatal(err)
	}
	return n
}
