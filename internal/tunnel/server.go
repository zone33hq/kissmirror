package tunnel

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/zone33hq/kissmirror/internal/audit"
	"github.com/zone33hq/kissmirror/internal/auth"
	"github.com/zone33hq/kissmirror/internal/authz"
	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/limiter"
	"github.com/zone33hq/kissmirror/internal/metrics"
)

// Auditor is what the server records in the audit log; *authz.Service
// satisfies it.
type Auditor interface {
	TunnelRefused(c authz.Caller, repo *config.Repo, host string, port int, result string)
	AuthFailed(c authz.Caller, repo string, err error)
}

// Record is one ended tunnel or one refusal (spec §9.1): what the request
// log line, the metrics and Options.Observe are made of. Repo is empty when
// no repo was chosen (denied_host, a request that was not a CONNECT); Host
// and Port are empty when the target was not a valid host and port, since
// that text is the client's. Addr is the address connected to. Status 0 is
// a connection left unanswered: client_gone, or shutdown when CloseAll
// ended it.
type Record struct {
	Repo, Host   string
	Port         int
	Addr         netip.AddrPort
	Status       int
	Result       string
	In, Out      int64
	Duration     time.Duration
	Client       netip.Addr
	Actor, Token string
}

// Options are what a Server is built from. Config, Authz and Dialer are
// required in practice; a nil Audit, Limiter, Events, Observe or Opened is
// skipped, a nil Registry is a private one, a nil Logger discards, a nil
// Now is time.Now.
type Options struct {
	Config   *config.Config
	Authz    Authorizer
	Audit    Auditor
	Limiter  *limiter.Limiter
	Dialer   *Dialer
	Registry *metrics.Registry
	Events   *metrics.Events
	Logger   *slog.Logger
	Observe  func(Record)
	// Opened is called with the repo when a tunnel is admitted and opened,
	// before any byte is relayed: the card counts tunnels when they open,
	// not when they end (spec §19.2).
	Opened func(repo string)
	Now    func() time.Time
}

// The fixed bounds of spec §5.3 and §8.1.
const (
	maxHeaderBytes       = 16 << 10
	defaultHeaderTimeout = 10 * time.Second
	// answerTimeout bounds the write of an answer: a client that does not
	// read even a few hundred bytes must not hold a goroutine.
	answerTimeout = 10 * time.Second
	// lingerTime is how long a refused connection is drained after the
	// answer, so that bytes the client sent and we never read do not turn
	// the close into a reset that destroys the answer before it is read
	// (net/http's closeWriteAndWait does the same).
	lingerTime = 500 * time.Millisecond
	// boundEventEvery is §8.2's "once per hour while a bound is being hit".
	boundEventEvery = time.Hour
	// keepAlive is the period of TCP keep-alive on client conns (§5.4), as
	// the dialler's on destination conns.
	keepAlive = 15 * time.Second
	// maxWatched bounds what the client may send while its tunnel is being
	// dialled: those bytes are kept to be forwarded once it opens.
	maxWatched = 16 << 10
)

// durationBuckets are the request buckets and then up to a day (spec
// §18.8): tunnels last minutes to hours, which the request buckets, ending at
// a minute, would put in +Inf.
var durationBuckets = append(slices.Clone(metrics.DurationBuckets), 300, 900, 3600, 14400, 86400)

// Server is the tunnel listener (spec §5): it reads a CONNECT's request
// line and headers itself, decides (§6), dials (§7) and relays (§5.4), and
// logs, counts and audits each tunnel and each refusal (§9). It is not an
// http.Server: net/http would read and answer things this listener must not
// serve, and would hide the bytes a client pipelines after its headers.
type Server struct {
	o             Options
	cfg           *config.Config
	bounds        *Bounds
	idle          time.Duration
	logMode       string
	headerTimeout time.Duration // unexported so that tests can shorten it

	requests *metrics.Counter
	open     *metrics.Gauge
	bytes    *metrics.Counter
	duration *metrics.Histogram

	// ctx is the parent of every dial and limiter wait: CloseAll cancels it.
	ctx    context.Context
	cancel context.CancelFunc

	mu      sync.Mutex
	ln      net.Listener
	stopped bool
	closed  bool // CloseAll ran: a conn added later is closed at once
	conns   map[net.Conn]struct{}
	// active counts the client connections being served; idleCh is closed
	// when it drops to 0 while Wait waits. A counter under mu rather than
	// a WaitGroup: Serve may admit a connection while Wait already waits.
	active   int
	idleCh   chan struct{}
	lastWarn map[string]time.Time // per bound, for the hourly event
}

