package adminui

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

// newTestLimiter is a limiter on a fake clock whose waits are recorded
// instead of slept: the test reads how long an attempt would have waited.
func newTestLimiter(c *clock, wait time.Duration) (*limiter, *[]time.Duration) {
	l := newLimiter(c.now, wait)
	var mu sync.Mutex
	waits := &[]time.Duration{}
	l.sleep = func(ctx context.Context, d time.Duration) error {
		mu.Lock()
		defer mu.Unlock()
		*waits = append(*waits, d)
		return nil
	}
	return l, waits
}

func TestLimiterWaitsAfterFiveFailures(t *testing.T) {
	c := newClock()
	l, waits := newTestLimiter(c, 10*time.Second)
	for i := range failureLimit {
		if err := l.hold(ctx, "192.0.2.7"); err != nil {
			t.Fatalf("attempt %d: %v", i+1, err)
		}
		l.failed("192.0.2.7")
		c.advance(time.Minute)
	}
	if len(*waits) != 0 {
		t.Fatalf("the first five attempts waited: %v", *waits)
	}
	if err := l.hold(ctx, "192.0.2.7"); err != nil {
		t.Fatal(err)
	}
	if len(*waits) != 1 || (*waits)[0] != 10*time.Second {
		t.Fatalf("the sixth attempt waited %v, want 10s", *waits)
	}
}

// Another address is a different client: one client's failures must not
// slow down anyone else (spec §6).
func TestLimiterIsPerAddress(t *testing.T) {
	c := newClock()
	l, waits := newTestLimiter(c, 10*time.Second)
	for range failureLimit {
		l.hold(ctx, "192.0.2.7")
		l.failed("192.0.2.7")
	}
	if err := l.hold(ctx, "192.0.2.8"); err != nil || len(*waits) != 0 {
		t.Fatalf("another address waited: %v, %v", err, *waits)
	}
}

func TestLimiterResetsOnSuccess(t *testing.T) {
	c := newClock()
	l, waits := newTestLimiter(c, 10*time.Second)
	for range failureLimit {
		l.hold(ctx, "192.0.2.7")
		l.failed("192.0.2.7")
	}
	l.hold(ctx, "192.0.2.7")
	l.succeeded("192.0.2.7")
	*waits = nil
	l.hold(ctx, "192.0.2.7")
	if len(*waits) != 0 {
		t.Fatalf("an attempt after a success waited: %v", *waits)
	}
}

// Ten minutes of quiet is a reset; nine are not.
func TestLimiterResetsAfterTenMinutesOfQuiet(t *testing.T) {
	c := newClock()
	l, waits := newTestLimiter(c, 10*time.Second)
	for range failureLimit {
		l.hold(ctx, "192.0.2.7")
		l.failed("192.0.2.7")
	}
	c.advance(9 * time.Minute)
	l.hold(ctx, "192.0.2.7")
	if len(*waits) != 1 {
		t.Fatalf("an attempt after nine quiet minutes did not wait: %v", *waits)
	}
	l.failed("192.0.2.7")
	c.advance(quietReset)
	*waits = nil
	l.hold(ctx, "192.0.2.7")
	if len(*waits) != 0 {
		t.Fatalf("an attempt after ten quiet minutes waited: %v", *waits)
	}
}

// Failures spread over more than ten minutes, but never ten minutes apart,
// are one run: "quiet" is measured from the last attempt.
func TestLimiterCountsASlowRun(t *testing.T) {
	c := newClock()
	l, waits := newTestLimiter(c, 10*time.Second)
	for range failureLimit {
		l.hold(ctx, "192.0.2.7")
		l.failed("192.0.2.7")
		c.advance(8 * time.Minute)
	}
	l.hold(ctx, "192.0.2.7")
	if len(*waits) != 1 {
		t.Fatalf("five failures eight minutes apart did not trigger the wait: %v", *waits)
	}
}

// Attempts sent in parallel from a penalised address are answered one wait
// apart, not all after the same ten seconds: otherwise a client could try a
// hundred passwords every ten seconds by opening a hundred connections.
// Past a handful queued, an attempt is refused outright.
func TestLimiterSpacesParallelAttempts(t *testing.T) {
	c := newClock()
	l, waits := newTestLimiter(c, 10*time.Second)
	for range failureLimit {
		l.hold(ctx, "192.0.2.7")
		l.failed("192.0.2.7")
	}
	for i := range maxQueued {
		if err := l.hold(ctx, "192.0.2.7"); err != nil {
			t.Fatalf("queued attempt %d: %v", i+1, err)
		}
	}
	for i, d := range *waits {
		if want := time.Duration(i+1) * 10 * time.Second; d != want {
			t.Errorf("queued attempt %d waits %s, want %s", i+1, d, want)
		}
	}
	if err := l.hold(ctx, "192.0.2.7"); !errors.Is(err, errTooManyAttempts) {
		t.Fatalf("an attempt past the queue: %v, want errTooManyAttempts", err)
	}
	// Once the queue has drained, attempts are one wait apart again.
	c.advance(time.Duration(maxQueued) * 10 * time.Second)
	*waits = nil
	if err := l.hold(ctx, "192.0.2.7"); err != nil || len(*waits) != 1 || (*waits)[0] != 10*time.Second {
		t.Fatalf("after the queue drained: %v, %v", err, *waits)
	}
}

