// Package limiter is the limiter of the admin UI's sign-in (step-3 spec §6)
// and of failed API credentials (auth spec §6.2). After five failures from
// one address, every further attempt from it waits before it is answered,
// whatever the credentials, until ten minutes without an attempt; and after
// accountLimit failures on one account, from anywhere, every further attempt
// on it from an address it has not signed in from waits too (auth spec §19).
// A success forgives the attempts that address made on that account, and
// nothing else.
package limiter

import (
	"context"
	"errors"
	"net/netip"
	"sync"
	"time"
)

// The rate limit described in the package doc.
//
// What is counted is attempts, when they are admitted, rather than failures
// when they are answered: a success forgives the count, so for a client that
// waits for each answer the two are the same, and a burst sent at one
// instant, before any answer, gets five unpenalised checks rather than as
// many as it has connections (the review's M2).
const (
	failureLimit = 5
	// accountLimit is the failures on one account, across addresses, before
	// its attempts are spaced. Higher than an address's, so that a few
	// people mistyping one shared name never meet it.
	accountLimit = 20
	quietReset   = 10 * time.Minute
	// maxQueued is how many penalised attempts from one address, or on one
	// account, may be waiting at once. They are answered one wait apart (see
	// Admit), so this bounds the goroutines parked here to a handful.
	maxQueued = 5
	// maxTracked bounds each table: a client that invents addresses (a
	// trusted proxy passes X-Forwarded-For on) or names cannot grow it
	// without limit.
	maxTracked = 10000
	// maxKnown is how many addresses an account is remembered to have
	// signed in from; the one used least recently goes first.
	maxKnown = 8
	// maxName bounds an account's key: no name is longer (auth spec §4.1).
	maxName = 64
)

// ErrTooManyAttempts refuses an attempt from an address, or on an account,
// that already has maxQueued attempts waiting.
var ErrTooManyAttempts = errors.New("limiter: too many attempts from this address are already waiting")

// record is the attempts of one address, one account or one pair of them
// since the last success.
type record struct {
	attempts int
	// onAccount, in a pair's record, is how many of its attempts were
	// counted on the account too: none from a known address.
	onAccount int
	last      time.Time // the last attempt or failure: "quiet" is measured from it
	next      time.Time // the earliest time the next penalised attempt may be answered
}

// table is a bounded map of records (see makeRoom).
type table map[string]*record

// Limiter is the limiter of the package doc. Its lock guards the tables
// only: the wait itself happens outside it, so an address that is waiting
// never holds up another one.
type Limiter struct {
	mu     sync.Mutex
	now    func() time.Time
	wait   time.Duration
	byAddr table
	// byAccount counts the attempts on an account from addresses it is not
	// known at; byPair what one address tried on one account, which is what
	// a success forgives. The account of a token is "", which has no
	// account record.
	byAccount table
	byPair    table
	// known is, per account, the addresses it signed in from lately, most
	// recent last: the account's throttle does not hold them.
	known map[string][]string
	// sleep is the wait. Tests replace it (SetSleep) to record the durations
	// instead of waiting them out.
	sleep func(ctx context.Context, d time.Duration) error
}

// New builds a Limiter that waits d per penalised attempt, using now for the
// clock.
func New(now func() time.Time, wait time.Duration) *Limiter {
	return &Limiter{now: now, wait: wait, byAddr: table{}, byAccount: table{}, byPair: table{},
		known: map[string][]string{}, sleep: sleepCtx}
}

// Hold makes an attempt from addr on account wait its turn; account is the
// name tried, "" for a token, which names none. It returns at once below the
// limits; ErrTooManyAttempts when too many attempts from the address or on
// the account are already waiting; and the context's error when the client
// leaves first.
func (l *Limiter) Hold(ctx context.Context, addr, account string) error {
	d, err := l.Admit(addr, account)
	if err != nil || d <= 0 {
		return err
	}
	return l.sleep(ctx, d)
}

// Admit counts an attempt and decides how long it waits: nothing for the
// first five from an address since its last success and the first
// accountLimit on an account, a wait for every one after them. Penalised
// attempts are given successive slots one wait apart rather than all the
// same wait: a client that opened a hundred connections, or a hundred
// addresses, would otherwise try a hundred credentials every ten seconds. A
// client that waits for each answer before the next attempt sees exactly one
// wait per attempt, which is what the package doc describes.
func (l *Limiter) Admit(addr, account string) (time.Duration, error) {
	addr, account = addrKey(addr), accountKey(account)
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	a := l.byAddr.track(addr, now)
	a.attempts++
	a.last = now
	p := l.byPair.track(pairKey(addr, account), now)
	p.attempts++
	p.last = now
	var acct *record
	if account != "" && !l.isKnown(account, addr) {
		acct = l.byAccount.track(account, now)
		acct.attempts++
		acct.last = now
		p.onAccount++
	}
	byAddr := a.attempts > failureLimit
	byAccount := acct != nil && acct.attempts > accountLimit
	if !byAddr && !byAccount {
		return 0, nil
	}
	start := now
	if byAddr && a.next.After(start) {
		start = a.next
	}
	if byAccount && acct.next.After(start) {
		start = acct.next
	}
	slot := start.Add(l.wait)
	d := slot.Sub(now)
	if d > time.Duration(maxQueued)*l.wait {
		return 0, ErrTooManyAttempts
	}
	if byAddr {
		a.next = slot
	}
	if byAccount {
		acct.next = slot
	}
	return d, nil
}