// New builds a server for o.Config's tunnel block and tunnel repos. Every
// metric series of every tunnel repo starts at 0, so that a repo with no
// traffic yet is a 0 in a graph rather than a gap.
func New(o Options) *Server {
	if o.Registry == nil {
		o.Registry = metrics.NewRegistry()
	}
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Dialer == nil {
		o.Dialer = &Dialer{Resolver: ResolverFor(o.Config.Tunnel.Resolver)}
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &Server{
		o:             o,
		cfg:           o.Config,
		bounds:        NewBounds(o.Config.Tunnel.MaxTunnels, o.Config.Tunnel.MaxTunnelsPerClient),
		idle:          time.Duration(o.Config.Tunnel.IdleTimeout),
		logMode:       o.Config.Log.Requests,
		headerTimeout: defaultHeaderTimeout,
		ctx:           ctx,
		cancel:        cancel,
		conns:         map[net.Conn]struct{}{},
		lastWarn:      map[string]time.Time{},
		// The names and labels of spec §9.3. No label carries a host name:
		// a refused host is client input, and would let a client grow the
		// series without bound.
		requests: o.Registry.Counter("kissmirror_tunnel_requests_total", "CONNECT requests on the tunnel listener, by the repo they were attributed to and their result.", "repo", "result"),
		open:     o.Registry.Gauge("kissmirror_tunnels_open", "Tunnels relaying now.", "repo"),
		bytes:    o.Registry.Counter("kissmirror_tunnel_bytes_total", "Bytes relayed by ended tunnels; in is client to destination.", "repo", "direction"),
		duration: o.Registry.Histogram("kissmirror_tunnel_duration_seconds", "How long ended tunnels lasted.", durationBuckets, "repo"),
	}
	for _, r := range o.Config.TunnelRepos() {
		s.requests.Add(0, r.Name, "tunnel")
		s.open.Add(0, r.Name)
		s.bytes.Add(0, r.Name, "in")
		s.bytes.Add(0, r.Name, "out")
	}
	return s
}

// Serve accepts connections on ln until StopAccepting, then returns
// net.ErrClosed. A failure to accept that is not the listener's closing
// (out of file descriptors) is retried after a growing pause, as
// http.Server does, rather than ending the listener.
func (s *Server) Serve(ln net.Listener) error {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		ln.Close()
		return net.ErrClosed
	}
	s.ln = ln
	s.mu.Unlock()

	var pause time.Duration
	for {
		conn, err := ln.Accept()
		if err != nil {
			s.mu.Lock()
			stopped := s.stopped
			s.mu.Unlock()
			if stopped || errors.Is(err, net.ErrClosed) {
				return net.ErrClosed
			}
			pause = min(max(2*pause, 5*time.Millisecond), time.Second)
			s.o.Logger.Warn("tunnel listener: accept failed", "err", err, "retry_in", pause)
			time.Sleep(pause)
			continue
		}
		pause = 0
		if !s.addConn(conn, true) {
			continue
		}
		go s.handle(conn)
	}
}

// StopAccepting closes the listener (spec §8.3): open tunnels keep relaying.
func (s *Server) StopAccepting() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopped = true
	if s.ln != nil {
		s.ln.Close()
	}
}

// CloseAll closes every open tunnel and every connection in progress now,
// and cancels the dials and waits in progress (the second signal of §8.3).
func (s *Server) CloseAll() {
	s.cancel()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	for c := range s.conns {
		c.Close()
	}
}

// Wait returns nil once every connection has ended, or ctx's error.
func (s *Server) Wait(ctx context.Context) error {
	s.mu.Lock()
	if s.active == 0 {
		s.mu.Unlock()
		return nil
	}
	if s.idleCh == nil {
		s.idleCh = make(chan struct{})
	}
	idle := s.idleCh
	s.mu.Unlock()
	select {
	case <-idle:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Open lists the tunnels relaying now, oldest first (`tunnel ls`, §9.4).
func (s *Server) Open() []Open { return s.bounds.List() }

// OpenCount is the number of tunnels open through repo (the dashboard's).
func (s *Server) OpenCount(repo string) int { return s.bounds.Count(repo) }

// addConn registers a conn for CloseAll, and a client conn for Wait too;
// false, with the conn closed, once CloseAll has run.
func (s *Server) addConn(c net.Conn, client bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		c.Close()
		return false
	}
	s.conns[c] = struct{}{}
	if client {
		s.active++
	}
	return true
}

func (s *Server) dropConn(c net.Conn, client bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.conns, c)
	if client {
		if s.active--; s.active == 0 && s.idleCh != nil {
			close(s.idleCh)
			s.idleCh = nil
		}
	}
}

