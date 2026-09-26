package workers

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/audit"
	"github.com/jonhicks/kissmirror/internal/auth"
	"github.com/jonhicks/kissmirror/internal/config"
)

// fakeAuth stands for the auth store, authz and the audit log: it counts the
// passes that reached it and answers the tokens a test set.
type fakeAuth struct {
	mu       sync.Mutex
	flushes  int
	expiries int
	prunes   []time.Time
	records  []audit.Record
	writeErr error
	expiring []auth.Token
	snap     *auth.Snapshot
}

func (f *fakeAuth) FlushTokenUses(context.Context) error {
	f.mu.Lock()
	f.flushes++
	f.mu.Unlock()
	return nil
}

func (f *fakeAuth) ExpireTokens(context.Context) ([]auth.Token, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.expiries++
	return append([]auth.Token(nil), f.expiring...), nil
}

func (f *fakeAuth) Snapshot() *auth.Snapshot {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.snap
}

func (f *fakeAuth) Prune(now time.Time) error {
	f.mu.Lock()
	f.prunes = append(f.prunes, now)
	f.mu.Unlock()
	return nil
}

func (f *fakeAuth) Write(_ context.Context, r audit.Record) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.writeErr != nil {
		return f.writeErr
	}
	f.records = append(f.records, r)
	return nil
}

func (f *fakeAuth) written() []audit.Record {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]audit.Record(nil), f.records...)
}

func (f *fakeAuth) counts() (flushes, expiries, prunes int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.flushes, f.expiries, len(f.prunes)
}

func authRig(t *testing.T) (*rig, *fakeAuth) {
	g := newRig(t)
	f := &fakeAuth{}
	g.deps.TokenUses, g.deps.Tokens, g.deps.Audit = f, f, f
	g.index(base)
	return g, f
}

// The last uses are written every minute and once more at Close (spec §4.3,
// ruling 7), so that a clean shutdown loses none.
func TestTokenUsesAreFlushed(t *testing.T) {
	g, f := authRig(t)
	w := g.start()
	g.clock.tickAll()
	eventually(t, "the token uses flush", func() bool { n, _, _ := f.counts(); return n >= 1 })
	before, _, _ := f.counts()
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if after, _, _ := f.counts(); after != before+1 {
		t.Errorf("Close flushed %d times, want once", after-before)
	}
}

// A token that expires within seven days raises one event a day, for the
// admins alone: its id and its owner are not for the public page.
func TestExpiringTokensRaiseOneEventADay(t *testing.T) {
	g, f := authRig(t)
	f.expiring = []auth.Token{{ID: "3f9a0c21b7e4", Owner: "ci-build", ExpiresAt: base.Add(3 * 24 * time.Hour)}}
	g.start() // the first pass runs at start
	g.clock.tickAll()
	eventually(t, "a second expiry pass", func() bool { _, n, _ := f.counts(); return n >= 2 })
	g.clock.advance(24 * time.Hour)
	g.clock.tickAll()
	eventually(t, "a third expiry pass", func() bool { _, n, _ := f.counts(); return n >= 3 })

	var found []string
	for _, e := range g.events.Recent() {
		if strings.Contains(e.Message, "3f9a0c21b7e4") {
			if !e.AdminOnly || e.Level != "warn" || !strings.Contains(e.Message, "ci-build") || !strings.Contains(e.Message, "2026-09-21") {
				t.Errorf("event %+v", e)
			}
			found = append(found, e.Message)
		}
	}
	if len(found) != 2 {
		t.Errorf("%d events over two days, want two: %q", len(found), found)
	}
}

// The audit files are pruned nightly, at cleanup.at, with the day's clock.
func TestAuditIsPrunedNightly(t *testing.T) {
	g, f := authRig(t)
	g.cfg.Cleanup.At = config.ClockTime{Hour: 3}
	g.start()
	g.clock.tickAll()
	eventually(t, "a quiet tick", func() bool { n, _, _ := f.counts(); return n >= 1 })
	if _, _, n := f.counts(); n != 0 {
		t.Fatalf("pruned %d times before 03:00", n)
	}
	g.clock.set(time.Date(2026, 9, 19, 3, 1, 0, 0, time.UTC))
	g.clock.tickAll()
	eventually(t, "the nightly prune", func() bool { _, _, n := f.counts(); return n == 1 })
	g.clock.tickAll()
	g.clock.tickAll()
	if _, _, n := f.counts(); n != 1 {
		t.Errorf("pruned %d times in one night", n)
	}
}

// A cleanup pass nobody asked for, nightly or for the disk, is recorded as
// cleanup.run by system (spec §8.2, fix wave M3), with what it did; the
// pass the admin API runs is recorded by authz before it runs, so the
// workers write nothing for it. The record is best effort: the cache is
// disposable, and a full disk, when the log cannot be written, is when the
// disk pass is needed most.
func TestScheduledCleanupIsAudited(t *testing.T) {
	g, f := authRig(t)
	g.put("tools", "up", "old.txt", 100)
	g.index(base.Add(-100 * 24 * time.Hour))
	w := g.start()
	if _, err := w.RunCleanup(ctx, ReasonNightly); err != nil {
		t.Fatal(err)
	}
	if _, err := w.RunCleanup(ctx, ReasonAdmin); err != nil {
		t.Fatal(err)
	}
	recs := f.written()
	if len(recs) != 1 {
		t.Fatalf("%d records: %+v", len(recs), recs)
	}
	r := recs[0]
	if r.Action != audit.ActionCleanupRun || r.Actor != auth.SystemName || r.ActorKind != string(auth.KindSystem) ||
		r.Via != audit.ViaSystem || r.Result != audit.ResultOK || r.Detail["reason"] != ReasonNightly || r.Detail["deleted"] != 1 {
		t.Fatalf("the record: %+v", r)
	}
	f.mu.Lock()
	f.writeErr = errors.New("disk full")
	f.mu.Unlock()
	g.put("tools", "up", "older.txt", 100)
	g.index(base.Add(-100 * 24 * time.Hour))
	if rep, err := w.RunCleanup(ctx, ReasonDisk); err != nil || rep.Deleted != 1 {
		t.Fatalf("a disk pass with the log down: %+v, %v", rep, err)
	}
}

// kissmirror_tokens{state} counts the tokens by state at every scrape.
func TestTokensGauge(t *testing.T) {
	g, f := authRig(t)
	st, err := auth.OpenFileStore(t.TempDir(), g.clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	now := g.clock.Now()
	ch := auth.Change{PutServiceAccounts: []auth.ServiceAccount{{Name: "ci", CreatedAt: now, UpdatedAt: now}}}
	for i, exp := range []time.Duration{100 * 24 * time.Hour, 5 * 24 * time.Hour, -time.Hour, 50 * 24 * time.Hour} {
		_, id, hash, _ := auth.NewToken("ci")
		tok := auth.Token{ID: id, Hash: hash, Owner: "ci", CreatedAt: now.Add(-2 * time.Hour), CreatedBy: "root", ExpiresAt: now.Add(exp)}
		if i == 3 {
			tok.RevokedAt, tok.RevokedBy = now, "root"
		}
		ch.PutTokens = append(ch.PutTokens, tok)
	}
	if err := st.Apply(ctx, ch); err != nil {
		t.Fatal(err)
	}
	f.snap = st.Snapshot()
	g.start()
	for state, want := range map[string]string{"active": "1", "expiring": "1", "expired": "1", "revoked": "1"} {
		if got := g.metric(`kissmirror_tokens{state="` + state + `"}`); got != want {
			t.Errorf("%s: %q, want %s", state, got, want)
		}
	}
}
