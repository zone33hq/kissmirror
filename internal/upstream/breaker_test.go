package upstream

import (
	"testing"
	"time"
)

type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time          { return c.t }
func (c *fakeClock) advance(d time.Duration) { c.t = c.t.Add(d) }

// allowed is Allow where the test does not care whether the request it stands
// for was granted the probe.
func allowed(b *Breaker) bool { a, _ := b.Allow(); return a }

func TestBreaker(t *testing.T) {
	clock := &fakeClock{t: time.Unix(1_800_000_000, 0)}
	var changes []bool
	b := NewBreaker(clock.now, func(open bool) { changes = append(changes, open) })

	// Four failures, a success, four failures: never five in a row.
	for i := 0; i < 4; i++ {
		b.Allow()
		b.Report(Failure)
	}
	b.Allow()
	b.Report(Success)
	for i := 0; i < 4; i++ {
		b.Allow()
		b.Report(Failure)
	}
	if b.Open() || !allowed(b) {
		t.Fatal("the breaker opened without five consecutive failures")
	}
	b.Report(Failure) // the fifth
	if !b.Open() || allowed(b) {
		t.Fatal("five consecutive failures must open the breaker")
	}

	clock.advance(29 * time.Second)
	if allowed(b) {
		t.Fatal("still open after 29 s")
	}
	clock.advance(2 * time.Second)
	if ok, probe := b.Allow(); !ok || !probe {
		t.Fatalf("after 30 s one probe must be let through, and say so: allowed=%v probe=%v", ok, probe)
	}
	if allowed(b) {
		t.Fatal("only one probe at a time")
	}
	b.Report(Failure) // the probe fails: open for another 30 s
	if !b.Open() || allowed(b) {
		t.Fatal("a failed probe must reopen the breaker")
	}

	clock.advance(31 * time.Second)
	if !allowed(b) {
		t.Fatal("second probe")
	}
	b.Report(Abandoned) // the caller gave up: another probe may go
	if !b.Open() || !allowed(b) {
		t.Fatal("an abandoned probe must free the probe slot and leave the breaker open")
	}
	b.Report(Success)
	if b.Open() || !allowed(b) {
		t.Fatal("a successful probe must close the breaker")
	}
	b.Report(Success)

	if len(changes) != 2 || changes[0] != true || changes[1] != false {
		t.Fatalf("changes: %v, want one opening and one closing", changes)
	}
}

// The probe's headers are what close the breaker: an upstream that answers is
// reachable again, and holding the breaker open until the end of the probe's
// body would refuse every other request for the length of the first download
// after an outage. The failure count is kept, so the report the probe still
// owes decides what comes next.
func TestTheProbesHeadersCloseTheBreaker(t *testing.T) {
	clock := &fakeClock{t: time.Unix(1_800_000_000, 0)}
	var changes []bool
	b := NewBreaker(clock.now, func(open bool) { changes = append(changes, open) })
	open := func() {
		t.Helper()
		for i := 0; i < breakerThreshold; i++ {
			b.Allow()
			b.Report(Failure)
		}
		if !b.Open() {
			t.Fatal("five consecutive failures must open the breaker")
		}
	}

	// The probe answers, and the requests behind it go through at once, while
	// its own body is still in flight.
	open()
	clock.advance(31 * time.Second)
	if ok, probe := b.Allow(); !ok || !probe {
		t.Fatalf("the probe: allowed=%v probe=%v", ok, probe)
	}
	b.Probed()
	if b.Open() || b.Blocked() {
		t.Fatal("the probe's headers close the breaker, before its body ends")
	}
	ok, probe := b.Allow()
	if !ok || probe {
		t.Fatalf("a closed breaker allows a request and grants no probe: allowed=%v probe=%v", ok, probe)
	}
	// The probe's body then breaks. The count was kept, so it reopens at once,
	// and the request that went through in the meantime says nothing.
	b.Report(Failure)
	if !b.Open() {
		t.Fatal("a probe whose body fails must reopen the breaker")
	}
	b.Report(Abandoned)
	if !b.Open() {
		t.Fatal("a caller who gave up must not close a reopened breaker")
	}

	// A probe whose body ends well clears the failures: five more are needed.
	clock.advance(31 * time.Second)
	b.Allow()
	b.Probed()
	b.Report(Success)
	for i := 0; i < breakerThreshold-1; i++ {
		b.Allow()
		b.Report(Failure)
	}
	if b.Open() {
		t.Fatal("the probe's success clears the count: four failures are not five")
	}
	b.Allow()
	b.Report(Failure)
	if !b.Open() {
		t.Fatal("the fifth failure must open the breaker again")
	}

	// An abandoned probe whose headers had already closed the breaker leaves
	// it closed: the caller gave up, which says nothing about the upstream.
	clock.advance(31 * time.Second)
	b.Allow()
	b.Probed()
	b.Report(Abandoned)
	if b.Open() || b.Blocked() {
		t.Fatal("an abandoned probe must not reopen a breaker its headers closed")
	}
	b.Probed() // nothing is probing: a no-op

	want := []bool{true, false, true, false, true, false}
	if len(changes) != len(want) {
		t.Fatalf("changes: %v, want %v", changes, want)
	}
	for i, w := range want {
		if changes[i] != w {
			t.Fatalf("changes: %v, want %v", changes, want)
		}
	}
}

func TestBreakerDefaults(t *testing.T) {
	b := NewBreaker(nil, nil)
	for i := 0; i < breakerThreshold; i++ {
		b.Allow()
		b.Report(Failure)
	}
	if !b.Open() {
		t.Fatal("want an open breaker")
	}
}
