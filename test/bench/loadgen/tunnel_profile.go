package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"strings"
	"sync"
	"time"
)

// The tunnel scenario (tunnel spec §14): what a tunnel adds to a direct
// connection. For each count of concurrent connections (1 and 1,000) the same
// load runs twice against an echo origin, once straight to it and once
// through a tunnel repo, and the record is the two side by side: throughput
// in MB/s, and the connect latency at p50 and p99, whose difference is what
// the tunnel adds. The "profile" of this scenario is its shape, these
// counts and the bytes each moves; there is no generated tree.

type tunnelOptions struct {
	Proxy  string // the tunnel listener, host:port
	Token  string
	Target string // host:port as the CONNECT names it
	Direct string // host:port of the origin, for the control leg
	Counts []int
	Bytes  int64 // echoed in all, split between a leg's connections
	Label  string
}

// legResult is one run of the load through one path.
type legResult struct {
	Opened, Failed int
	Connect        hist
	Wall           time.Duration
	Bytes          int64 // echoed payload, which crosses the path twice
	Errors         []string
}

// MBps is the echoed payload per second, in MB (10^6 bytes) as the spec
// words it.
func (r legResult) MBps() float64 {
	if r.Wall <= 0 {
		return 0
	}
	return float64(r.Bytes) / 1e6 / r.Wall.Seconds()
}

type tunnelLeg struct {
	Conns          int
	Direct, Tunnel legResult
}

type tunnelResults struct {
	Opts tunnelOptions
	Legs []tunnelLeg
}

func runTunnel(o tunnelOptions) (*tunnelResults, error) {
	if len(o.Counts) == 0 || o.Bytes <= 0 {
		return nil, errors.New("loadgen: tunnel: no counts or no bytes")
	}
	res := &tunnelResults{Opts: o}
	for _, n := range o.Counts {
		leg := tunnelLeg{Conns: n}
		var err error
		if leg.Direct, err = measureLeg(dialDirect(o.Direct), n, o.Bytes); err != nil {
			return nil, err
		}
		if leg.Tunnel, err = measureLeg(dialTunnel(o.Proxy, o.Token, o.Target), n, o.Bytes); err != nil {
			return nil, err
		}
		res.Legs = append(res.Legs, leg)
	}
	return res, nil
}

// singleSamples is how many sequential connects stand for the latency of one
// tunnel at a time: a p99 wants more than a handful.
const singleSamples = 300

// echoTimeout bounds one connection's echo.
const echoTimeout = 2 * time.Minute

// measureLeg opens n connections at once, times each open, then makes every
// one echo its share of total bytes at the same moment and times the whole.
// A single connection's latency is sampled by connecting singleSamples times
// one after the other first, since one sample has no p99.
func measureLeg(d dialer, n int, total int64) (legResult, error) {
	var r legResult
	fail := func(err error) {
		r.Failed++
		if len(r.Errors) < 5 {
			r.Errors = append(r.Errors, err.Error())
		}
	}
	if n == 1 {
		for range singleSamples {
			t0 := time.Now()
			c, err := d()
			if err != nil {
				fail(err)
				continue
			}
			r.Connect.add(time.Since(t0))
			c.Close()
		}
	}
	conns := make([]net.Conn, n)
	var mu sync.Mutex
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			t0 := time.Now()
			c, err := d()
			el := time.Since(t0)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				fail(err)
				return
			}
			conns[i] = c
			r.Opened++
			if n > 1 {
				r.Connect.add(el)
			}
		}()
	}
	wg.Wait()
	if n == 1 {
		// The sequential samples were the connects; the one held open
		// carries the throughput, and counts as the leg's connection.
		r.Failed = 0
	}
	if r.Opened == 0 {
		return r, fmt.Errorf("loadgen: tunnel: no connection opened (%d failed: %v)", r.Failed, r.Errors)
	}
	share := total / int64(r.Opened)
	start := time.Now()
	for _, c := range conns {
		if c == nil {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer c.Close()
			// A stuck tunnel is a failed one in the record, not a run that
			// never ends.
			c.SetDeadline(time.Now().Add(echoTimeout))
			got, err := echo(c, share)
			mu.Lock()
			defer mu.Unlock()
			r.Bytes += got
			if err != nil {
				fail(err)
			}
		}()
	}
	wg.Wait()
	r.Wall = time.Since(start)
	return r, nil
}

// echo writes size bytes and reads them back, concurrently so that neither
// side's buffer fills, and returns what came back.
func echo(c net.Conn, size int64) (int64, error) {
	werr := make(chan error, 1)
	go func() {
		buf := make([]byte, 64<<10)
		var err error
		for left := size; left > 0 && err == nil; {
			_, err = c.Write(buf[:min(int64(len(buf)), left)])
			left -= int64(len(buf))
		}
		werr <- err
	}()
	got, rerr := io.CopyN(io.Discard, c, size)
	if rerr != nil {
		c.Close() // unblocks the writer
	}
	if err := <-werr; err != nil && rerr == nil {
		rerr = err
	}
	return got, rerr
}