// Attempts are counted when they are admitted, not when they fail: a burst
// of attempts sent at the same instant, before any has been answered, gets
// five unpenalised checks and no more (the review's M2). A success still
// resets the count.
func TestLimiterCountsAttemptsInFlight(t *testing.T) {
	c := newClock()
	l, _ := newTestLimiter(c, 10*time.Second)
	for i := range failureLimit {
		if d, err := l.admit("192.0.2.7"); err != nil || d != 0 {
			t.Fatalf("attempt %d of the burst: wait %s, %v", i+1, d, err)
		}
	}
	if d, err := l.admit("192.0.2.7"); err != nil || d != 10*time.Second {
		t.Fatalf("the sixth attempt of the burst: wait %s, %v; want 10s", d, err)
	}
	l.succeeded("192.0.2.7")
	if d, err := l.admit("192.0.2.7"); err != nil || d != 0 {
		t.Fatalf("an attempt after a success: wait %s, %v", d, err)
	}
}

// The wait happens outside the limiter's lock: an address that is waiting
// must not hold up an attempt from another one (spec §6).
func TestLimiterWaitDoesNotBlockOtherAddresses(t *testing.T) {
	c := newClock()
	l := newLimiter(c.now, 10*time.Second)
	release := make(chan struct{})
	waiting := make(chan struct{})
	l.sleep = func(ctx context.Context, d time.Duration) error {
		close(waiting)
		<-release
		return nil
	}
	for range failureLimit {
		l.hold(ctx, "192.0.2.7")
		l.failed("192.0.2.7")
	}
	done := make(chan error, 1)
	go func() { done <- l.hold(ctx, "192.0.2.7") }()
	<-waiting
	// The penalised address is now inside its wait; another address goes
	// straight through, and records its own failure without blocking.
	if err := l.hold(ctx, "198.51.100.1"); err != nil {
		t.Fatal(err)
	}
	l.failed("198.51.100.1")
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// A client that gives up while waiting is not answered: the wait ends with
// its context.
func TestLimiterWaitEndsWithTheRequest(t *testing.T) {
	c := newClock()
	l := newLimiter(c.now, time.Hour)
	for range failureLimit {
		l.hold(ctx, "192.0.2.7")
		l.failed("192.0.2.7")
	}
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if err := l.hold(cctx, "192.0.2.7"); !errors.Is(err, context.Canceled) {
		t.Fatalf("a cancelled wait: %v", err)
	}
}

// The table is bounded: a flood of addresses cannot grow it without limit.
// Addresses that went quiet go first; if none has, the one quiet the longest.
func TestLimiterTableIsBounded(t *testing.T) {
	c := newClock()
	l, _ := newTestLimiter(c, 10*time.Second)
	for i := range maxTracked + 50 {
		addr := fmt.Sprintf("10.%d.%d.%d", i>>16&255, i>>8&255, i&255)
		l.failed(addr)
		c.advance(time.Millisecond)
	}
	if n := l.len(); n > maxTracked {
		t.Fatalf("%d addresses tracked, the bound is %d", n, maxTracked)
	}
	// The most recent address is still counted.
	last := fmt.Sprintf("10.%d.%d.%d", (maxTracked+49)>>16&255, (maxTracked+49)>>8&255, (maxTracked+49)&255)
	if l.attempts(last) != 1 {
		t.Error("the newest address was evicted")
	}
}

func TestLimiterConcurrentAddresses(t *testing.T) {
	c := newClock()
	l, _ := newTestLimiter(c, 10*time.Second)
	var wg sync.WaitGroup
	for g := range 16 {
		wg.Go(func() {
			addr := fmt.Sprintf("192.0.2.%d", g)
			for i := range 20 {
				if err := l.hold(ctx, addr); err != nil && !errors.Is(err, errTooManyAttempts) {
					t.Error(err)
					return
				}
				if i%7 == 6 {
					l.succeeded(addr)
				} else {
					l.failed(addr)
				}
			}
		})
	}
	wg.Wait()
}

// len and attempts read the table for the tests.
func (l *limiter) len() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.byAddr)
}

func (l *limiter) attempts(addr string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	if e := l.byAddr[addr]; e != nil {
		return e.attempts
	}
	return 0
}
