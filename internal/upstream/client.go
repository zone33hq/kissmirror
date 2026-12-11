package upstream

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/zone33hq/kissmirror/internal/buildinfo"
	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/metrics"
)

// Timeouts of spec §7.1. There is no overall limit on a body: a body only
// fails when no byte arrives for idleTimeout.
const (
	connectTimeout = 10 * time.Second
	tlsTimeout     = 10 * time.Second
	headerTimeout  = 30 * time.Second
	idleTimeout    = 60 * time.Second
)

// The health check of a pooled HTTP/2 connection. A connection that has
// received no frame for pingAfter is sent a PING, and closed if the answer
// does not come within pingTimeout; the requests waiting on it fail then.
//
// Without it, a connection whose network is gone — a partition, a container
// cut from its egress network — stays in the pool, open, because nothing ever
// tells the client: no FIN, no RST. The next request goes down it, and waits
// the whole response header timeout (30 s), once per attempt of a page (about
// 91 s with its retries), while a new connection would have failed at once.
// With it, a dead connection is found within pingAfter + pingTimeout of its
// last frame (20 s), which is the bound on the first request that needs the
// upstream after the cut: a page with its retries takes about 21 s, since the
// retries dial afresh and fail at once, and so does every request after it,
// until the breaker opens. A connection that has been idle, and dead, for
// longer than that is found by the same PINGs before any request arrives.
//
// The PING tests the connection, not the upstream's patience: it is answered
// by the peer's HTTP/2 layer whatever its handlers are doing, so a slow
// upstream — a token realm that thinks, a repository manager that takes 20 s
// to its headers, a body that trickles — keeps answering it, and the timeouts
// of spec §7.1 still decide about those. A PING is only sent on a connection
// that has been silent for pingAfter, one every 5 s at most: nothing a server
// counts as abuse.
//
// pingTimeout is not a round trip's worth. The answer to a PING travels
// behind the DATA frames already queued on the connection, up to its flow
// control window, so on a slow link a large body's data can hold it for
// seconds while the connection is perfectly alive; and a PING that times out
// closes the connection with every stream on it, each a failure for the
// breaker. 15 s is Go's own default for PingTimeout, of the order gRPC's
// keepalive uses, and still far below the 91 s it replaces. Vars, so that
// tests can shorten them.
//
// HTTP/1.1 has no equivalent: there, a request on a dead pooled connection
// waits the header timeout. What bounds the damage is that a failure closes
// the other idle connections (send), so that it is waited once, not once per
// connection of the pool.
var (
	pingAfter   = 5 * time.Second
	pingTimeout = 15 * time.Second
)

// failureEventEvery bounds how often the failures of one upstream reach the
// event ring: an upstream that is down must not push everything else out of
// the dashboard (spec §11.3).
const failureEventEvery = time.Minute

// countBytes is how many bytes a body accumulates before they reach the
// counters. Counting every read of a 32 KiB buffer costs more than it says.
const countBytes = 1 << 20

// ErrBreakerOpen is returned without touching the network while the
// upstream's breaker is open.
var ErrBreakerOpen = errors.New("upstream: the circuit breaker is open")

// Metrics are the metric families of the upstream clients (spec §11.4). One
// set serves every client of the process.
type Metrics struct {
	Requests    *metrics.Counter
	Duration    *metrics.Histogram
	Bytes       *metrics.Counter
	BreakerOpen *metrics.Gauge
	// RateLimit and RateRemaining are Docker Hub's pull budget, as its last
	// answer gave it (OCI spec §7.3). An upstream that never sent the headers
	// has no series.
	RateLimit     *metrics.Gauge
	RateRemaining *metrics.Gauge
}

// NewMetrics registers the families.
func NewMetrics(r *metrics.Registry) *Metrics {
	return &Metrics{
		Requests:      r.Counter("kissmirror_upstream_requests_total", "Requests sent to upstreams, by class of answer.", "repo", "upstream", "code_class"),
		Duration:      r.Histogram("kissmirror_upstream_request_duration_seconds", "Time to the response headers of upstream requests.", metrics.DurationBuckets, "repo", "upstream"),
		Bytes:         r.Counter("kissmirror_upstream_bytes_total", "Body bytes received from upstreams.", "repo", "upstream"),
		BreakerOpen:   r.Gauge("kissmirror_upstream_breaker_open", "1 while the circuit breaker of an upstream is open.", "repo", "upstream"),
		RateLimit:     r.Gauge("kissmirror_upstream_ratelimit_limit", "The pull limit an upstream last announced (Docker Hub's ratelimit-limit).", "repo", "upstream"),
		RateRemaining: r.Gauge("kissmirror_upstream_ratelimit_remaining", "The pulls an upstream last said were left (Docker Hub's ratelimit-remaining).", "repo", "upstream"),
	}
}

