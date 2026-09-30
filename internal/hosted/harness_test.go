package hosted

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/auth"
	"github.com/zone33hq/kissmirror/internal/authz"
	"github.com/zone33hq/kissmirror/internal/cache"
	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/index"
	"github.com/zone33hq/kissmirror/internal/metrics"
	"github.com/zone33hq/kissmirror/internal/store"
)

var ctx = context.Background()

// auditCall is one record the fake auditor was asked to write.
type auditCall struct {
	action, repo, key, result string
	actor, token, ip          string
	detail                    map[string]any
}

// fakeAuditor records what it is asked to write. fail makes every write of
// the given result fail; before runs first, so that a test can look at the
// store at the moment the record is written. honorCtx makes a write with a
// context that is done fail with its error, as audit.Log.Write does.
type fakeAuditor struct {
	mu       sync.Mutex
	calls    []auditCall
	fail     map[string]bool
	before   func(auditCall)
	honorCtx bool
}

func (a *fakeAuditor) Audit(ctx context.Context, c authz.Caller, action, repo, key, result string, detail map[string]any) error {
	call := auditCall{action: action, repo: repo, key: key, result: result,
		actor: c.Principal.Name, token: c.Principal.TokenID, ip: c.IP, detail: detail}
	a.mu.Lock()
	before, fail, honor := a.before, a.fail[result], a.honorCtx
	a.mu.Unlock()
	if honor && ctx.Err() != nil {
		return ctx.Err()
	}
	if before != nil {
		before(call)
	}
	if fail {
		return authz.ErrAuditUnavailable
	}
	a.mu.Lock()
	a.calls = append(a.calls, call)
	a.mu.Unlock()
	return nil
}

func (a *fakeAuditor) failing(result string, on bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.fail == nil {
		a.fail = map[string]bool{}
	}
	a.fail[result] = on
}

func (a *fakeAuditor) recorded() []auditCall {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]auditCall(nil), a.calls...)
}

// clock is a time source that tests move by hand.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// diskStore is the real store with a disk whose usage a test sets, and a
// TempFile that can fail as a full disk does.
type diskStore struct {
	*store.FS
	mu       sync.Mutex
	usage    *store.Usage // nil: the real one
	usageErr error
	tempErr  error
	reads    int
	// putRecordErr makes every PutRecord fail, as a store that cannot
	// write does.
	putRecordErr error
	// walkHook runs as a hosted walk starts: a test makes something happen
	// while the resync walks the store.
	walkHook func()
	// stats counts the Stat calls per key, when set.
	stats map[string]int
	// recordDeletes counts the DeleteRecord calls, recordBatches the keys
	// of each DeleteRecords call (Plan S ruling S103).
	recordDeletes int
	recordBatches []int
	// putMetas counts the sidecar rewrites per key (PutMeta), when set.
	putMetas map[string]int
	// deleteRecordsFailAt makes DeleteRecords remove that many records of
	// a batch and fail on the next, as a store that cannot remove one does;
	// negative, it does not fail.
	deleteRecordsFailAt int
}

func (s *diskStore) PutMeta(ctx context.Context, id store.ID, m *store.Meta) error {
	s.mu.Lock()
	if s.putMetas != nil {
		s.putMetas[id.Key]++
	}
	s.mu.Unlock()
	return s.FS.PutMeta(ctx, id, m)
}

func (s *diskStore) DeleteRecord(ctx context.Context, key string) error {
	s.mu.Lock()
	s.recordDeletes++
	s.mu.Unlock()
	return s.FS.DeleteRecord(ctx, key)
}

// errRecordRemoval is the failure deleteRecordsFailAt injects.
var errRecordRemoval = errors.New("injected: the record cannot be removed")

func (s *diskStore) DeleteRecords(ctx context.Context, keys []string) (int, error) {
	s.mu.Lock()
	s.recordBatches = append(s.recordBatches, len(keys))
	at := s.deleteRecordsFailAt
	s.mu.Unlock()
	if at >= 0 && at < len(keys) {
		n, err := s.FS.DeleteRecords(ctx, keys[:at])
		if err != nil {
			return n, err
		}
		return n, errRecordRemoval
	}
	return s.FS.DeleteRecords(ctx, keys)
}

func (s *diskStore) Stat(ctx context.Context, id store.ID) (*store.Meta, error) {
	s.mu.Lock()
	if s.stats != nil {
		s.stats[id.Key]++
	}
	s.mu.Unlock()
	return s.FS.Stat(ctx, id)
}

func (s *diskStore) WalkHosted(ctx context.Context, fn func(*store.Meta) error) error {
	s.mu.Lock()
	hook := s.walkHook
	s.mu.Unlock()
	if hook != nil {
		hook()
	}
	return s.FS.WalkHosted(ctx, fn)
}

func (s *diskStore) PutRecord(ctx context.Context, key string, doc []byte) error {
	s.mu.Lock()
	err := s.putRecordErr
	s.mu.Unlock()
	if err != nil {
		return err
	}
	return s.FS.PutRecord(ctx, key, doc)
}

func (s *diskStore) DiskUsage(ctx context.Context) (store.Usage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reads++
	if s.usageErr != nil {
		return store.Usage{}, s.usageErr
	}
	if s.usage != nil {
		return *s.usage, nil
	}
	return s.FS.DiskUsage(ctx)
}