// handle serves one connection: one CONNECT, then a tunnel or a refusal.
func (s *Server) handle(conn net.Conn) {
	// Registered first, so it runs last: a panic on the tunnel path ends
	// this connection, not the process, which also serves the mirrors
	// (tunnel spec §5, the listener inside serve). The deferred calls below
	// have run by then: the conn is closed, its slot released, its tunnel
	// untracked.
	defer func() {
		if v := recover(); v != nil {
			s.o.Logger.Error("tunnel listener: panic serving a connection", "panic", fmt.Sprint(v), "stack", string(debug.Stack()))
		}
	}()
	defer s.dropConn(conn, true)
	defer conn.Close()
	// A refused connection is drained a moment before it is closed, after
	// its answer and its record (see linger).
	answered := false
	defer func() {
		if answered {
			linger(conn)
		}
	}()
	answer := func(status int, line string, hdr []string) {
		answered = s.answer(conn, status, line, hdr)
	}
	start := s.o.Now()
	setKeepAlive(conn)
	// The TCP peer, never a header: trusted_proxies and X-Forwarded-For are
	// not consulted here (§6.1).
	rec := Record{Client: peerAddr(conn)}
	done := func(status int, result string) {
		rec.Status, rec.Result, rec.Duration = status, result, s.o.Now().Sub(start)
		s.record(rec)
	}

	// §5.3: only the request line and headers, at most 16 KiB, within 10 s.
	// The limit is on the reader, so a client cannot make us buffer more by
	// sending a long line; bytes past the header block are the tunnel's.
	conn.SetReadDeadline(time.Now().Add(s.headerTimeout))
	br := bufio.NewReaderSize(io.LimitReader(conn, maxHeaderBytes), 4096)
	req, err := http.ReadRequest(br)
	if err != nil {
		if errors.Is(err, io.EOF) {
			// Connected and closed without a byte: a port probe, a load
			// balancer's check. Nothing to answer, nothing worth a line.
			return
		}
		// Too long, too slow, or not HTTP. The answer is ours alone: the
		// client's text never reaches it.
		answer(400, "the request could not be read as an HTTP CONNECT", nil)
		done(400, "bad_request")
		return
	}
	conn.SetReadDeadline(time.Time{})
	// What the client sent after its headers, already read into br: the
	// start of the tunnel (§5.3).
	pre, _ := br.Peek(br.Buffered())
	pre = append([]byte(nil), pre...)

	if req.Method != http.MethodConnect {
		answer(405, "this listener only opens HTTPS tunnels (CONNECT); plain HTTP is not proxied", []string{"Allow: CONNECT"})
		done(405, "bad_request")
		return
	}
	// The target is the request line's authority, never the Host header,
	// which ReadRequest would fall back to for a target that is a path.
	host, port, ok := splitTarget(req.URL.Host)
	if !ok {
		answer(400, badTarget, nil)
		done(400, "bad_request")
		return
	}
	d := Decide(s.ctx, s.cfg, s.o.Authz, Request{
		Host: host, Port: port, ProxyAuthorization: req.Header.Values("Proxy-Authorization"), Client: rec.Client,
	})
	if d.Result == "bad_request" {
		answer(d.Status, d.Message, nil)
		done(d.Status, d.Result)
		return
	}
	// From here host and port are a valid name and port (Decide checked),
	// safe to log and to echo.
	rec.Host, rec.Port = host, port
	hostPort := host + ":" + strconv.Itoa(port)
	if d.Principal.Name != "" {
		rec.Actor, rec.Token = d.Principal.Name, d.Principal.TokenID
	}
	// The repo a refusal is attributed to: nil for denied_host, otherwise
	// the chosen repo or, for a refusal of a listed host, the first
	// candidate, in the logs and the audit record alike. The metric label
	// is a repo name from the configuration, never client text, and the
	// audit record is keyed on that repo's matching entry (spec §18.7).
	var attributed *config.Repo
	if d.Repo != nil {
		attributed = d.Repo
	} else if d.Result != "denied_host" && len(d.Candidates) > 0 {
		attributed = d.Candidates[0]
	}
	if attributed != nil {
		rec.Repo = attributed.Name
	}
	caller := authz.Caller{Principal: d.Principal, Via: audit.ViaAPI, IP: rec.Client.String()}
	if caller.Principal.Name == "" {
		caller.Principal = auth.Anonymous
	}
	refuse := func(status int, result, msg string, hdr []string) {
		answer(status, msg, hdr)
		if s.o.Audit != nil {
			s.o.Audit.TunnelRefused(caller, attributed, host, port, result)
		}
		done(status, result)
	}

	switch d.Result {
	case "":
	case "auth_failed":
		// Failed credentials count toward the per-address limiter of auth
		// spec §6.2 (§6.2), exactly as the main listener's hold: the wait
		// comes before the answer, which is what slows a client trying
		// tokens. A limited attempt is a 429 and a count, not audited, so
		// that a flood writes nothing more once it is queued out.
		if s.o.Limiter != nil {
			w := s.watch(conn)
			err := s.o.Limiter.Hold(w.ctx, caller.IP, "")
			s.o.Limiter.Failed(caller.IP, "")
			// What the client sent while it waited is dropped: this path
			// always ends in a refusal, so there is no tunnel to forward it to.
			w.stop()
			switch {
			case errors.Is(err, limiter.ErrTooManyAttempts):
				answer(429, "too many failed credentials from this address; retry later", []string{"Retry-After: 10"})
				done(429, "auth_limited")
				return
			case err != nil && s.ctx.Err() != nil:
				done(0, "shutdown")
				return
			case err != nil:
				// The client left while it waited: nobody reads the answer.
				done(0, "client_gone")
				return
			}
		}
		answer(d.Status, d.Message, []string{`Proxy-Authenticate: Basic realm="KissMirror"`})
		if s.o.Audit != nil {
			s.o.Audit.AuthFailed(caller, rec.Repo, d.CredErr)
		}
		done(d.Status, d.Result)
		return
	case "auth_required":
		refuse(d.Status, d.Result, d.Message, []string{`Proxy-Authenticate: Basic realm="KissMirror"`})
		return
	default:
		refuse(d.Status, d.Result, d.Message, nil)
		return
	}
	if s.o.Limiter != nil && caller.Principal.Kind != auth.KindAnonymous {
		// It forgives the address's failed tokens only, never its failed
		// sign-ins to the admin UI, which are counted per account.
		s.o.Limiter.Succeeded(caller.IP, "")
	}

	// §8.2: the slot is taken before the dial, so that a flood of CONNECTs
	// to a black hole cannot pile up dials. A limit is not audited: it is
	// load, not a decision about who may go where.
	release, bound := s.bounds.admit(rec.Client)
	if bound != "" {
		answer(503, "too many open tunnels; retry later", []string{"Retry-After: 1"})
		s.noteBound(bound, rec.Repo, rec.Client)
		done(503, "limit")
		return
	}
	defer release()

	// While the dial runs, the client is watched: one that leaves cancels
	// the dial and frees its slot; bytes it sends meanwhile are kept.
	w := s.watch(conn)
	dest, addr, err := s.o.Dialer.DialChecked(w.ctx, host, port, d.Repo.AllowPrivate)
	sent, gone := w.stop()
	if err != nil {
		// CloseAll cancelled the dial (§8.3): the destination did not fail,
		// so this is neither answered nor audited as a dial_error. Checked
		// first, since CloseAll also closes the client, which looks gone.
		if s.ctx.Err() != nil {
			done(0, "shutdown")
			return
		}
		if gone {
			done(0, "client_gone")
			return
		}
		var ae *AddressError
		var de *DNSError
		var dle *DialError
		switch {
		case errors.As(err, &ae):
			refuse(403, "denied_address", ae.Error(), nil)
		case errors.As(err, &de):
			refuse(502, "dns_error", host+" does not resolve", nil)
		case errors.As(err, &dle) && dle.Timeout:
			refuse(504, "dial_error", "every connection attempt to "+hostPort+" timed out", nil)
		default:
			refuse(502, "dial_error", "no address of "+host+" accepted a connection on port "+strconv.Itoa(port), nil)
		}
		return
	}
	// Closed on every path from here, the early returns included.
	defer dest.Close()
	if !s.addConn(dest, false) {
		// Only CloseAll makes addConn refuse: the dial won a race the drain
		// had already ended (§8.3), which is a shutdown, not a client that
		// left.
		done(0, "shutdown")
		return
	}
	defer s.dropConn(dest, false)
	if gone {
		done(0, "client_gone")
		return
	}
	rec.Addr = addr

	conn.SetWriteDeadline(time.Now().Add(answerTimeout))
	if _, err := io.WriteString(conn, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		done(0, "client_gone")
		return
	}
	conn.SetWriteDeadline(time.Time{})

	// Built whole before Track: Track's Open must not change afterwards.
	counters := &Counters{}
	untrack := s.bounds.Track(&Open{
		Repo: rec.Repo, Host: host, Port: port, Addr: addr, Actor: rec.Actor, Token: rec.Token,
		Client: rec.Client, Since: s.o.Now(), Counters: counters,
	})
	s.open.Add(1, rec.Repo)
	if s.o.Opened != nil {
		s.o.Opened(rec.Repo)
	}
	// Once, and deferred too: a panic in the relay must not leave the
	// tunnel listed nor the gauge up.
	closed := sync.OnceFunc(func() { untrack(); s.open.Add(-1, rec.Repo) })
	defer closed()
	early := append(pre, sent...)
	if len(early) > 0 {
		n, err := dest.Write(early)
		counters.In.Add(int64(n))
		if err != nil {
			conn.Close()
			dest.Close()
		}
	}
	err = Relay(conn, dest, s.idle, counters)
	if errors.Is(err, ErrIdle) {
		s.o.Logger.Debug("tunnel idle", "repo", rec.Repo, "host", host, "client", rec.Client.String())
	}
	closed()
	rec.In, rec.Out = counters.In.Load(), counters.Out.Load()
	done(200, "tunnel")
}

