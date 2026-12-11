package limiter

import (
	"errors"
	"fmt"
	"testing"
	"time"
)

// A success forgives the attempts made on that account from that address,
// and nothing else: an attacker with an account of their own cannot alternate
// guesses at root with a sign-in of their own to start each run afresh.
func TestASuccessForgivesOnlyItsOwnAccount(t *testing.T) {
	c := newClock()
	l, waits := newTestLimiter(c, 10*time.Second)
	for range failureLimit {
		l.Hold(ctx, "192.0.2.7", "root")
		l.Failed("192.0.2.7", "root")
	}
	l.Hold(ctx, "192.0.2.7", "mallory")
	l.Succeeded("192.0.2.7", "mallory")
	*waits = nil
	l.Hold(ctx, "192.0.2.7", "root")
	if len(*waits) != 1 {
		t.Fatalf("a guess at root after the address's own sign-in waited %v, want one wait", *waits)
	}
	// A token failure (no account) is not forgiven by an account's success
	// either, nor the other way round.
	l.Succeeded("192.0.2.7", "")
	*waits = nil
	l.Hold(ctx, "192.0.2.7", "root")
	if len(*waits) != 1 {
		t.Fatalf("a guess at root after a token's success waited %v, want one wait", *waits)
	}
}

// The right password after a few typos still clears what those typos cost.
func TestASuccessForgivesItsOwnTypos(t *testing.T) {
	c := newClock()
	l, waits := newTestLimiter(c, 10*time.Second)
	for range failureLimit {
		l.Hold(ctx, "192.0.2.7", "alice")
		l.Failed("192.0.2.7", "alice")
	}
	l.Hold(ctx, "192.0.2.7", "alice")
	l.Succeeded("192.0.2.7", "alice")
	*waits = nil
	l.Hold(ctx, "192.0.2.7", "alice")
	if len(*waits) != 0 {
		t.Fatalf("an attempt after a success waited: %v", *waits)
	}
}

// An account is throttled whatever the address: guesses at root from many
// addresses, each below its own limit, are spaced one wait apart once the
// account has had accountLimit of them.
func TestAnAccountIsThrottledAcrossAddresses(t *testing.T) {
	c := newClock()
	l, waits := newTestLimiter(c, 10*time.Second)
	for i := range accountLimit {
		addr := fmt.Sprintf("198.51.100.%d", i)
		l.Hold(ctx, addr, "root")
		l.Failed(addr, "root")
	}
	if len(*waits) != 0 {
		t.Fatalf("attempts below the account's limit waited: %v", *waits)
	}
	if err := l.Hold(ctx, "203.0.113.1", "root"); err != nil {
		t.Fatal(err)
	}
	if len(*waits) != 1 || (*waits)[0] != 10*time.Second {
		t.Fatalf("a guess at root from a fresh address waited %v, want 10s", *waits)
	}
	// Another account is not slowed down.
	*waits = nil
	l.Hold(ctx, "203.0.113.2", "alice")
	if len(*waits) != 0 {
		t.Fatalf("another account waited: %v", *waits)
	}
	// The account's queue is bounded like an address's: past it, refused.
	for i := range maxQueued {
		l.Hold(ctx, fmt.Sprintf("203.0.113.%d", 10+i), "root")
	}
	if err := l.Hold(ctx, "203.0.113.99", "root"); !errors.Is(err, ErrTooManyAttempts) {
		t.Fatalf("a guess past the account's queue: %v, want ErrTooManyAttempts", err)
	}
}

// An address the account has signed in from is not held by the account's
// throttle: an attacker who keeps root's queue full slows down guesses from
// new addresses, not root's own operator.
func TestAKnownAddressIsNotHeldByItsAccount(t *testing.T) {
	c := newClock()
	l, waits := newTestLimiter(c, 10*time.Second)
	l.Hold(ctx, "192.0.2.7", "root")
	l.Succeeded("192.0.2.7", "root")
	for i := range accountLimit + maxQueued + 5 {
		addr := fmt.Sprintf("198.51.100.%d", i)
		l.Hold(ctx, addr, "root")
		l.Failed(addr, "root")
	}
	*waits = nil
	if err := l.Hold(ctx, "192.0.2.7", "root"); err != nil || len(*waits) != 0 {
		t.Fatalf("root's own address: %v, waited %v", err, *waits)
	}
}

// IPv6 addresses are counted by /64, what one subscriber is usually given: a
// client that changes the low 64 bits on every attempt is one client.
func TestIPv6IsCountedPerSlash64(t *testing.T) {
	c := newClock()
	l, waits := newTestLimiter(c, 10*time.Second)
	for i := range failureLimit {
		addr := fmt.Sprintf("2001:db8:1:2::%x", i+1)
		l.Hold(ctx, addr, "")
		l.Failed(addr, "")
	}
	l.Hold(ctx, "2001:db8:1:2:ffff::1", "")
	if len(*waits) != 1 {
		t.Fatalf("a sixth attempt from the same /64 waited %v, want one wait", *waits)
	}
	*waits = nil
	l.Hold(ctx, "2001:db8:1:3::1", "")
	l.Hold(ctx, "192.0.2.7", "")
	l.Hold(ctx, "::ffff:192.0.2.8", "")
	if len(*waits) != 0 {
		t.Fatalf("another /64 or an IPv4 address waited: %v", *waits)
	}
}
