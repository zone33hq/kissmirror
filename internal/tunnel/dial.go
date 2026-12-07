package tunnel

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"time"
)

// Resolver is what the dialler needs of a DNS resolver; *net.Resolver
// satisfies it, and tests supply a map.
type Resolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

// Dialer connects to a tunnel host while keeping the address that was
// checked and the address that is dialled the same (spec §7.1). Zero
// values: net.DefaultResolver, a net.Dialer with keep-alive, a 10 s connect
// timeout per attempt, a 300 ms fallback delay.
type Dialer struct {
	Resolver      Resolver
	Dial          func(ctx context.Context, network, addr string) (net.Conn, error)
	Timeout       time.Duration
	FallbackDelay time.Duration
}

// resolveTimeout bounds the lookup on its own, apart from the connect
// timeout (spec §8.1).
const resolveTimeout = 5 * time.Second

// DNSError is a name that did not resolve (spec §7.3, 502 dns_error).
type DNSError struct {
	Host string
	Err  error
}

func (e *DNSError) Error() string { return fmt.Sprintf("resolving %s: %v", e.Host, e.Err) }
func (e *DNSError) Unwrap() error { return e.Err }

// DialError is every allowed attempt failing (spec §7.3, 502 or 504 when
// Timeout). Err is the last underlying error, for the server's log.
type DialError struct {
	Host    string
	Timeout bool
	Err     error
}

func (e *DialError) Error() string { return fmt.Sprintf("connecting to %s: %v", e.Host, e.Err) }
func (e *DialError) Unwrap() error { return e.Err }

// ResolverFor returns the resolver for tunnel hosts: the system's for "",
// otherwise one that asks the DNS server at addr (host:port, spec ruling
// 12), over whichever of udp or tcp Go chooses, whatever server the system
// configuration names.
func ResolverFor(addr string) Resolver {
	if addr == "" {
		return net.DefaultResolver
	}
	return &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, addr)
		},
	}
}

// DialChecked resolves host, refuses the addresses of the classes spec §7.2
// refuses (private ones only when allowPrivate is false), and connects to
// the accepted ones. Only an IP literal is ever handed to Dial, so the
// address that was checked is the address that is dialled and a refused one
// is never dialled. It returns *AddressError when every address is
// refused, *DNSError when the lookup fails, *DialError when every attempt
// fails.
func (d *Dialer) DialChecked(ctx context.Context, host string, port int, allowPrivate bool) (net.Conn, netip.AddrPort, error) {
	if port < 1 || port > 65535 {
		return nil, netip.AddrPort{}, fmt.Errorf("invalid port %d", port)
	}
	res := d.Resolver
	if res == nil {
		res = net.DefaultResolver
	}
	lctx, cancel := context.WithTimeout(ctx, resolveTimeout)
	found, err := res.LookupNetIP(lctx, "ip", host)
	cancel()
	if err != nil {
		return nil, netip.AddrPort{}, &DNSError{Host: host, Err: err}
	}
	if len(found) == 0 {
		return nil, netip.AddrPort{}, &DNSError{Host: host, Err: errors.New("no addresses")}
	}

	var first, second []netip.Addr
	var refused *AddressError
	for _, a := range found {
		a = a.Unmap().WithZone("")
		class, private := Classify(a)
		if class != "" && !(private && allowPrivate) {
			if refused == nil {
				refused = &AddressError{Host: host, Addr: a, Class: class}
			}
			continue
		}
		// The family of the first accepted address is the primary one, as
		// in Go's dialParallel; each family keeps the resolver's order.
		if len(first) == 0 || a.Is4() == first[0].Is4() {
			first = append(first, a)
		} else {
			second = append(second, a)
		}
	}
	if len(first) == 0 {
		return nil, netip.AddrPort{}, refused
	}

	dial := d.Dial
	if dial == nil {
		dial = (&net.Dialer{KeepAlive: 15 * time.Second}).DialContext
	}
	timeout := d.Timeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	delay := d.FallbackDelay
	if delay <= 0 {
		delay = 300 * time.Millisecond
	}

	type outcome struct {
		conn     net.Conn
		ap       netip.AddrPort
		err      error // last error when conn is nil
		attempts int
		timeouts int
	}
	// sequence tries addrs one after the other, each with its own timeout.
	sequence := func(ctx context.Context, addrs []netip.Addr) outcome {
		var o outcome
		for _, a := range addrs {
			if ctx.Err() != nil {
				break
			}
			ap := netip.AddrPortFrom(a, uint16(port))
			actx, acancel := context.WithTimeout(ctx, timeout)
			c, err := dial(actx, "tcp", ap.String())
			acancel()
			if err == nil {
				o.conn, o.ap = c, ap
				return o
			}
			o.attempts++
			o.err = err
			if isTimeout(err) {
				o.timeouts++
			}
		}
		return o
	}

	// Go races only for a hostname; this dials literals, so the race is
	// written here: the fallback family starts after FallbackDelay, or at
	// once when the primary has failed everything; the first connection wins
	// and the other attempt is cancelled and, if it connected anyway, closed.
	rctx, rcancel := context.WithCancel(ctx)
	defer rcancel()
	results := make(chan outcome, 2)
	running := 1
	go func() { results <- sequence(rctx, first) }()
	startFallback := func() {
		running++
		go func() { results <- sequence(rctx, second) }()
	}
	var timer <-chan time.Time
	if len(second) > 0 {
		t := time.NewTimer(delay)
		defer t.Stop()
		timer = t.C
	}

	var winner *outcome
	var attempts, timeouts int
	var last error
	for running > 0 {
		select {
		case <-timer:
			timer = nil
			startFallback()
		case o := <-results:
			running--
			if o.conn != nil {
				if winner == nil {
					w := o
					winner = &w
					rcancel()
				} else {
					o.conn.Close()
				}
				continue
			}
			attempts += o.attempts
			timeouts += o.timeouts
			if o.err != nil {
				last = o.err
			}
			if timer != nil && winner == nil {
				// The primary is spent: no reason to wait for the delay.
				timer = nil
				startFallback()
			}
		}
	}
	if winner != nil {
		return winner.conn, winner.ap, nil
	}
	if last == nil {
		last = ctx.Err()
	}
	return nil, netip.AddrPort{}, &DialError{Host: host, Timeout: attempts > 0 && timeouts == attempts, Err: last}
}

func isTimeout(err error) bool {
	var ne net.Error
	return errors.Is(err, os.ErrDeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout())
}