// Options are what a Client shares with the rest of the process. Every
// field can be left zero.
type Options struct {
	Metrics *Metrics
	Tallies *metrics.Tallies
	Events  *metrics.Events
	Logger  *slog.Logger // one debug line per upstream request; nil for none
	Now     func() time.Time
}

// Client talks to one upstream of one repo.
type Client struct {
	Repo     string
	Upstream *config.Upstream

	base    *url.URL
	http    *http.Client
	breaker *Breaker
	o       Options
	idle    time.Duration
	sleep   func(context.Context, time.Duration) error

	errMu     sync.Mutex
	lastErr   string
	lastErrAt time.Time
	lastEvent time.Time // when the last failure was announced

	tokens tokens // the Bearer tokens of the registry, per scope (registry.go)

	rateMu        sync.Mutex
	rateLimit     int64
	rateRemaining int64
	rateAt        time.Time
	budgetEvent   time.Time // when a low budget was last announced
}

// New builds the client of an upstream (spec §7.1).
func New(repo string, up *config.Upstream, egress config.Egress, o Options) (*Client, error) {
	base, err := url.Parse(up.URL)
	if err != nil {
		return nil, fmt.Errorf("upstream %s/%s: %w", repo, up.Name, err)
	}
	proxy, err := proxyFunc(egress)
	if err != nil {
		return nil, fmt.Errorf("upstream %s/%s: %w", repo, up.Name, err)
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	tr := &http.Transport{
		Proxy:                 proxy,
		DialContext:           (&net.Dialer{Timeout: connectTimeout, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout:   tlsTimeout,
		ResponseHeaderTimeout: headerTimeout,
		MaxIdleConnsPerHost:   up.MaxDownloads,
		IdleConnTimeout:       90 * time.Second,
		ForceAttemptHTTP2:     true,
		HTTP2:                 &http.HTTP2Config{SendPingTimeout: pingAfter, PingTimeout: pingTimeout},
	}
	if egress.CAFile != "" {
		pool, err := caPool(egress.CAFile)
		if err != nil {
			return nil, fmt.Errorf("upstream %s/%s: %w", repo, up.Name, err)
		}
		tr.TLSClientConfig = &tls.Config{RootCAs: pool}
	}
	c := &Client{
		Repo: repo, Upstream: up, base: base, o: o, idle: idleTimeout, sleep: sleepCtx, tokens: newTokens(),
		// The zero CheckRedirect follows up to 10 redirects, and drops the
		// Authorization header when a redirect leaves the host, so that
		// credentials never reach a storage back end.
		http: &http.Client{Transport: tr},
	}
	c.http.CheckRedirect = c.checkRedirect
	c.breaker = NewBreaker(o.Now, c.breakerChanged)
	if o.Metrics != nil {
		// The series exists from the start, so that a dashboard does not have
		// to wait for the first failure to draw the upstream.
		o.Metrics.BreakerOpen.Set(0, repo, up.Name)
	}
	return c, nil
}

// checkRedirect keeps Go's limit of ten redirects and holds the credentials
// to the host name and scheme that were asked (step 1's rule, restated by
// OCI spec §7.2). Go is not strict enough on either count: it keeps the
// Authorization header for any sub-domain of the host that was asked, so a
// redirect to a storage host under the same domain would carry the upstream's
// password, and it decides from the host name alone, so a redirect to plain
// http on the same name would send it in clear. The scheme half is
// deliberately downgrade-only, so that an upstream configured as http:// that
// redirects to https keeps working, and the host is compared without its
// port, so that a redirect between two ports of one name keeps them.
//
// The anchor is the first hop of the request, via[0], and not the upstream's
// URL, because the same client asks two kinds of host. An ordinary request
// starts on the upstream (checkURL sees to that, and send only sets
// credentials for the upstream's own scheme and host), so there the two are
// the same. A token request starts on the realm, whose host is by design
// another one (auth.docker.io for registry-1.docker.io): held to the
// upstream's host, a realm that redirects on its own host would lose its own
// basic credentials and answer 401.
//
// A blob download (FetchBlob) has a rule of its own, in blobRedirect, and a
// POST follows none at all (post.go).
func (c *Client) checkRedirect(req *http.Request, via []*http.Request) error {
	if isPost(req.Context()) {
		return http.ErrUseLastResponse
	}
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	if isBlobFetch(req.Context()) {
		return c.blobRedirect(req)
	}
	asked := via[0].URL
	if !strings.EqualFold(req.URL.Hostname(), asked.Hostname()) ||
		(asked.Scheme == "https" && req.URL.Scheme != "https") {
		req.Header.Del("Authorization")
	}
	return nil
}

// caPool returns the system roots plus the certificates of the bundle.
func caPool(path string) (*x509.CertPool, error) {
	pool, err := x509.SystemCertPool()
	if err != nil || pool == nil {
		pool = x509.NewCertPool()
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("egress.ca_file: %w", err)
	}
	if !pool.AppendCertsFromPEM(b) {
		return nil, fmt.Errorf("egress.ca_file: %s holds no PEM certificate", path)
	}
	return pool, nil
}

// proxyFunc returns the proxy selection of spec §7.1: egress.proxy with its
// no_proxy list when set, else the environment.
func proxyFunc(e config.Egress) (func(*http.Request) (*url.URL, error), error) {
	if e.Proxy == "" {
		return http.ProxyFromEnvironment, nil
	}
	u, err := url.Parse(e.Proxy)
	if err != nil {
		return nil, errors.New("egress.proxy: not a URL")
	}
	if e.ProxyAuth != nil {
		u.User = url.UserPassword(e.ProxyAuth.Username, e.ProxyAuth.Password())
	}
	return func(r *http.Request) (*url.URL, error) {
		if config.BypassProxy(e.NoProxy, r.URL.Hostname()) {
			return nil, nil
		}
		return u, nil
	}, nil
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (c *Client) now() time.Time { return c.o.Now() }

func (c *Client) breakerChanged(open bool) {
	v, level, msg := 0.0, "info", "the upstream answers again, circuit breaker closed"
	if open {
		v, level, msg = 1, "warn", "the upstream keeps failing, circuit breaker opened for 30 s"
	}
	if c.o.Metrics != nil {
		c.o.Metrics.BreakerOpen.Set(v, c.Repo, c.Upstream.Name)
	}
	if c.o.Events != nil {
		c.o.Events.Add(metrics.Event{Level: level, Repo: c.Repo, Upstream: c.Upstream.Name, Message: msg})
	}
}

// BreakerOpen reports whether the breaker is open, for the dashboard. The
// engine does not ask first: Fetch and Page return ErrBreakerOpen without
// touching the network, which it treats as any upstream error (spec §6.3
// step 3).
func (c *Client) BreakerOpen() bool { return c.breaker.Open() }

// Blocked reports whether a request would be refused right now, without
// taking the breaker's probe: the engine asks before it queues for a download
// slot, so that an outage is answered from the store at once.
func (c *Client) Blocked() bool { return c.breaker.Blocked() }

// CloseIdle closes the connections this client keeps open for reuse. It is
// called when whatever owns the client shuts down: a request in flight is not
// touched, and a later request opens a connection again.
func (c *Client) CloseIdle() { c.http.CloseIdleConnections() }

// LastError returns the last failure of this upstream and when it happened,
// for the dashboard. It is empty while the upstream has not failed.
func (c *Client) LastError() (msg string, at time.Time) {
	c.errMu.Lock()
	defer c.errMu.Unlock()
	return c.lastErr, c.lastErrAt
}

// Fetch sends one GET or HEAD, without retry, asking for the bytes as they
// are stored upstream (Accept-Encoding: identity): it serves fills and
// pass-through. The caller must close the body, which is what ends the
// request for the breaker (see watch). Cancelling ctx aborts the body.
func (c *Client) Fetch(ctx context.Context, method, rawurl string, header http.Header) (*http.Response, error) {
	// An upstream is read, never written: anything else is a bug of the
	// caller, and nothing is sent.
	if method != http.MethodGet && method != http.MethodHead {
		return nil, fmt.Errorf("upstream %s/%s: %s is not a method an upstream is asked", c.Repo, c.Upstream.Name, method)
	}
	return c.do(ctx, method, rawurl, header, true, nil)
}

// redactURL returns a URL without its query string, its fragment or a
// password in its userinfo, for an error, an event or a log line: the URLs
// that reach the client come from upstream pages and can carry a signature or
// a token. A URL that does not parse is cut before its first "?" or "#",
// which is all that can be said about it safely.
func redactURL(rawurl string) string {
	if u, err := url.Parse(rawurl); err == nil {
		u.RawQuery, u.Fragment = "", ""
		return u.Redacted()
	}
	if i := strings.IndexAny(rawurl, "?#"); i >= 0 {
		return rawurl[:i]
	}
	return rawurl
}

// checkURL refuses a URL whose host is neither the upstream's own nor one of
// its file_hosts: a page that names a host of its choosing must not make
// KissMirror fetch from it (spec §8.4). Redirects are still followed, and
// drop the credentials when they leave the host. A refused URL is named
// without its query, exactly as a transport error is: these errors reach the
// log, the events and the dashboard.
func (c *Client) checkURL(rawurl string) error {
	u, err := url.Parse(rawurl)
	if err != nil {
		// The *url.Error of the parser repeats the raw URL, query and all.
		var ue *url.Error
		if errors.As(err, &ue) {
			ue.URL = redactURL(ue.URL)
		}
		return fmt.Errorf("upstream %s/%s: %w", c.Repo, c.Upstream.Name, err)
	}
	// A URL that is not http is refused here rather than by the transport,
	// whose "unsupported protocol scheme" would be counted as a failure of the
	// upstream and would end up opening the breaker.
	if u.Scheme != "http" && u.Scheme != "https" {
		clean := *u
		clean.RawQuery, clean.Fragment = "", ""
		return fmt.Errorf("upstream %s/%s: %q is not an http URL", c.Repo, c.Upstream.Name, clean.Redacted())
	}
	if strings.EqualFold(u.Host, c.base.Host) {
		return nil
	}
	for _, h := range c.Upstream.FileHosts {
		if strings.EqualFold(u.Hostname(), h) {
			return nil
		}
	}
	return fmt.Errorf("upstream %s/%s: %s is neither the upstream's host nor one of its file_hosts", c.Repo, c.Upstream.Name, u.Host)
}

// OwnHost reports whether u is on the upstream's own scheme and host, the
// port included: the one place credentials go, and the one host whose answer
// speaks for the upstream (auth spec §16, C1), rather than for a storage back
// end a redirect led to.
func (c *Client) OwnHost(u *url.URL) bool {
	return u != nil && u.Scheme == c.base.Scheme && strings.EqualFold(u.Host, c.base.Host)
}

// ownHostName reports whether u is on the upstream's host name, whatever its
// scheme and port: the hosts checkRedirect keeps the credentials for, whose
// challenges and token realms speak for the upstream (OCI spec §17).
func (c *Client) ownHostName(u *url.URL) bool {
	return u != nil && strings.EqualFold(u.Hostname(), c.base.Hostname())
}

// do sends one request, and answers a Bearer challenge once (OCI spec
// §7.1): a 401 that names a token realm fetches a token for its scope, and
// the request is sent again with it. A token already held for the image the
// URL names goes with the first attempt, so that a registry challenges once
// per scope and not once per request. Only a 401 from the upstream's own
// host name is a challenge (OCI spec §17): a file host or a redirect target
// never gets the token anyway, and answering its challenge would let it
// name the realm the credentials go to. A second 401 is the upstream's answer
// and is returned as it is; so is a 401 that names no realm, which is the
// Basic auth of step 1. A realm that refuses the scope (a 403, or a 401 to a
// request without credentials) leaves the first 401 as the answer, without
// its body (refusedAnswer), rather than an error: for ghcr.io that refusal is
// the only "not found" there is, and the tag lookup must see a status to
// read it as one (OCI spec §7.1).
//
// body is the body of a POST, nil for none. It is a slice rather than a
// reader so that the retry after a challenge sends it whole a second time.
func (c *Client) do(ctx context.Context, method, rawurl string, header http.Header, identity bool, body []byte) (*http.Response, error) {
	if err := c.checkURL(rawurl); err != nil {
		return nil, err
	}
	scope := scopeOf(rawurl)
	bearer := c.tokens.get(scope, c.now())
	resp, err := c.send(ctx, method, rawurl, header, identity, bearer, body)
	if err != nil || resp.StatusCode != http.StatusUnauthorized {
		return resp, err
	}
	ch, ok := parseChallenge(resp.Header)
	if !ok || resp.Request == nil || !c.ownHostName(resp.Request.URL) {
		return resp, nil
	}
	// The challenge is replaced by the retry: nobody reads its body, and a
	// bounded drain gives the connection back for the retry to use.
	Drain(resp.Body)
	resp.Body.Close()
	if bearer != "" {
		// The registry refused a token it issued: it rotated its keys, or
		// the token's life was shorter than it said. It is not asked for again.
		c.tokens.forget(scope, bearer)
		c.tokens.forget(ch.scope, bearer)
	}
	token, err := c.token(ctx, ch)
	var refused *realmRefusedError
	if errors.As(err, &refused) {
		// The realm refused the scope: the challenge is the registry's
		// answer, as a second 401 would be, and is not retried.
		return refusedAnswer(resp), nil
	}
	if err != nil {
		return nil, err
	}
	return c.send(ctx, method, rawurl, header, identity, token, body)
}

// send sends one request through the breaker, counts it, and wraps the body
// so that it is counted and fails when it stays idle. bearer is a registry
// token to send instead of the credentials of auth, "" for none; body is the
// body of a POST, nil for none.
func (c *Client) send(ctx context.Context, method, rawurl string, header http.Header, identity bool, bearer string, body []byte) (*http.Response, error) {
	allowed, probe := c.breaker.Allow()
	if !allowed {
		return nil, ErrBreakerOpen
	}
	caller := ctx
	ctx, cancel := context.WithCancel(ctx)
	// A fresh reader per attempt: a bytes.Reader also gives the request its
	// Content-Length.
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, rawurl, rd)
	if err != nil {
		cancel()
		c.breaker.Report(Abandoned)
		return nil, fmt.Errorf("upstream %s/%s: %w", c.Repo, c.Upstream.Name, err)
	}
	for k, v := range header {
		req.Header[k] = append([]string(nil), v...)
	}
	req.Header.Set("User-Agent", "kissmirror/"+buildinfo.Version)
	if identity {
		req.Header.Set("Accept-Encoding", "identity")
	}
	// Credentials go to the upstream's own scheme and host only: a file URL
	// on another host (files.pythonhosted.org) must never see them, and
	// neither must the same host over plain http, which a page behind a
	// reverse proxy can well list. The host is compared the way checkURL
	// compares it, so that the two rules agree. Out of scope, a caller's own
	// Authorization goes too: the rule belongs to the client, not to its
	// caller, and a copied header would carry credentials just as far.
	//
	// A registry token takes the place of the configured credentials: they
	// went to the realm, which is what issued it (registry.go).
	if !c.OwnHost(req.URL) {
		req.Header.Del("Authorization")
	} else if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	} else if a := c.Upstream.Auth; a != nil {
		if a.Token() != "" {
			req.Header.Set("Authorization", "Bearer "+a.Token())
		} else {
			req.SetBasicAuth(a.Username, a.Password())
		}
	}

	start := time.Now()
	resp, err := c.http.Do(req)
	took := time.Since(start)
	if err != nil {
		cancel()
		// The URL inside a transport error keeps its query, which can be the
		// signature of a pre-signed storage URL a redirect led to: it must
		// reach neither the events, nor the dashboard, nor the logs.
		var ue *url.Error
		if errors.As(err, &ue) {
			ue.URL = redactURL(ue.URL)
		}
		err = fmt.Errorf("upstream %s/%s: %w", c.Repo, c.Upstream.Name, err)
		c.trace(method, req.URL, 0, err, took)
		// A caller who gave up says nothing about the upstream and is not
		// counted at all: neither in requests_total, nor in the duration
		// histogram, which his patience would otherwise stretch. A deadline
		// that passed is a failure like any other: it is how a request that
		// took too long shows.
		if errors.Is(caller.Err(), context.Canceled) {
			c.breaker.Report(Abandoned)
			return nil, err
		}
		c.observe(took)
		c.count("error", true, err)
		c.breaker.Report(Failure)
		// The idle connections of a failing upstream are suspect: when the
		// network is gone they are all dead, and each would make a request
		// wait the header timeout before anyone knows. They are closed, and
		// the next request dials, which fails at once or finds the upstream
		// back. A request in flight on another connection is not touched.
		// Until the next request starts, an HTTP/1.1 connection that turns
		// idle is closed too (the transport's rule after
		// CloseIdleConnections), so a healthy upstream that failed once pays
		// a new handshake for each of those, not just one.
		c.http.CloseIdleConnections()
		return nil, err
	}
	c.observe(took)
	c.trace(method, req.URL, resp.StatusCode, nil, took)
	c.noteRateLimit(resp.Header)
	// Exactly one report per allowed request. A 5xx is the upstream's own
	// verdict and is reported here, its body silent afterwards. Every other
	// answer is only half known at its headers — it can still break or go
	// idle — so nothing is reported here and the watched body reports once,
	// when it ends. The counters do not wait: a request whose body then fails
	// stays in requests_total under the class of the answer it gave, and
	// UpstreamErrors is what says it failed.
	//
	// The probe of an open breaker is the exception, and it is not a report:
	// an upstream that answers is reachable again, so the breaker closes at
	// these headers instead of at the end of what can be a long download,
	// during which every other request would be refused. The one report the
	// probe owes still follows, from its body.
	if resp.StatusCode >= 500 {
		c.count("5xx", true, fmt.Errorf("upstream %s/%s: answered %d for %s", c.Repo, c.Upstream.Name, resp.StatusCode, req.URL.Path))
		c.breaker.Report(Failure)
	} else {
		c.count(codeClass(resp.StatusCode), false, nil)
		if probe {
			c.breaker.Probed()
		}
	}
	resp.Body = c.watch(caller, resp.Body, cancel, resp.StatusCode >= 500)
	return resp, nil
}

// observe records the time to the response headers.
func (c *Client) observe(took time.Duration) {
	if c.o.Metrics != nil {
		c.o.Metrics.Duration.Observe(took.Seconds(), c.Repo, c.Upstream.Name)
	}
}

// trace writes one debug line per upstream request. The query is dropped,
// because it can carry a signature or a token, and no header is ever logged.
func (c *Client) trace(method string, u *url.URL, status int, err error, took time.Duration) {
	if c.o.Logger == nil {
		return
	}
	clean := *u
	clean.RawQuery, clean.Fragment = "", ""
	args := []any{"repo", c.Repo, "upstream", c.Upstream.Name, "method", method, "url", clean.Redacted(), "duration", took}
	if err != nil {
		args = append(args, "err", err)
	} else {
		args = append(args, "status", status)
	}
	c.o.Logger.Debug("upstream request", args...)
}

// codeClass is the code_class label of spec §11.4.
func codeClass(status int) string {
	switch {
	case status >= 200 && status < 300:
		return "2xx"
	case status == http.StatusNotModified:
		return "304"
	case status == http.StatusNotFound || status == http.StatusGone:
		return "404"
	case status >= 400 && status < 500:
		return "4xx"
	case status >= 500:
		return "5xx"
	}
	return "error"
}

// count records one request for the metrics and the tallies, and remembers
// and announces err, the failure of the request, or nil. It says nothing to
// the breaker: that report is made once per request, by do for a 5xx or a
// transport error and by the watched body for every other answer.
func (c *Client) count(class string, failed bool, err error) {
	if c.o.Metrics != nil {
		c.o.Metrics.Requests.Inc(c.Repo, c.Upstream.Name, class)
	}
	if c.o.Tallies != nil {
		delta := metrics.Counts{UpstreamRequests: 1}
		if failed {
			delta.UpstreamErrors = 1
		}
		c.o.Tallies.Add(c.Repo, delta)
	}
	if err != nil {
		c.failed(err)
	}
}

// failed remembers the last failure of the upstream for the dashboard and
// announces it, at most once a minute per upstream.
func (c *Client) failed(err error) {
	now := c.now()
	c.errMu.Lock()
	c.lastErr, c.lastErrAt = err.Error(), now
	say := c.lastEvent.IsZero() || now.Sub(c.lastEvent) >= failureEventEvery
	if say {
		c.lastEvent = now
	}
	c.errMu.Unlock()
	if say && c.o.Events != nil {
		c.o.Events.Add(metrics.Event{Level: "warn", Repo: c.Repo, Upstream: c.Upstream.Name, Message: err.Error()})
	}
}

// watch wraps a body: its bytes are counted, it fails when no byte arrives
// for the idle timeout (spec §7.1), and it carries the one report this
// request owes the breaker (spec §7.2, "every request that was allowed must
// end with one Report"). reported says that the report was already made, at
// header time, because the answer was a 5xx: such a body stays silent.
//
// Whichever comes first ends the request for the breaker: the first read
// error is a Failure — Abandoned when it is the caller's cancellation — the
// end of the body is a Success, and so is a Close before the end, because an
// upstream does nothing wrong when the caller stops reading. Nothing is
// reported twice.
//
// The caller must close the body, always, and the sooner the better: until it
// does, the request has not ended. After an outage that no longer holds the
// upstream back: the probe's headers close the breaker (Breaker.Probed), so
// the other requests go through while its body is still in flight, and the
// report that body owes only decides what comes next — a failure reopens the
// breaker, the end of the body clears the failure count.
func (c *Client) watch(caller context.Context, body io.ReadCloser, cancel context.CancelFunc, reported bool) io.ReadCloser {
	b := &watchedBody{rc: body, c: c, caller: caller, cancel: cancel, reported: reported}
	// The watchdog times the upstream, never the consumer: it is armed just
	// before a read blocks and stopped as soon as the read returns. It is
	// created with a delay no read will ever reach, and stopped at once.
	b.timer = time.AfterFunc(time.Hour, func() {
		b.timedOut.Store(true)
		cancel()
	})
	b.timer.Stop()
	return b
}

// watchedBody is safe for the Close from another goroutine that
// http.Response.Body promises, which is how a download is aborted: mu guards
// the counters and the report, and is never held across the blocking read.
type watchedBody struct {
	rc       io.ReadCloser
	c        *Client
	caller   context.Context
	cancel   context.CancelFunc
	timer    *time.Timer
	timedOut atomic.Bool

	mu       sync.Mutex
	pending  int64 // bytes read but not counted yet
	reported bool  // the breaker has had this request's one report
}

func (b *watchedBody) Read(p []byte) (int, error) {
	b.timer.Reset(b.c.idle)
	n, err := b.rc.Read(p)
	b.timer.Stop()
	if err != nil && err != io.EOF && b.timedOut.Load() {
		err = fmt.Errorf("upstream %s/%s: no byte for %s: %w", b.c.Repo, b.c.Upstream.Name, b.c.idle, err)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if n > 0 {
		b.pending += int64(n)
		if b.pending >= countBytes {
			b.flush()
		}
	}
	switch {
	case err == nil:
	case err == io.EOF:
		b.flush()
		b.report(Success, nil)
	default:
		b.flush()
		// A body that breaks is a failure of the upstream, unless it is the
		// caller who cancelled: he says nothing about it.
		if b.timedOut.Load() || !errors.Is(b.caller.Err(), context.Canceled) {
			b.report(Failure, err)
		} else {
			b.report(Abandoned, nil)
		}
	}
	return n, err
}

// report gives the breaker the single report this request owes it, and counts
// the failure it ended in, if any. It does nothing once the report was made.
// b.mu is held.
func (b *watchedBody) report(o Outcome, err error) {
	if b.reported {
		return
	}
	b.reported = true
	if o == Failure {
		if b.c.o.Tallies != nil {
			b.c.o.Tallies.Add(b.c.Repo, metrics.Counts{UpstreamErrors: 1})
		}
		if err != nil {
			b.c.failed(err)
		}
	}
	b.c.breaker.Report(o)
}

// flush moves the bytes read since the last flush to the counters: once per
// megabyte and at the end of the body, not on every read. b.mu is held.
func (b *watchedBody) flush() {
	if b.pending == 0 {
		return
	}
	if b.c.o.Metrics != nil {
		b.c.o.Metrics.Bytes.Add(uint64(b.pending), b.c.Repo, b.c.Upstream.Name)
	}
	if b.c.o.Tallies != nil {
		b.c.o.Tallies.Add(b.c.Repo, metrics.Counts{BytesFetched: b.pending})
	}
	b.pending = 0
}

// Close ends the request. A body closed before its end is a Success for the
// breaker: the upstream did nothing wrong. rc.Close runs outside mu, because
// it is what unblocks a Read that is waiting in another goroutine.
func (b *watchedBody) Close() error {
	b.timer.Stop()
	b.mu.Lock()
	b.flush()
	b.report(Success, nil)
	b.mu.Unlock()
	err := b.rc.Close()
	b.cancel()
	return err
}