func (r *tunnelResults) Markdown() string {
	var b strings.Builder
	o := r.Opts
	fmt.Fprintf(&b, "- tunnel listener `%s`, target `%s` (an echo origin; the direct leg connects to `%s`), %s\n", o.Proxy, o.Target, o.Direct, o.Label)
	fmt.Fprintf(&b, "- %s echoed per leg, split between its connections; each byte crosses the path twice, and the figure is the payload per second\n\n", human(float64(o.Bytes)))
	b.WriteString("| connections | direct MB/s | tunnel MB/s | tunnel / direct | direct connect p50 | direct connect p99 | tunnel connect p50 | tunnel connect p99 | added p50 | added p99 | failed (direct / tunnel) |\n")
	b.WriteString("|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|\n")
	for _, l := range r.Legs {
		d, t := l.Direct, l.Tunnel
		ratio := "n/a"
		if d.MBps() > 0 {
			ratio = fmt.Sprintf("%.0f %%", t.MBps()/d.MBps()*100)
		}
		fmt.Fprintf(&b, "| %d | %.1f | %.1f | %s | %s | %s | %s | %s | %s | %s | %d / %d |\n", l.Conns,
			d.MBps(), t.MBps(), ratio,
			ms(d.Connect.quantile(0.5)), ms(d.Connect.quantile(0.99)),
			ms(t.Connect.quantile(0.5)), ms(t.Connect.quantile(0.99)),
			ms(t.Connect.quantile(0.5)-d.Connect.quantile(0.5)), ms(t.Connect.quantile(0.99)-d.Connect.quantile(0.99)),
			d.Failed, t.Failed)
	}
	for _, l := range r.Legs {
		for name, x := range map[string]legResult{"direct": l.Direct, "tunnel": l.Tunnel} {
			for _, e := range x.Errors {
				fmt.Fprintf(&b, "- %d connections, %s: %s\n", l.Conns, name, e)
			}
		}
	}
	return b.String()
}

func tunnelCmd(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("tunnel", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		proxy  = fs.String("proxy", "127.0.0.1:3128", "the tunnel listener, host:port")
		target = fs.String("target", "origin.bench.test:9443", "the host:port the CONNECT names (a host of the tunnel repo)")
		direct = fs.String("direct", "", "host:port of the origin for the control leg (the address `loadgen tunnel-origin` prints)")
		counts = fs.String("counts", "1,1000", "concurrent connections of each leg, comma separated")
		size   = fs.String("bytes", "256MiB", "payload echoed per leg, split between its connections")
		label  = fs.String("label", "loopback", "what the record says about where this ran")
		out    = fs.String("out", "", "write the markdown here as well")
	)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return errFlags
	}
	n, err := parseSize(*size)
	if err != nil {
		return fmt.Errorf("loadgen: tunnel: --bytes: %w", err)
	}
	var cs []int
	for _, f := range strings.Split(*counts, ",") {
		var c int
		if _, err := fmt.Sscanf(strings.TrimSpace(f), "%d", &c); err != nil || c < 1 {
			return fmt.Errorf("loadgen: tunnel: --counts: %q is not a count", f)
		}
		cs = append(cs, c)
	}
	token := os.Getenv(tokenEnv)
	if token == "" {
		return fmt.Errorf("loadgen: tunnel: %s is empty: the tunnel needs a token", tokenEnv)
	}
	if *direct == "" {
		return errors.New("loadgen: tunnel: --direct is required")
	}
	res, err := runTunnel(tunnelOptions{Proxy: *proxy, Token: token, Target: *target, Direct: *direct, Counts: cs, Bytes: n, Label: *label})
	if err != nil {
		return err
	}
	md := res.Markdown()
	fmt.Fprint(stdout, md)
	if *out != "" {
		return os.WriteFile(*out, []byte(md), 0o644)
	}
	return nil
}

// tunnelOriginCmd serves the scenario's two fixtures until SIGINT or SIGTERM:
// the echo origin, on a private address of this machine since a tunnel
// refuses loopback (tunnel spec §7.2), and the resolver that names it.
func tunnelOriginCmd(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("tunnel-origin", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		addr = fs.String("addr", "", "private IPv4 address to listen on (default: this machine's first 10/8, 172.16/12, 192.168/16 or 100.64/10 address)")
		port = fs.Int("port", 19443, "the echo origin's port")
		name = fs.String("name", "origin.bench.test", "the name the resolver answers for the origin")
		dns  = fs.String("dns", "127.0.0.1:19053", "UDP address the resolver listens on (tunnel.resolver)")
	)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return errFlags
	}
	ip, err := privateAddr(*addr)
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", net.JoinHostPort(ip.String(), fmt.Sprint(*port)))
	if err != nil {
		return fmt.Errorf("loadgen: tunnel-origin: %w", err)
	}
	pc, err := net.ListenPacket("udp", *dns)
	if err != nil {
		return fmt.Errorf("loadgen: tunnel-origin: %w", err)
	}
	go serveEcho(ln)
	go serveZone(pc, map[string]netip.Addr{*name: ip})
	// One line the script reads: the origin the control leg connects to.
	fmt.Fprintf(stdout, "origin %s\n", ln.Addr())
	waitForSignal()
	ln.Close()
	pc.Close()
	return nil
}

// privateAddr is the address the origin takes: given, or the first of this
// machine's that a tunnel repo with allow_private may reach.
func privateAddr(given string) (netip.Addr, error) {
	if given != "" {
		a, err := netip.ParseAddr(given)
		if err != nil || !a.Is4() {
			return netip.Addr{}, fmt.Errorf("loadgen: tunnel-origin: --addr %q is not an IPv4 address", given)
		}
		return a, nil
	}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return netip.Addr{}, err
	}
	for _, a := range addrs {
		ipn, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		ip, _ := netip.AddrFromSlice(ipn.IP)
		ip = ip.Unmap()
		if ip.Is4() && (ip.IsPrivate() || netip.MustParsePrefix("100.64.0.0/10").Contains(ip)) {
			return ip, nil
		}
	}
	return netip.Addr{}, errors.New("loadgen: tunnel-origin: no private IPv4 address on this machine; give --addr")
}
