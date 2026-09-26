// Package limiter is the per-address limiter of the admin UI's sign-in
// (step-3 spec §6) and of failed API credentials (auth spec §6.2): after
// five failures from one address, every further attempt from it waits before
// it is answered, whatever the credentials, until a success or ten minutes
// without an attempt.
package limiter

import (
	"context"
	"errors"
	"sync"
	"time"
)

// The rate limit described in the package doc.
//
// What is counted is attempts, when they are admitted, rather than failures
// when they are answered: a success deletes the count, so for a client that
// waits for each answer the two are the same, and a burst sent at one
// instant, before any answer, gets five unpenalised checks rather than as
// many as it has connections (the review's M2).
const (
	failureLimit = 5
	quietReset   = 10 * time.Minute
	// maxQueued is how many penalised attempts from one address may be
	// waiting at once. They are answered one wait apart (see Admit), so this
	// bounds the goroutines a single address can park here to a handful.
	maxQueued = 5
	// maxTracked bounds the table: a client that invents addresses (a
	// trusted proxy passes X-Forwarded-For on) cannot grow it without limit.
	maxTracked = 10000
)

// ErrTooManyAttempts refuses an attempt from an address that already has
// maxQueued attempts waiting.
var ErrTooManyAttempts = errors.New("limiter: too many attempts from this address are already waiting")

// record is one address's attempts since its last success.
type record struct {
	attempts int
	last     time.Time // the last attempt or failure: "quiet" is measured from it
	next     time.Time // the earliest time the next penalised attempt may be answered
}

// Limiter is the per-address limiter (see the package doc). Its lock guards
// the table only: the wait itself happens outside it, so an address that is
// waiting never holds up another one.
type Limiter struct {
	mu     sync.Mutex
	now    func() time.Time
	wait   time.Duration
	byAddr map[string]*record
	// sleep is the wait. Tests replace it (SetSleep) to record the durations
	// instead of waiting them out.
	sleep func(ctx context.Context, d time.Duration) error
}

// New builds a Limiter that waits d after five failures from one address,
// using now for the clock.
func New(now func() time.Time, wait time.Duration) *Limiter {
	return &Limiter{now: now, wait: wait, byAddr: map[string]*record{}, sleep: sleepCtx}
}

// Hold makes an attempt from addr wait its turn. It returns at once for an
// address below the limit; ErrTooManyAttempts when too many attempts from it
// are already waiting; and the context's error when the client leaves first.
func (l *Limiter) Hold(ctx context.Context, addr string) error {
	d, err := l.Admit(addr)
	if err != nil || d <= 0 {
		return err
	}
	return l.sleep(ctx, d)
}

// Admit counts an attempt and decides how long it waits: nothing for the
// first five since the last success, a wait for every one after them.
// Penalised attempts are given successive slots one wait apart rather than
// all the same wait: a client that opened a hundred connections would
// otherwise try a hundred credentials every ten seconds. A client that waits
// for each answer before the next attempt sees exactly one wait per attempt,
// which is what the package doc describes.
func (l *Limiter) Admit(addr string) (time.Duration, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	e := l.track(addr, now)
	e.attempts++
	e.last = now
	if e.attempts <= failureLimit {
		return 0, nil
	}
	start := now
	if e.next.After(now) {
		start = e.next
	}
	slot := start.Add(l.wait)
	d := slot.Sub(now)
	if d > time.Duration(maxQueued)*l.wait {
		return 0, ErrTooManyAttempts
	}
	e.next = slot
	return d, nil
}

// Failed records refused credentials. The attempt was counted when it was
// admitted; its answer is what "quiet" is measured from, since a penalised
// attempt is answered after its wait. When a concurrent success has deleted
// the record meanwhile, the failure starts a new one, counted as the one
// attempt it was.
func (l *Limiter) Failed(addr string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	e := l.track(addr, now)
	if e.attempts == 0 {
		e.attempts = 1
	}
	e.last = now
}

// Succeeded is the reset on success (see the package doc).
func (l *Limiter) Succeeded(addr string) {
	l.mu.Lock()
	delete(l.byAddr, addr)
	l.mu.Unlock()
}

// SetSleep replaces the wait; for tests.
func (l *Limiter) SetSleep(f func(ctx context.Context, d time.Duration) error) {
	l.sleep = f
}

// track is an address's record, a new one when it has none or when its ten
// minutes of quiet have passed, which is the other reset (see the package
// doc).
func (l *Limiter) track(addr string, now time.Time) *record {
	if e := l.byAddr[addr]; e != nil && now.Sub(e.last) < quietReset {
		return e
	}
	delete(l.byAddr, addr)
	l.makeRoom(now)
	e := &record{}
	l.byAddr[addr] = e
	return e
}

// makeRoom keeps the table under its bound before a new address goes in:
// first every address that has gone quiet, and if none has, the one quiet
// the longest. It scans the table, which only happens when the table is full.
func (l *Limiter) makeRoom(now time.Time) {
	if len(l.byAddr) < maxTracked {
		return
	}
	for addr, e := range l.byAddr {
		if now.Sub(e.last) >= quietReset {
			delete(l.byAddr, addr)
		}
	}
	for len(l.byAddr) >= maxTracked {
		var victim string
		var at time.Time
		first := true
		for addr, e := range l.byAddr {
			if first || e.last.Before(at) {
				victim, at, first = addr, e.last, false
			}
		}
		delete(l.byAddr, victim)
	}
}

// sleepCtx waits d, or less when the client goes away.
func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
