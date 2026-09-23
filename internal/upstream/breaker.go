// Package upstream is the HTTP client of one upstream: egress settings,
// credentials, timeouts, retries for pages, and a circuit breaker (spec §7).
package upstream

import (
	"sync"
	"time"
)

const (
	breakerThreshold = 5                // consecutive failures that open the breaker
	breakerOpenFor   = 30 * time.Second // how long it stays open before one probe
)

// Outcome is what a request tells the breaker.
type Outcome int

const (
	Success   Outcome = iota // the upstream answered, whatever the status below 500
	Failure                  // transport error, timeout or 5xx
	Abandoned                // the caller gave up: says nothing about the upstream
)

// Breaker is the circuit breaker of one upstream (spec §7.2). Five
// consecutive failures open it for 30 seconds. After that one probe request
// is let through: its headers close the breaker (Probed), so that the other
// requests are not held for the length of its body, and its own report then
// says what it was worth — a failure reopens the breaker, a success clears
// the failures.
type Breaker struct {
	mu        sync.Mutex
	now       func() time.Time
	onChange  func(open bool)
	failures  int
	openUntil time.Time // zero while the breaker is closed
	probing   bool
}

// NewBreaker returns a closed breaker. onChange is called, outside the
// breaker's lock, each time it opens or closes; it can be nil.
func NewBreaker(now func() time.Time, onChange func(open bool)) *Breaker {
	if now == nil {
		now = time.Now
	}
	if onChange == nil {
		onChange = func(bool) {}
	}
	return &Breaker{now: now, onChange: onChange}
}

// Allow reports whether a request may go to the upstream now, and whether it
// is the one probe of an open breaker. Every request that was allowed must
// end with one Report; a probe also tells the breaker when its headers
// arrived, with Probed.
func (b *Breaker) Allow() (allowed, probe bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	switch {
	case b.openUntil.IsZero():
		return true, false
	case b.now().Before(b.openUntil) || b.probing:
		return false, false
	}
	b.probing = true // the one probe
	return true, true
}

// Probed says that the probe's headers arrived; the breaker closes now rather
// than at the end of its body. The failure count is kept: the probe's own
// report still follows — a Failure reopens the breaker at once, a Success
// resets the count.
func (b *Breaker) Probed() {
	b.mu.Lock()
	closing := b.probing && !b.openUntil.IsZero()
	if b.probing {
		b.probing, b.openUntil = false, time.Time{}
	}
	b.mu.Unlock()
	if closing {
		b.onChange(false)
	}
}

// Report records how an allowed request ended.
func (b *Breaker) Report(o Outcome) {
	b.mu.Lock()
	wasOpen := !b.openUntil.IsZero()
	switch o {
	case Success:
		b.failures, b.openUntil, b.probing = 0, time.Time{}, false
	case Failure:
		b.failures++
		if wasOpen || b.failures >= breakerThreshold {
			b.openUntil, b.probing = b.now().Add(breakerOpenFor), false
		}
	case Abandoned:
		b.probing = false
	}
	isOpen := !b.openUntil.IsZero()
	b.mu.Unlock()
	if wasOpen != isOpen {
		b.onChange(isOpen)
	}
}

// Open reports whether the breaker is open.
func (b *Breaker) Open() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return !b.openUntil.IsZero()
}

// Blocked reports whether a request would be refused right now: the breaker
// is open and it is not time for the probe. Unlike Allow it takes nothing, so
// a caller can ask before it spends a download slot on a request that is
// going to be refused.
func (b *Breaker) Blocked() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.openUntil.IsZero() {
		return false
	}
	return b.now().Before(b.openUntil) || b.probing
}