const badTarget = "the CONNECT target must be a host name and a port"

// splitTarget reads the authority form "host:port". A port is decimal
// digits only (strconv would take "+443"); the range and the host's grammar
// are Decide's checks.
func splitTarget(target string) (host string, port int, ok bool) {
	h, p, err := net.SplitHostPort(target)
	if err != nil || h == "" || p == "" || len(p) > 5 || strings.Trim(p, "0123456789") != "" {
		return "", 0, false
	}
	if _, err := netip.ParseAddr(h); err == nil {
		// The host is resolved by KissMirror, never by the client (§7.1).
		return "", 0, false
	}
	port, _ = strconv.Atoi(p)
	return strings.ToLower(h), port, true
}

// answer writes a refusal by hand, one line of text: never the client's
// text. It reports whether the answer was written.
func (s *Server) answer(conn net.Conn, status int, line string, hdr []string) bool {
	var b strings.Builder
	fmt.Fprintf(&b, "HTTP/1.1 %d %s\r\nContent-Type: text/plain; charset=utf-8\r\nConnection: close\r\nContent-Length: %d\r\n",
		status, http.StatusText(status), len(line)+1)
	for _, h := range hdr {
		b.WriteString(h + "\r\n")
	}
	b.WriteString("\r\n" + line + "\n")
	conn.SetWriteDeadline(time.Now().Add(answerTimeout))
	_, err := io.WriteString(conn, b.String())
	return err == nil
}