func (s *diskStore) TempFile() (*os.File, error) {
	s.mu.Lock()
	err := s.tempErr
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return s.FS.TempFile()
}

func (s *diskStore) setUsage(free, total uint64) {
	s.mu.Lock()
	s.usage = &store.Usage{FreeBytes: free, TotalBytes: total}
	s.mu.Unlock()
}

// notReady is an index that is being built.
type notReady struct{ *index.Index }

func (notReady) Ready() bool { return false }

// rig is the service over a real store, a real index and a real engine, a
// hosted raw repo "tools", and a fake auditor.
type rig struct {
	t        *testing.T
	svc      *Service
	st       *diskStore
	ix       *index.Index
	eng      *cache.Engine
	audit    *fakeAuditor
	events   *metrics.Events
	reg      *metrics.Registry
	clock    *clock
	repo     *config.Repo
	cfg      *config.Config
	cleanups int
	cleanup  func() // what a cleanup pass does to the disk
}

func newRig(t *testing.T, mods ...func(*config.Repo)) *rig {
	t.Helper()
	dir := t.TempDir()
	fs, err := store.OpenFS(dir, store.FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	ix, err := index.Open(filepath.Join(dir, index.FileName))
	if err != nil {
		t.Fatal(err)
	}
	g := &rig{t: t, st: &diskStore{FS: fs, deleteRecordsFailAt: -1}, ix: ix, audit: &fakeAuditor{}, events: metrics.NewEvents(),
		reg: metrics.NewRegistry(), clock: &clock{t: time.Date(2026, 9, 26, 12, 0, 0, 0, time.UTC)}}
	g.st.setUsage(100<<30, 200<<30)
	if _, err := ix.Rebuild(ctx, fs, g.clock.now()); err != nil {
		t.Fatal(err)
	}
	g.repo = &config.Repo{Name: "tools", Type: config.TypeHosted, Format: config.FormatRaw, MaxUpload: 1 << 20}
	for _, m := range mods {
		m(g.repo)
	}
	g.cfg = &config.Config{Repos: []*config.Repo{g.repo}}
	g.cfg.Cleanup.MinFree = config.MinFree{Bytes: 1 << 20}
	g.eng, err = cache.New(cache.Options{
		Config: g.cfg, Store: g.st, Index: ix, Registry: g.reg, Tallies: metrics.NewTallies(), Events: g.events, Now: g.clock.now,
	})
	if err != nil {
		t.Fatal(err)
	}
	g.svc, err = New(Deps{
		Config: g.cfg, Store: g.st, Index: ix, Engine: g.eng, Audit: g.audit, Events: g.events,
		Metrics: g.reg, Now: g.clock.now,
		Cleanup: func(context.Context) error {
			g.cleanups++
			if g.cleanup != nil {
				g.cleanup()
			}
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		g.eng.Close()
		ix.Close()
		fs.Close()
	})
	return g
}

var ci = authz.Caller{Principal: auth.Principal{Name: "ci-bot", Kind: auth.KindServiceAccount, TokenID: "tok123"}, Via: "http", IP: "10.0.0.7"}

// upload is an Upload of body to key, its length announced.
func (g *rig) upload(key, body string) Upload {
	return Upload{Repo: g.repo, Key: key, Package: PackageOf(g.repo, key), Body: strings.NewReader(body), Length: int64(len(body)),
		Caller: ci, Kind: store.KindRaw, ContentType: "text/plain", Overwrite: g.repo.Overwrite}
}

func (g *rig) publish(key, body string) (*store.Meta, error) {
	g.t.Helper()
	return g.svc.Publish(ctx, g.upload(key, body))
}

func (g *rig) mustPublish(key, body string) *store.Meta {
	g.t.Helper()
	m, err := g.publish(key, body)
	if err != nil {
		g.t.Fatalf("publish %s: %v", key, err)
	}
	return m
}

func (g *rig) id(key string) store.ID {
	return store.ID{Repo: "tools", Upstream: store.HostedUpstream, Key: key}
}

// held returns the bytes stored under key, or false.
func (g *rig) held(key string) (string, bool) {
	g.t.Helper()
	obj, _, err := g.st.Open(ctx, g.id(key))
	if err != nil {
		return "", false
	}
	defer obj.Close()
	var b bytes.Buffer
	if _, err := b.ReadFrom(obj); err != nil {
		g.t.Fatal(err)
	}
	return b.String(), true
}

func (g *rig) tmpIsEmpty() bool {
	left, _ := os.ReadDir(filepath.Join(g.st.Root(), "tmp"))
	return len(left) == 0
}

// uploads is the value of kissmirror_hosted_uploads_total for a result.
func (g *rig) uploads(result string) uint64 { return g.svc.uploads.Value("tools", result) }

func sum(body string) string {
	s := sha256.Sum256([]byte(body))
	return hex.EncodeToString(s[:])
}

func wantErr(t *testing.T, err, want error) {
	t.Helper()
	if !errors.Is(err, want) {
		t.Fatalf("error %v, want %v", err, want)
	}
}

// failingReader fails every read: a body that must never be read.
type failingReader struct{ t *testing.T }

func (r failingReader) Read([]byte) (int, error) {
	r.t.Error("the body was read")
	return 0, errors.New("read")
}
