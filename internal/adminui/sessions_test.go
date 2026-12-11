package adminui

import (
	"encoding/base64"
	"fmt"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/auth"
)

// clock is a fake clock the tests move by hand: sessions and the limiter are
// all about durations, and no test here may wait for one to pass. It is
// locked because the handler tests read it from several requests at once.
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
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func newClock() *clock { return &clock{t: time.Date(2026, 9, 25, 9, 0, 0, 0, time.UTC)} }

func TestSessionIdentifiersAreRandom256Bits(t *testing.T) {
	c := newClock()
	s := newSessions(12*time.Hour, c.now)
	seen := map[string]bool{}
	for range 50 {
		got := s.create(auth.Root)
		raw, err := base64.RawURLEncoding.DecodeString(got.id)
		if err != nil || len(raw) != 32 {
			t.Fatalf("session id %q is not 256 bits of URL-safe base64 (%v)", got.id, err)
		}
		if raw, err := base64.RawURLEncoding.DecodeString(got.token); err != nil || len(raw) != 32 {
			t.Fatalf("form token %q is not 256 bits (%v)", got.token, err)
		}
		if got.id == got.token {
			t.Fatal("the form token is the session id: a page would carry the cookie")
		}
		if seen[got.id] {
			t.Fatalf("session id %q issued twice", got.id)
		}
		seen[got.id] = true
	}
}

func TestSessionIdleLimit(t *testing.T) {
	c := newClock()
	s := newSessions(2*time.Hour, c.now)
	id := s.create(auth.Root).id

	// Activity inside the idle limit keeps the session alive past it.
	c.advance(90 * time.Minute)
	if _, ok := s.touch(id); !ok {
		t.Fatal("the session ended inside its idle limit")
	}
	c.advance(90 * time.Minute)
	if _, ok := s.touch(id); !ok {
		t.Fatal("activity did not extend the session")
	}
	c.advance(2*time.Hour + time.Second)
	if _, ok := s.touch(id); ok {
		t.Fatal("the session outlived its idle limit")
	}
	if n := s.len(); n != 0 {
		t.Errorf("an expired session is still held (%d)", n)
	}
}

// A dashboard left open refreshes every 30 seconds; a peek must not count as
// activity, or that tab would keep a session alive for its whole seven days.
func TestSessionPeekDoesNotExtend(t *testing.T) {
	c := newClock()
	s := newSessions(time.Hour, c.now)
	id := s.create(auth.Root).id
	for range 3 {
		c.advance(30 * time.Minute)
		s.peek(id)
	}
	if _, ok := s.peek(id); ok {
		t.Fatal("peeking kept an idle session alive")
	}
}

func TestSessionAbsoluteLimit(t *testing.T) {
	c := newClock()
	s := newSessions(168*time.Hour, c.now)
	id := s.create(auth.Root).id
	for elapsed := time.Duration(0); elapsed < absoluteLimit-time.Hour; elapsed += time.Hour {
		c.advance(time.Hour)
		if _, ok := s.touch(id); !ok {
			t.Fatalf("the session ended after %s", elapsed+time.Hour)
		}
	}
	c.advance(time.Hour)
	if _, ok := s.touch(id); ok {
		t.Fatal("a session in constant use outlived the seven-day absolute limit")
	}
}

func TestSessionCapEvictsTheOldest(t *testing.T) {
	c := newClock()
	s := newSessions(12*time.Hour, c.now)
	user := func(i int) auth.Principal { return auth.Principal{Name: fmt.Sprintf("user%d", i), Kind: auth.KindUser} }
	first := s.create(user(0)).id
	c.advance(time.Second)
	second := s.create(user(1)).id
	for i := range maxSessions - 1 {
		c.advance(time.Second)
		s.create(user(2 + i))
	}
	if n := s.len(); n != maxSessions {
		t.Fatalf("%d sessions held, want the cap of %d", n, maxSessions)
	}
	if _, ok := s.peek(first); ok {
		t.Error("the oldest session survived the cap")
	}
	if _, ok := s.peek(second); !ok {
		t.Error("the second oldest went too")
	}
}

// One principal holds at most maxPerPrincipal sessions, its own oldest going
// first: signing in over and over, which any account holder can do, must not
// push everyone else's sessions out of the global cap (auth spec §19).
func TestSessionCapPerPrincipal(t *testing.T) {
	c := newClock()
	s := newSessions(12*time.Hour, c.now)
	alice := auth.Principal{Name: "alice", Kind: auth.KindUser}
	mallory := auth.Principal{Name: "mallory", Kind: auth.KindUser}
	root := s.create(auth.Root).id
	c.advance(time.Second)
	aliceFirst := s.create(alice).id
	c.advance(time.Second)
	malloryFirst := s.create(mallory).id
	for range maxSessions * 2 {
		c.advance(time.Second)
		s.create(mallory)
	}
	if n := s.len(); n != maxPerPrincipal+2 {
		t.Errorf("%d sessions held, want mallory's %d and the two others", n, maxPerPrincipal)
	}
	if _, ok := s.peek(malloryFirst); ok {
		t.Error("mallory's oldest session survived mallory's cap")
	}
	for name, id := range map[string]string{"root": root, "alice": aliceFirst} {
		if _, ok := s.peek(id); !ok {
			t.Errorf("%s's session was pushed out by mallory's sign-ins", name)
		}
	}
}

// Signing out ends the session on the server: the cookie a browser still
// holds, or one copied off it, is worth nothing afterwards (spec §6).
func TestSessionEnd(t *testing.T) {
	c := newClock()
	s := newSessions(12*time.Hour, c.now)
	id := s.create(auth.Root).id
	s.end(id)
	if _, ok := s.touch(id); ok {
		t.Fatal("a session outlived its sign-out")
	}
	s.end("never-issued") // harmless
}

// Sessions live in memory: a restart is a new store that knows none of the
// old identifiers (spec §6).
func TestSessionsDoNotSurviveARestart(t *testing.T) {
	c := newClock()
	id := newSessions(12*time.Hour, c.now).create(auth.Root).id
	if _, ok := newSessions(12*time.Hour, c.now).peek(id); ok {
		t.Fatal("a new store accepted an identifier it never issued")
	}
}

func TestSessionUnknownAndEmptyIdentifiers(t *testing.T) {
	c := newClock()
	s := newSessions(12*time.Hour, c.now)
	s.create(auth.Root)
	for _, id := range []string{"", "x", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"} {
		if _, ok := s.touch(id); ok {
			t.Errorf("%q was accepted", id)
		}
	}
}

// len is how many sessions the store holds, for the tests.
func (s *sessions) len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.byKey)
}

// A session keeps who signed in, never what they may do nor a token's cap:
// the rights are read from the store on every request (auth spec §7.1).
func TestSessionKeepsANameAndAKind(t *testing.T) {
	s := newSessions(time.Hour, newClock().now)
	id := s.create(auth.Principal{Name: "alice", Kind: auth.KindUser, TokenID: "3f9a0c21b7e4", ReadOnly: true}).id
	got, ok := s.peek(id)
	if !ok || !reflect.DeepEqual(got.principal, auth.Principal{Name: "alice", Kind: auth.KindUser}) {
		t.Errorf("session principal %+v", got.principal)
	}
}
