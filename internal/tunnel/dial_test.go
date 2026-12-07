package tunnel

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"os"
	"sync"
	"testing"
	"time"
)

type fakeResolver map[string][]netip.Addr

func (r fakeResolver) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	a, ok := r[host]
	if !ok {
		return nil, errors.New("no such host")
	}
	return a, nil
}

// fakeDial records what it is asked for; behave decides each attempt.
type fakeDial struct {
	mu     sync.Mutex
	asked  []string
	behave func(ctx context.Context, addr string) (net.Conn, error)
}

func (f *fakeDial) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	f.mu.Lock()
	f.asked = append(f.asked, addr)
	f.mu.Unlock()
	if f.behave == nil {
		c, _ := net.Pipe()
		return c, nil
	}
	return f.behave(ctx, addr)
}

func (f *fakeDial) calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.asked...)
}

func addrs(s ...string) []netip.Addr {
	var out []netip.Addr
	for _, a := range s {
		out = append(out, netip.MustParseAddr(a))
	}
	return out
}

func TestDialRefusesLoopback(t *testing.T) {
	f := &fakeDial{}
	d := &Dialer{Resolver: fakeResolver{"a.test": addrs("127.0.0.1")}, Dial: f.dial}
	_, _, err := d.DialChecked(context.Background(), "a.test", 443, true)
	var ae *AddressError
	if !errors.As(err, &ae) {
		t.Fatalf("got %v, want *AddressError", err)
	}
	if got, want := err.Error(), "a.test resolves to 127.0.0.1, a loopback address"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	if len(f.calls()) != 0 {
		t.Fatalf("dialled %v", f.calls())
	}
}

func TestDialPublicThenPrivate(t *testing.T) {
	fail := func(context.Context, string) (net.Conn, error) { return nil, errors.New("refused") }
	res := fakeResolver{"a.test": addrs("203.0.113.5", "10.0.0.1")}

	f := &fakeDial{behave: fail}
	d := &Dialer{Resolver: res, Dial: f.dial}
	_, _, err := d.DialChecked(context.Background(), "a.test", 443, false)
	var de *DialError
	if !errors.As(err, &de) {
		t.Fatalf("got %v, want *DialError", err)
	}
	if got := f.calls(); len(got) != 1 || got[0] != "203.0.113.5:443" {
		t.Fatalf("dialled %v, want only the public address", got)
	}

	f = &fakeDial{behave: fail}
	d = &Dialer{Resolver: res, Dial: f.dial}
	d.DialChecked(context.Background(), "a.test", 443, true)
	if got := f.calls(); len(got) != 2 || got[0] != "203.0.113.5:443" || got[1] != "10.0.0.1:443" {
		t.Fatalf("dialled %v, want both in order", got)
	}
}

func TestDialMetadataEvenWithAllowPrivate(t *testing.T) {
	f := &fakeDial{}
	d := &Dialer{Resolver: fakeResolver{"a.test": addrs("169.254.169.254")}, Dial: f.dial}
	_, _, err := d.DialChecked(context.Background(), "a.test", 80, true)
	var ae *AddressError
	if !errors.As(err, &ae) || ae.Class != "link-local" {
		t.Fatalf("got %v, want link-local AddressError", err)
	}
	if len(f.calls()) != 0 {
		t.Fatalf("dialled %v", f.calls())
	}
}

func TestDialLiteralOnly(t *testing.T) {
	f := &fakeDial{behave: func(context.Context, string) (net.Conn, error) { return nil, errors.New("x") }}
	d := &Dialer{Resolver: fakeResolver{"a.test": addrs("203.0.113.5", "2001:db8::1")}, Dial: f.dial}
	d.DialChecked(context.Background(), "a.test", 8443, false)
	if len(f.calls()) != 2 {
		t.Fatalf("dialled %v", f.calls())
	}
	for _, c := range f.calls() {
		if _, err := netip.ParseAddrPort(c); err != nil {
			t.Errorf("%q is not an address literal with a port: %v", c, err)
		}
	}
}