// linger closes the write side of an answered conn and drains what the
// client may still send for a moment, so that bytes we never read do not
// turn the close into a reset that destroys the answer before it is read.
func linger(conn net.Conn) {
	if cw, ok := conn.(closeWriter); ok {
		_ = cw.CloseWrite()
	}
	_ = conn.SetReadDeadline(time.Now().Add(lingerTime))
	_, _ = io.CopyN(io.Discard, conn, 64<<10)
}

// record logs, counts and reports one Record.
func (s *Server) record(r Record) {
	s.requests.Inc(r.Repo, r.Result)
	if r.Result == "tunnel" {
		s.bytes.Add(uint64(r.In), r.Repo, "in")
		s.bytes.Add(uint64(r.Out), r.Repo, "out")
		s.duration.Observe(r.Duration.Seconds(), r.Repo)
	}
	if s.o.Observe != nil {
		// Last, whatever the log mode: a watcher of Observe sees a record
		// whose line, when there is one, is already written.
		defer s.o.Observe(r)
	}
	// log.requests (§9.1): "errors" keeps refusals and failures; the lines
	// of opened tunnels are the record of what the network reached, which
	// is why "all" is the default.
	switch s.logMode {
	case config.LogRequestsNone:
		return
	case config.LogRequestsErrors:
		if r.Result == "tunnel" {
			return
		}
	}
	var attrs []any
	if r.Repo != "" {
		attrs = append(attrs, "repo", r.Repo)
	}
	if r.Host != "" {
		attrs = append(attrs, "host", r.Host, "port", r.Port)
	}
	if r.Addr.IsValid() {
		attrs = append(attrs, "address", r.Addr.String())
	}
	attrs = append(attrs,
		"status", r.Status,
		"result", r.Result,
		"bytes_in", r.In,
		"bytes_out", r.Out,
		"duration_ms", float64(r.Duration.Microseconds())/1000,
		"client", r.Client.String(),
	)
	if r.Actor != "" {
		attrs = append(attrs, "actor", r.Actor)
	}
	if r.Token != "" {
		attrs = append(attrs, "token", r.Token)
	}
	s.o.Logger.Info("request", attrs...)
}

