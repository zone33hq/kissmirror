package metrics

import (
	"sync"
	"time"
)

// Event is something an operator wants to see on the dashboard: an upstream
// error, a breaker that opens or closes, a hash mismatch (spec §11.3).
type Event struct {
	Time     time.Time
	Level    string // "info" or "warn"
	Repo     string
	Upstream string
	Message  string
	// AdminOnly keeps an event from everyone but an admin: a token's
	// coming expiry names the token and its owner, which are not for
	// anonymous monitoring (auth spec §4.3).
	AdminOnly bool
}

const eventRing = 50

// Events keeps the most recent events in memory.
type Events struct {
	mu   sync.Mutex
	ring [eventRing]Event
	n    int // events ever added
}

// NewEvents returns an empty ring.
func NewEvents() *Events { return &Events{} }

// Add records an event. A zero Time is set to now.
func (e *Events) Add(ev Event) {
	if ev.Time.IsZero() {
		ev.Time = time.Now()
	}
	e.mu.Lock()
	e.ring[e.n%eventRing] = ev
	e.n++
	e.mu.Unlock()
}

// Recent returns the events, newest first.
func (e *Events) Recent() []Event {
	e.mu.Lock()
	defer e.mu.Unlock()
	size := min(e.n, eventRing)
	out := make([]Event, 0, size)
	for i := 1; i <= size; i++ {
		out = append(out, e.ring[(e.n-i)%eventRing])
	}
	return out
}