func TestDialRace(t *testing.T) {
	f := &fakeDial{behave: func(ctx context.Context, addr string) (net.Conn, error) {
		if addr == "[2001:db8::1]:443" {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		c, _ := net.Pipe()
		return c, nil
	}}
	d := &Dialer{Resolver: fakeResolver{"a.test": addrs("2001:db8::1", "203.0.113.5")}, Dial: f.dial, FallbackDelay: 20 * time.Millisecond}
	start := time.Now()
	conn, ap, err := d.DialChecked(context.Background(), "a.test", 443, false)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if ap != netip.MustParseAddrPort("203.0.113.5:443") {
		t.Fatalf("got %v", ap)
	}
	if time.Since(start) < 20*time.Millisecond {
		t.Fatal("fallback started before FallbackDelay")
	}
}

// The attempt that loses is closed, and a primary that has failed
// everything starts the fallback without waiting for the delay.
func TestDialRaceClosesLoserAndSkipsDelay(t *testing.T) {
	loser := make(chan net.Conn, 1)
	f := &fakeDial{behave: func(ctx context.Context, addr string) (net.Conn, error) {
		if addr == "[2001:db8::1]:443" {
			// Connects, but only after the fallback has won.
			time.Sleep(50 * time.Millisecond)
			c, _ := net.Pipe()
			loser <- c
			return c, nil
		}
		c, _ := net.Pipe()
		return c, nil
	}}
	d := &Dialer{Resolver: fakeResolver{"a.test": addrs("2001:db8::1", "203.0.113.5")}, Dial: f.dial, FallbackDelay: 5 * time.Millisecond}
	conn, ap, err := d.DialChecked(context.Background(), "a.test", 443, false)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if ap.Addr() != netip.MustParseAddr("203.0.113.5") {
		t.Fatalf("got %v", ap)
	}
	select {
	case c := <-loser:
		c.SetWriteDeadline(time.Now().Add(time.Second))
		if _, err := c.Write([]byte("x")); err == nil {
			t.Fatal("losing connection is still open")
		}
	case <-time.After(time.Second):
		t.Fatal("loser never connected")
	}

	// Primary fails at once: the fallback must not wait for a long delay.
	f = &fakeDial{behave: func(_ context.Context, addr string) (net.Conn, error) {
		if addr == "[2001:db8::1]:443" {
			return nil, errors.New("refused")
		}
		c, _ := net.Pipe()
		return c, nil
	}}
	d = &Dialer{Resolver: fakeResolver{"a.test": addrs("2001:db8::1", "203.0.113.5")}, Dial: f.dial, FallbackDelay: time.Minute}
	start := time.Now()
	conn2, _, err := d.DialChecked(context.Background(), "a.test", 443, false)
	if err != nil {
		t.Fatal(err)
	}
	conn2.Close()
	if time.Since(start) > 5*time.Second {
		t.Fatal("fallback waited for the delay")
	}
}

func TestResolverFor(t *testing.T) {
	addr := dnsFixture(t, map[string][]netip.Addr{
		"api.test": addrs("203.0.113.10", "2001:db8::10"),
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	got, err := ResolverFor(addr).LookupNetIP(ctx, "ip", "api.test")
	if err != nil {
		t.Fatal(err)
	}
	want := map[netip.Addr]bool{netip.MustParseAddr("203.0.113.10"): true, netip.MustParseAddr("2001:db8::10"): true}
	if len(got) != 2 || !want[got[0]] || !want[got[1]] {
		t.Fatalf("got %v", got)
	}
	if ResolverFor("") != Resolver(net.DefaultResolver) {
		t.Fatal(`ResolverFor("") is not the system resolver`)
	}
}

func TestDialErrors(t *testing.T) {
	d := &Dialer{Resolver: fakeResolver{}, Dial: (&fakeDial{}).dial}
	_, _, err := d.DialChecked(context.Background(), "nx.test", 443, false)
	var dns *DNSError
	if !errors.As(err, &dns) || dns.Host != "nx.test" {
		t.Fatalf("got %v, want *DNSError", err)
	}

	timeout := func(context.Context, string) (net.Conn, error) { return nil, os.ErrDeadlineExceeded }
	res := fakeResolver{"a.test": addrs("203.0.113.5", "203.0.113.6")}
	d = &Dialer{Resolver: res, Dial: (&fakeDial{behave: timeout}).dial}
	_, _, err = d.DialChecked(context.Background(), "a.test", 443, false)
	var de *DialError
	if !errors.As(err, &de) || !de.Timeout {
		t.Fatalf("got %v, want DialError{Timeout: true}", err)
	}
	if !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatal("DialError does not unwrap to the last error")
	}

	mixed := func(_ context.Context, addr string) (net.Conn, error) {
		if addr == "203.0.113.5:443" {
			return nil, errors.New("connection refused")
		}
		return nil, os.ErrDeadlineExceeded
	}
	d = &Dialer{Resolver: res, Dial: (&fakeDial{behave: mixed}).dial}
	_, _, err = d.DialChecked(context.Background(), "a.test", 443, false)
	if !errors.As(err, &de) || de.Timeout {
		t.Fatalf("got %v, want DialError{Timeout: false}", err)
	}
}

// A NAT64 answer is judged by the IPv4 address it embeds (spec §18.6): the
// metadata address behind 64:ff9b:: is refused even with allow_private, and a
// private one is refused without it.
func TestDialNAT64(t *testing.T) {
	f := &fakeDial{}
	d := &Dialer{Resolver: fakeResolver{"a.test": addrs("64:ff9b::a9fe:a9fe"), "b.test": addrs("64:ff9b::a00:1")}, Dial: f.dial}
	_, _, err := d.DialChecked(context.Background(), "a.test", 443, true)
	var ae *AddressError
	if !errors.As(err, &ae) || ae.Class != "link-local" {
		t.Fatalf("a.test: got %v, want link-local AddressError", err)
	}
	_, _, err = d.DialChecked(context.Background(), "b.test", 443, false)
	if !errors.As(err, &ae) || ae.Class != "private" {
		t.Fatalf("b.test: got %v, want private AddressError", err)
	}
	if len(f.calls()) != 0 {
		t.Fatalf("dialled %v", f.calls())
	}
}

// An IPv4-mapped answer is judged, and dialled, as the IPv4 address it
// carries (spec §7.2).
func TestDialIPv4Mapped(t *testing.T) {
	f := &fakeDial{}
	d := &Dialer{Resolver: fakeResolver{"a.test": addrs("::ffff:127.0.0.1")}, Dial: f.dial}
	_, _, err := d.DialChecked(context.Background(), "a.test", 443, true)
	var ae *AddressError
	if !errors.As(err, &ae) || ae.Class != "loopback" {
		t.Fatalf("got %v, want loopback AddressError", err)
	}
	if len(f.calls()) != 0 {
		t.Fatalf("dialled %v", f.calls())
	}

	f = &fakeDial{}
	d = &Dialer{Resolver: fakeResolver{"a.test": addrs("::ffff:203.0.113.5")}, Dial: f.dial}
	conn, _, err := d.DialChecked(context.Background(), "a.test", 443, false)
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
	if got := f.calls(); len(got) != 1 || got[0] != "203.0.113.5:443" {
		t.Fatalf("dialled %v, want exactly 203.0.113.5:443", got)
	}
}

type deadlineResolver struct{ deadline time.Time }

func (r *deadlineResolver) LookupNetIP(ctx context.Context, _, _ string) ([]netip.Addr, error) {
	r.deadline, _ = ctx.Deadline()
	return addrs("203.0.113.5"), nil
}

// Resolution has its own 5 s bound (spec §8.1).
func TestDialResolutionTimeout(t *testing.T) {
	r := &deadlineResolver{}
	d := &Dialer{Resolver: r, Dial: (&fakeDial{}).dial}
	conn, _, err := d.DialChecked(context.Background(), "a.test", 443, false)
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
	if r.deadline.IsZero() {
		t.Fatal("lookup context has no deadline")
	}
	if left := time.Until(r.deadline); left > 5*time.Second || left < 4*time.Second {
		t.Fatalf("lookup deadline %v away, want about 5 s", left)
	}
}

func TestDialBadPort(t *testing.T) {
	for _, port := range []int{0, -1, 65536} {
		r := &deadlineResolver{}
		f := &fakeDial{}
		d := &Dialer{Resolver: r, Dial: f.dial}
		if _, _, err := d.DialChecked(context.Background(), "a.test", port, false); err == nil {
			t.Errorf("port %d accepted", port)
		}
		if !r.deadline.IsZero() || len(f.calls()) != 0 {
			t.Errorf("port %d: resolved or dialled before refusing", port)
		}
	}
}