// noteBound announces a bound being hit, at most once an hour per bound
// (§8.2), on the model of the upstream client's noteRateLimit.
func (s *Server) noteBound(bound, repo string, client netip.Addr) {
	now := s.o.Now()
	s.mu.Lock()
	last := s.lastWarn[bound]
	say := last.IsZero() || now.Sub(last) >= boundEventEvery
	if say {
		s.lastWarn[bound] = now
	}
	s.mu.Unlock()
	if !say || s.o.Events == nil {
		return
	}
	msg := fmt.Sprintf("the tunnel listener refused a connection: max_tunnels (%d) reached", s.cfg.Tunnel.MaxTunnels)
	if bound == "max_tunnels_per_client" {
		msg = fmt.Sprintf("the tunnel listener refused a connection: max_tunnels_per_client (%d) reached for %s", s.cfg.Tunnel.MaxTunnelsPerClient, client)
	}
	s.o.Events.Add(metrics.Event{Level: "warn", Repo: repo, Message: msg})
}

// clientWatch reads the client while the server waits on something else (a
// dial, the limiter), so that a client that leaves cancels the wait, as
// net/http's background read cancels a request's context. EOF counts as
// leaving, as it does there. What it reads is kept for the tunnel.
type clientWatch struct {
	conn     net.Conn
	ctx      context.Context
	cancel   context.CancelFunc
	stopping atomic.Bool
	done     chan struct{}
	data     []byte
	gone     bool
}

func (s *Server) watch(conn net.Conn) *clientWatch {
	ctx, cancel := context.WithCancel(s.ctx)
	w := &clientWatch{conn: conn, ctx: ctx, cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(w.done)
		buf := make([]byte, 4096)
		for len(w.data) < maxWatched {
			n, err := conn.Read(buf[:min(len(buf), maxWatched-len(w.data))])
			w.data = append(w.data, buf[:n]...)
			if err != nil {
				if !w.stopping.Load() {
					w.gone = true
					cancel()
				}
				return
			}
		}
	}()
	return w
}

// stop ends the watch by expiring the read, and returns what was read and
// whether the client left. The conn is readable again afterwards.
func (w *clientWatch) stop() (data []byte, gone bool) {
	w.stopping.Store(true)
	w.conn.SetReadDeadline(time.Unix(1, 0))
	<-w.done
	w.conn.SetReadDeadline(time.Time{})
	w.cancel()
	return w.data, w.gone
}

// peerAddr is the conn's peer without port or zone, an IPv4 peer of a
// dual-stack listener as IPv4.
func peerAddr(conn net.Conn) netip.Addr {
	if ta, ok := conn.RemoteAddr().(*net.TCPAddr); ok {
		return ta.AddrPort().Addr().Unmap().WithZone("")
	}
	ap, _ := netip.ParseAddrPort(conn.RemoteAddr().String())
	return ap.Addr().Unmap().WithZone("")
}

// setKeepAlive turns TCP keep-alive on for the client side of a tunnel
// (§5.4), under TLS too, so that a peer that vanished without a FIN does
// not hold a tunnel until the idle timeout.
func setKeepAlive(conn net.Conn) {
	if nc, ok := conn.(interface{ NetConn() net.Conn }); ok {
		conn = nc.NetConn()
	}
	if tc, ok := conn.(*net.TCPConn); ok {
		tc.SetKeepAlive(true)
		tc.SetKeepAlivePeriod(keepAlive)
	}
}
