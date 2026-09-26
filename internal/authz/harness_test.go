package authz

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/audit"
	"github.com/jonhicks/kissmirror/internal/auth"
	"github.com/jonhicks/kissmirror/internal/config"
)

var t0 = time.Date(2026, 9, 25, 12, 0, 0, 0, time.UTC)

const rootPassword = "the-root-password"

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time      { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) Add(d time.Duration) { c.mu.Lock(); c.t = c.t.Add(d); c.mu.Unlock() }

// harness is a Service over a real file store and a real audit log, three
// configured repos, and root's password set.
type harness struct {
	s     *Service
	store *auth.FileStore
	log   *audit.Log
	data  string
	clock *clock
	cfg   *config.Config
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	h := &harness{data: t.TempDir(), clock: &clock{t: t0}}
	h.cfg = &config.Config{
		Auth: config.AuthSettings{TokenDefaultDays: 90, TokenMaxDays: 365, PasswordMinLength: 12, AuditKeepDays: 400},
		Repos: []*config.Repo{
			{Name: "docker", Format: config.FormatOCI}, {Name: "npm", Format: config.FormatNPM}, {Name: "pypi", Format: config.FormatPyPI},
		},
	}
	h.cfg.AdminUI.SetPassword(rootPassword)
	var err error
	if h.store, err = auth.OpenFileStore(filepath.Join(h.data, "auth"), h.clock.Now); err != nil {
		t.Fatal(err)
	}
	if h.log, err = audit.Open(filepath.Join(h.data, "audit"), audit.Options{Now: h.clock.Now}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { h.log.Close() })
	h.s = New(Options{Store: h.store, Audit: h.log, Config: h.cfg, Now: h.clock.Now, PasswordIterations: 1})
	if err := h.s.Bootstrap(context.Background()); err != nil {
		t.Fatal(err)
	}
	return h
}

var (
	ctx  = context.Background()
	root = Caller{Principal: auth.Root, Via: audit.ViaCLI}
)

func session(name string) Caller {
	return Caller{Principal: auth.Principal{Name: name, Kind: auth.KindUser}, Via: audit.ViaUI, IP: "10.1.0.7"}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// records reads the whole audit log, oldest first.
func (h *harness) records(t *testing.T) []audit.Record {
	t.Helper()
	var all []audit.Record
	for cursor := ""; ; {
		page, next, err := audit.ReadDir(ctx, filepath.Join(h.data, "audit"), audit.Query{Cursor: cursor})
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, page...)
		if next == "" {
			break
		}
		cursor = next
	}
	slices.Reverse(all)
	return all
}

// last is the newest audit record.
func (h *harness) last(t *testing.T) audit.Record {
	t.Helper()
	recs := h.records(t)
	if len(recs) == 0 {
		t.Fatal("no audit record")
	}
	return recs[len(recs)-1]
}

// auditFile is every audit file's bytes, for the "never a secret" checks.
func (h *harness) auditFile(t *testing.T) string {
	t.Helper()
	var b strings.Builder
	entries, _ := os.ReadDir(filepath.Join(h.data, "audit"))
	for _, e := range entries {
		data, err := os.ReadFile(filepath.Join(h.data, "audit", e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		b.Write(data)
	}
	return b.String()
}

// users makes users as root: name → groups. Each has changed the one-time
// password already, the way a user does at the first sign-in, so that the
// tests act as them at once (a user whose password must change can do
// nothing else, fix wave I1); the flag is cleared in the store, not
// audited, like any set-up.
func (h *harness) users(t *testing.T, users map[string][]string) {
	t.Helper()
	for _, name := range slices.Sorted(mapsKeys(users)) {
		must(t, h.s.CreateUser(ctx, root, name, name+"-password-long", users[name]))
		u, _ := h.store.Snapshot().User(name)
		u.MustChange = false
		must(t, h.store.Apply(ctx, auth.Change{PutUsers: []auth.User{u}}))
	}
}

func mapsKeys(m map[string][]string) func(func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

// wantErr checks the kind of an error.
func wantErr(t *testing.T, err, kind error) {
	t.Helper()
	if !errors.Is(err, kind) {
		t.Fatalf("got %v, want %v", err, kind)
	}
}

// checkRecord checks the fields of a record that a test cares about.
func checkRecord(t *testing.T, r audit.Record, actor, action, target, result string) {
	t.Helper()
	if r.Actor != actor || r.Action != action || r.Target != target || r.Result != result {
		t.Fatalf("record %s %s %s %s, want %s %s %s %s", r.Actor, r.Action, r.Target, r.Result, actor, action, target, result)
	}
}