// Failed records refused credentials. The attempt was counted when it was
// admitted; its answer is what "quiet" is measured from, since a penalised
// attempt is answered after its wait. When a concurrent success has
// forgiven the attempt meanwhile, the failure is counted again, as the one
// attempt it was.
func (l *Limiter) Failed(addr, account string) {
	addr, account = addrKey(addr), accountKey(account)
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	records := []*record{l.byAddr.track(addr, now), l.byPair.track(pairKey(addr, account), now)}
	if account != "" && !l.isKnown(account, addr) {
		records = append(records, l.byAccount.track(account, now))
		if records[1].onAccount == 0 {
			records[1].onAccount = 1
		}
	}
	for _, e := range records {
		if e.attempts == 0 {
			e.attempts = 1
		}
		e.last = now
	}
}

// Succeeded forgives the attempts addr made on account, on the address and
// on the account both, and remembers addr as one the account signs in from.
// The address's attempts on other accounts stay counted: a success of its
// own must not reset the guesses an address made at someone else's.
func (l *Limiter) Succeeded(addr, account string) {
	addr, account = addrKey(addr), accountKey(account)
	l.mu.Lock()
	defer l.mu.Unlock()
	key := pairKey(addr, account)
	if p := l.byPair[key]; p != nil {
		delete(l.byPair, key)
		forgive(l.byAddr, addr, p.attempts)
		forgive(l.byAccount, account, p.onAccount)
	}
	if account == "" {
		return
	}
	known := l.known[account]
	for i, k := range known {
		if k == addr {
			known = append(known[:i], known[i+1:]...)
			break
		}
	}
	if len(known) >= maxKnown {
		known = known[1:]
	}
	if _, ok := l.known[account]; !ok && len(l.known) >= maxTracked {
		// Only accounts that signed in are here, so this takes a flood of
		// real sign-ins; forgetting one costs it a wait, nothing more.
		for k := range l.known {
			delete(l.known, k)
			break
		}
	}
	l.known[account] = append(known, addr)
}

// forgive takes n attempts off a record, deleting it when none is left.
func forgive(t table, key string, n int) {
	e := t[key]
	if e == nil || n == 0 {
		return
	}
	e.attempts -= n
	if e.attempts <= 0 {
		delete(t, key)
	}
}

func (l *Limiter) isKnown(account, addr string) bool {
	for _, k := range l.known[account] {
		if k == addr {
			return true
		}
	}
	return false
}

// SetSleep replaces the wait; for tests.
func (l *Limiter) SetSleep(f func(ctx context.Context, d time.Duration) error) {
	l.sleep = f
}

// addrKey is what an address is counted under: an IPv6 address by its /64,
// the block one subscriber is usually given, so that a client cycling
// through its own block is one client; an IPv4-mapped one as the IPv4
// address it is. Anything that does not parse is counted as it is.
func addrKey(addr string) string {
	ip, err := netip.ParseAddr(addr)
	if err != nil {
		return addr
	}
	ip = ip.Unmap()
	if ip.Is4() {
		return ip.String()
	}
	p, _ := ip.WithZone("").Prefix(64)
	return p.String()
}

// accountKey bounds a name tried: a longer one names no account.
func accountKey(name string) string {
	if len(name) > maxName {
		return name[:maxName]
	}
	return name
}

func pairKey(addr, account string) string { return addr + "\x00" + account }

// track is a key's record, a new one when it has none or when its ten
// minutes of quiet have passed, which is the other reset (see the package
// doc).
func (t table) track(key string, now time.Time) *record {
	if e := t[key]; e != nil && now.Sub(e.last) < quietReset {
		return e
	}
	delete(t, key)
	t.makeRoom(now)
	e := &record{}
	t[key] = e
	return e
}

// makeRoom keeps the table under its bound before a new key goes in: first
// every key that has gone quiet, and if none has, the one quiet the longest.
// It scans the table, which only happens when the table is full.
func (t table) makeRoom(now time.Time) {
	if len(t) < maxTracked {
		return
	}
	for key, e := range t {
		if now.Sub(e.last) >= quietReset {
			delete(t, key)
		}
	}
	for len(t) >= maxTracked {
		var victim string
		var at time.Time
		first := true
		for key, e := range t {
			if first || e.last.Before(at) {
				victim, at, first = key, e.last, false
			}
		}
		delete(t, victim)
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
