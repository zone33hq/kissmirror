package adminui

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"sync"
	"time"

	"github.com/zone33hq/kissmirror/internal/auth"
)

// The bounds of §6: a session ends after its idle limit (session_hours) or
// after seven days whatever its use, and at most 100 are held, the oldest
// going first. The cap is a bound on memory, not a feature: one operator at
// a time is the common case (§12). One principal holds at most five, its own
// oldest going first (auth spec §19): any account holder can sign in over
// and over, and must not push everyone else out of the global cap.
const (
	absoluteLimit   = 7 * 24 * time.Hour
	maxSessions     = 100
	maxPerPrincipal = 5
)

// session is what the server holds for a signed-in browser. The form token
// is separate from the identifier because it is written into every page,
// and a page must never carry the cookie's value (§6).
//
// The principal is a name and a kind, never rights: what a session may do is
// read from the store's current snapshot on every request, so that a right
// taken away takes effect on the next click (auth spec §7.1). created is what
// a password change is compared with: a session begun before it ends.
type session struct {
	token     string
	principal auth.Principal
	created   time.Time
	seen      time.Time
}

// issued is what a new session gives its caller: the identifier for the
// cookie and the token for the forms.
type issued struct {
	id, token string
}

// sessions is the in-memory session store of §6. A restart ends every
// session, which is the whole cost of keeping them nowhere else.
//
// The map is keyed by the SHA-256 digest of the identifier, not by the
// identifier: a timing difference in the map's key comparison can then say
// something about a digest, which is worth nothing, and never about a live
// cookie value.
type sessions struct {
	mu    sync.Mutex
	idle  time.Duration
	now   func() time.Time
	byKey map[[sha256.Size]byte]*session
}

func newSessions(idle time.Duration, now func() time.Time) *sessions {
	return &sessions{idle: idle, now: now, byKey: map[[sha256.Size]byte]*session{}}
}

// create issues a new session for a principal, evicting what has expired
// first, then the principal's own oldest at its cap, then, at the global
// cap, the oldest session. Only the name and the kind are kept: a token's id
// and cap have no place in a browser's session.
func (s *sessions) create(p auth.Principal) issued {
	out := issued{id: random256(), token: random256()}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	p = auth.Principal{Name: p.Name, Kind: p.Kind}
	own := 0
	for k, v := range s.byKey {
		switch {
		case s.expired(v, now):
			delete(s.byKey, k)
		case samePrincipal(v.principal, p):
			own++
		}
	}
	for ; own >= maxPerPrincipal; own-- {
		s.evictOldest(func(v *session) bool { return samePrincipal(v.principal, p) })
	}
	for len(s.byKey) >= maxSessions {
		s.evictOldest(func(*session) bool { return true })
	}
	s.byKey[sha256.Sum256([]byte(out.id))] = &session{token: out.token, principal: p, created: now, seen: now}
	return out
}

// samePrincipal compares what a session keeps of a principal.
func samePrincipal(a, b auth.Principal) bool { return a.Name == b.Name && a.Kind == b.Kind }

// evictOldest ends the oldest session of those that match.
func (s *sessions) evictOldest(match func(*session) bool) {
	var oldest [sha256.Size]byte
	var at time.Time
	first := true
	for k, v := range s.byKey {
		if match(v) && (first || v.created.Before(at)) {
			oldest, at, first = k, v.created, false
		}
	}
	if !first {
		delete(s.byKey, oldest)
	}
}

// touch looks a session up for an operator's action and counts the action
// as activity. It returns a copy of the session.
func (s *sessions) touch(id string) (session, bool) { return s.lookup(id, true) }

// peek looks a session up without extending it. The dashboard asks this on
// every refresh: a tab left open refreshes every 30 seconds, and counting
// that as activity would keep a session alive until its absolute limit.
func (s *sessions) peek(id string) (session, bool) { return s.lookup(id, false) }

func (s *sessions) lookup(id string, extend bool) (session, bool) {
	if id == "" {
		return session{}, false
	}
	key := sha256.Sum256([]byte(id))
	s.mu.Lock()
	defer s.mu.Unlock()
	v := s.byKey[key]
	if v == nil {
		return session{}, false
	}
	now := s.now()
	if s.expired(v, now) {
		delete(s.byKey, key)
		return session{}, false
	}
	if extend {
		v.seen = now
	}
	return *v, true
}

// end is sign-out: the session is gone on the server, so a copy of the
// cookie is worth nothing afterwards (§6).
func (s *sessions) end(id string) {
	key := sha256.Sum256([]byte(id))
	s.mu.Lock()
	delete(s.byKey, key)
	s.mu.Unlock()
}

func (s *sessions) expired(v *session, now time.Time) bool {
	return now.Sub(v.seen) >= s.idle || now.Sub(v.created) >= absoluteLimit
}

// random256 is 256 bits from the operating system's generator, in URL-safe
// base64 so that it can be a cookie value and a form field as it is.
// crypto/rand.Read does not return an error since Go 1.24: it crashes the
// process instead, which is the right answer for a machine that cannot
// produce randomness and is about to issue credentials.
func random256() string {
	b := make([]byte, 32)
	rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}
