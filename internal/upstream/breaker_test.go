package upstream

import (
	"testing"
	"time"
)

type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time          { return c.t }
func (c *fakeClock) advance(d time.Duration) { c.t = c.t.Add(d) }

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
	if b.Open() || !b.Allow() {
		t.Fatal("the breaker opened without five consecutive failures")
	}
	b.Report(Failure) // the fifth
	if !b.Open() || b.Allow() {
		t.Fatal("five consecutive failures must open the breaker")
	}

	clock.advance(29 * time.Second)
	if b.Allow() {
		t.Fatal("still open after 29 s")
	}
	clock.advance(2 * time.Second)
	if !b.Allow() {
		t.Fatal("after 30 s one probe must be let through")
	}
	if b.Allow() {
		t.Fatal("only one probe at a time")
	}
	b.Report(Failure) // the probe fails: open for another 30 s
	if !b.Open() || b.Allow() {
		t.Fatal("a failed probe must reopen the breaker")
	}

	clock.advance(31 * time.Second)
	if !b.Allow() {
		t.Fatal("second probe")
	}
	b.Report(Abandoned) // the caller gave up: another probe may go
	if !b.Open() || !b.Allow() {
		t.Fatal("an abandoned probe must free the probe slot and leave the breaker open")
	}
	b.Report(Success)
	if b.Open() || !b.Allow() {
		t.Fatal("a successful probe must close the breaker")
	}
	b.Report(Success)

	if len(changes) != 2 || changes[0] != true || changes[1] != false {
		t.Fatalf("changes: %v, want one opening and one closing", changes)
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
