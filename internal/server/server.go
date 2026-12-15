// Package server is the public listener of spec §11.1: the routing of
// /<repo>/… to the repo's format, the fixed endpoints (/, /_health,
// /_metrics, /_guides/, and /_admin/ when the admin UI of step 3 is on), the
// request log, and the shutdown with a drain. It
// also routes /v2/ to the oci repos, resolves path aliases, and runs the
// listeners oci repos may have of their own (OCI spec §4). And it asks who
// every request is from, once, before any of that (auth spec §6, auth.go).
//
// It owns nothing of what it serves: the formats answer for the repos, the
// engine counts and logs what it serves, and this package only decides who
// gets the request and makes sure every answer goes through one
// ResponseWriter (spec §6.7).
//
// # HTTP/1.1 only, TLS included
//
// The TLS listener negotiates no HTTP/2: tls.NewListener with no NextProtos,
// and srv.Serve rather than srv.ServeTLS, which would add h2 of its own. That
// is a decision, not an oversight. One protocol means one deadline model —
// the rolling write deadline is set on the connection, and over
// h2 a connection carries many streams whose deadlines would interact — and
// one code path for sendfile, which is what a cache of large files is for.
// What clients gain from h2 here is concurrency on one connection, which
// installers already get by opening several. Serving h2 is a later step, and
// it starts with http.ResponseController.SetWriteDeadline, which works there
// too.
package server

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/zone33hq/kissmirror/internal/authz"
	"github.com/zone33hq/kissmirror/internal/buildinfo"
	"github.com/zone33hq/kissmirror/internal/cache"
	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/format"
	"github.com/zone33hq/kissmirror/internal/guides"
	"github.com/zone33hq/kissmirror/internal/limiter"
	"github.com/zone33hq/kissmirror/internal/metrics"
	"github.com/zone33hq/kissmirror/internal/tunnel"
)

// Timeouts of the public listener. ReadTimeout bounds a
// client that opened a connection and stalled. The one body read, an upload
// to a hosted repo, replaces it with a rolling deadline of its own
// (hosted.IdleBody), so that a large file on a slow link
// is not cut after 30 s while it keeps arriving.
const (
	readHeaderTimeout = 10 * time.Second
	readTimeout       = 30 * time.Second
	idleTimeout       = 120 * time.Second
)

// Options are what the server is built from. Logger, Health and Now can be
// nil; Formats must cover the format of every enabled repo.
type Options struct {
	Config   *config.Config
	Engine   *cache.Engine
	Formats  map[string]format.Format
	Guides   *guides.Registry
	Registry *metrics.Registry
	Logger   *slog.Logger
	// Health reports whether the store is writable. It is called on every
	// /_health request; nil means "nothing else to check".
	Health func() bool
	Now    func() time.Time

	// Dashboard and Status are the two pages of spec §11.3, mounted at / and
	// /_status when they are not nil. A nil Dashboard keeps the one-line text
	// page, which is what `dashboard: false` asks for; a nil Status answers
	// 404, which is what an instance built without one has to say.
	Dashboard http.Handler
	Status    http.Handler

	// Admin is the API of spec §11.2 and AdminListen the address it binds
	// (the configuration's admin_listen). Both are needed for the second
	// listener to exist: a handler with no address has nowhere to listen, and
	// an address with no handler would open a port that answers nothing.
	//
	// It carries no authentication, which is why binding it away from
	// loopback is warned about here, at start, where an operator sees it.
	Admin       http.Handler
	AdminListen string

	// AdminUI is the admin web UI of the step-3 spec, mounted at /_admin and
	// under /_admin/ on the main listener only when not nil; repo listeners
	// answer 404 for it, and the admin socket never carries it (§8). It is
	// given the request as the browser sent it, path and method included:
	// the UI answers every method of its own pages.
	AdminUI http.Handler

	// Authz is the one decision point of the auth spec (§2): the server
	// authenticates every request with it and checks read on every repo
	// (§6). Nil keeps the open instance of the earlier steps, with no
	// principal at all, which is what the tests of the rest of this package
	// build; `serve` always passes one.
	Authz *authz.Service
	// Limiter counts failed credentials by address (§6.2). `serve` passes
	// the one the admin UI's sign-in counts with, so that a password and a
	// token tried from one address add up; nil builds one with the
	// ten-second wait.
	Limiter *limiter.Limiter
	// MCP is the read-only MCP endpoint (auth spec §9), mounted at /_mcp on
	// the main listener only when not nil, like AdminUI.
	MCP http.Handler
	// Session is the admin UI's session of a request, if it has one
	// (adminui.UI.Caller): /_guides/ shows a signed-in person the guides of
	// the repos they can read, as the dashboard does (auth spec §6.5). Nil:
	// the request's own credentials alone decide.
	Session func(*http.Request) (authz.Caller, bool)

	// Tunnel is the tunnel listener (tunnel spec §5), bound at
	// Config.Tunnel.Listen with the instance's TLS, served beside the other
	// listeners and drained with them (§8.3). Nil: no tunnel listener, and
	// no port beyond the ones before tunnel repos existed (§14, criterion 1).
	Tunnel *tunnel.Server

	// WriteGrace and WriteRate are the rolling write deadline: a write of n
	// bytes is given WriteGrace + n/WriteRate. WriteChunk is how much of a
	// cached file one deadline covers, so that a long transfer is given its
	// budget a piece at a time. Zero takes the defaults; a test shortens them
	// to watch a stalled client be dropped.
	WriteGrace time.Duration
	WriteRate  int64
	WriteChunk int64
}

// Server is the public listener.
type Server struct {
	cfg      *config.Config
	log      *slog.Logger
	health   func() bool
	grace    time.Duration
	rate     int64
	chunk    int64
	handler  http.Handler
	srv      *http.Server
	tlsCfg   *tls.Config
	draining atomic.Bool

	// engine and now are what the endpoints of this package do not read: the
	// dashboard and /_status are built outside and arrive as handlers, and
	// these stay for whatever a later step mounts here.
	engine *cache.Engine
	now    func() time.Time

	// trusted decides whether a connection's X-Forwarded-* headers are
	// believed (`trusted_proxies`, spec §11.5).
	trusted func(remote string) bool
	// logRequests is `log.requests`, the selection both request lines make.
	logRequests string

	// admin is the second listener of spec §11.1. It carries no TLS and is
	// not drained: it is the operator's own socket on loopback, and an
	// operator who stops the process is not waiting for their own request to
	// be load-balanced away.
	adminAddr string
	adminSrv  *http.Server
	adminOnce sync.Once

	// repoListeners are the listeners of oci repos that have one (OCI spec
	// §4.4). They share the TLS, the logging, the metrics and the drain of
	// the public listener.
	repoListeners []*repoListener

	// authz, limiter and authRequests are the authentication of auth.go;
	// authz nil is an instance without any.
	authz        *authz.Service
	limiter      *limiter.Limiter
	authRequests *metrics.Counter

	// tunnel and tunnelLn are the tunnel listener of tunnel.go; nil without
	// one.
	tunnel   *tunnel.Server
	tunnelLn net.Listener

	mu      sync.Mutex
	ln      net.Listener
	adminLn net.Listener
}

// New builds the server. It fails when a repo's format has no handler, which
// is a wiring mistake and must be seen at start, not as a 404 in production.
func New(o Options) (*Server, error) {
	if o.Config == nil || o.Registry == nil {
		return nil, errors.New("server: Config and Registry are required")
	}
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	if o.WriteGrace <= 0 {
		o.WriteGrace = defaultWriteGrace
	}
	if o.WriteRate <= 0 {
		o.WriteRate = defaultWriteRate
	}
	if o.WriteChunk <= 0 {
		o.WriteChunk = defaultWriteChunk
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	s := &Server{
		cfg: o.Config, log: o.Logger, health: o.Health,
		grace: o.WriteGrace, rate: o.WriteRate, chunk: o.WriteChunk, engine: o.Engine, now: o.Now,
		trusted:     o.Config.TrustsProxy,
		logRequests: o.Config.Log.Requests,
		authz:       o.Authz,
		tunnel:      o.Tunnel,
	}
	if o.Authz != nil {
		s.limiter = o.Limiter
		if s.limiter == nil {
			s.limiter = limiter.New(time.Now, failedCredentialsWait)
		}
		s.authRequests = o.Registry.Counter("kissmirror_auth_requests_total",
			"Requests by what their credentials were worth: anonymous, token, invalid, refused, limited.", "result")
	}

	rt := routes{
		repos: map[string]http.Handler{}, oci: map[string]http.Handler{},
		registry: o.Registry, dashboard: o.Dashboard, status: o.Status, adminUI: o.AdminUI, mcp: o.MCP,
	}
	for _, repo := range o.Config.Repos {
		f := o.Formats[repo.Format]
		if f == nil {
			return nil, fmt.Errorf("server: repo %q has format %q, which this build does not serve", repo.Name, repo.Format)
		}
		h := contained(f.Handler(repo))
		if repo.Format != config.FormatOCI {
			rt.repos[repo.Name] = repoHandler(repo.Name, h)
			// An alias stands for /<repo>, which only the path formats
			// have: an oci repo lives under /v2/, and Nexus's Docker
			// clients are served by its listener instead (OCI spec §4.4).
			// The configuration refuses aliases on an oci repo; one given
			// to it by hand routes nothing.
			for _, alias := range repo.Aliases {
				rt.aliases = append(rt.aliases, pathAlias{prefix: alias, repo: repo.Name})
			}
			continue
		}
		rt.oci[repo.Name] = h
		rt.ociNames = append(rt.ociNames, repo.Name)
		if repo.Hosted() {
			rt.hostedOCI = append(rt.hostedOCI, repo.Name)
		}
		if repo.Listen != "" {
			s.repoListeners = append(s.repoListeners, &repoListener{repo: repo.Name, addr: repo.Listen, handler: h})
		}
	}
	// The default repo owns bare /v2/<name> (OCI spec §4.1, rule 2). The
	// configuration has checked that it names an enabled oci repo; a Config
	// built by hand that names another simply has no default.
	if c, ok := o.Formats[config.FormatOCI].(ociCatalog); ok {
		rt.catalog = c
	}
	rt.defaultOCI = rt.oci[o.Config.OCI.DefaultRepo]
	if rt.defaultOCI != nil {
		rt.defaultName = o.Config.OCI.DefaultRepo
	}
	if o.Guides != nil {
		// An instance built without authz shows every guide, as before
		// the auth step; otherwise the viewer's rights decide (§6.5).
		var access guides.Access
		if s.authz != nil {
			access = guideAccess{s: s, session: o.Session}
		}
		rt.guides = guides.Handler(o.Guides, o.Config, access)
	}
	s.handler = s.instrument(s.recoverer(s.router(rt)))

	if err := s.setUpAdmin(o); err != nil {
		return nil, err
	}

	if o.Config.TLS.Enabled() {
		cert, err := tls.LoadX509KeyPair(o.Config.TLS.Cert, o.Config.TLS.Key)
		if err != nil {
			return nil, fmt.Errorf("server: tls: %w", err)
		}
		s.tlsCfg = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	}
	s.srv = &http.Server{
		Handler:           s.handler,
		ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout:       readTimeout,
		IdleTimeout:       idleTimeout,
		ErrorLog:          errorLog(o.Logger),
	}
	for _, rl := range s.repoListeners {
		// The same wrappers as the public listener: one front door, one
		// request log, one set of metrics (OCI spec §4.4).
		rl.srv = &http.Server{
			Handler:           s.instrument(s.recoverer(s.listenerRouter(rl.repo, rl.handler))),
			ReadHeaderTimeout: readHeaderTimeout,
			ReadTimeout:       readTimeout,
			IdleTimeout:       idleTimeout,
			ErrorLog:          errorLog(o.Logger),
		}
	}
	return s, nil
}

// Handler is the whole stack, from the front door's ResponseWriter to the
// formats. Tests and later steps that serve it themselves use it; Serve uses
// the same value.
func (s *Server) Handler() http.Handler { return s.handler }

// routes is what the router dispatches to.
type routes struct {
	repos map[string]http.Handler // the repos under /<repo>/, prefix stripped
	// oci holds the oci repos, whose handlers take /v2/<name>/... (OCI spec
	// §4.1), and defaultOCI the one that owns bare /v2/<name>, named
	// defaultName; nil and "" for none.
	oci         map[string]http.Handler
	defaultOCI  http.Handler
	defaultName string
	// ociNames is every oci repo of the main listener, which the /v2/
	// probe asks anonymous about (auth spec §6.3).
	ociNames []string
	// hostedOCI are the hosted oci repos of the main listener, whose images
	// /v2/_catalog lists through catalog.
	hostedOCI         []string
	catalog           ociCatalog
	aliases           []pathAlias
	guides            http.Handler
	registry          *metrics.Registry
	dashboard, status http.Handler
	// adminUI serves /_admin and /_admin/ (step-3 spec §8); nil when no
	// password is configured, which leaves both a 404.
	adminUI http.Handler
	// mcp serves /_mcp (auth spec §9.1); nil leaves it a 404.
	mcp http.Handler
}

// mcpPath is the MCP endpoint (auth spec §9.1).
const mcpPath = "/_mcp"

// failedCredentialsWait is the limiter's wait after five failures from one
// address (auth spec §6.2, step-3 spec §6).
const failedCredentialsWait = 10 * time.Second

// router dispatches a request to a repo or to a fixed endpoint. Repo names
// cannot begin with '_' (store.ValidateRepo), so the reserved paths of spec
// §8.1 collide with nothing.
func (s *Server) router(rt routes) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		switch {
		case p == "/":
			// Whom the page shows what is the dashboard's decision (§6.5);
			// credentials that are worth nothing are refused before it.
			if !s.admitCredentials(w, r, challengeBasic) {
				return
			}
			if rt.dashboard != nil {
				rt.dashboard.ServeHTTP(w, r)
				return
			}
			s.serveRoot(w, r)
		case p == "/v2" || strings.HasPrefix(p, "/v2/"):
			s.routeOCI(w, r, rt)
		case p == "/robots.txt":
			// Before any credential, like /_health: a crawler has none.
			// Repo names have no '.', so no repo can be called this.
			serveRobots(w, r)
		case strings.HasPrefix(p, "/_"):
			switch {
			case p == "/_health":
				s.serveHealth(w, r)
			case p == "/_metrics":
				if s.admitMetrics(w, r) {
					serveMetrics(w, r, rt.registry)
				}
			case p == "/_status" && rt.status != nil:
				// The document shows only the repos the caller can read
				// (§6.5): the dashboard filters it from the caller.
				if s.admitCredentials(w, r, challengeBasic) {
					rt.status.ServeHTTP(w, r)
				}
			case p == mcpPath && rt.mcp != nil:
				// A token, always (§9.1), which MCP decides itself: it
				// answers 401 to a caller without one and records the
				// failure with via mcp. The front door only counts a failed
				// credential toward the limiter, which MCP cannot reach.
				if s.holdFailure(w, r) {
					rt.mcp.ServeHTTP(w, r)
				}
			case rt.guides != nil && (p == strings.TrimSuffix(guides.Path, "/") || strings.HasPrefix(p, guides.Path)):
				rt.guides.ServeHTTP(w, r)
			case rt.adminUI != nil && (p == "/_admin" || strings.HasPrefix(p, "/_admin/")):
				// A reserved path like the others (spec §8.1, step-3 spec
				// §8): instrument logs it with neither repo nor result, and
				// no repo counts it.
				rt.adminUI.ServeHTTP(w, r)
			default:
				http.NotFound(w, r)
			}
		default:
			if a, ok := rt.alias(p); ok {
				// The alias stands for /<repo>, exactly (OCI spec §4.4). The
				// path the client used stays in the context for the log, and
				// the alias goes with the request, for a format that writes
				// absolute URLs back to the client (npm spec §4.3).
				r = format.WithPrefix(a.rewrite(r), a.prefix)
				p = r.URL.Path
			}
			name, _, _ := strings.Cut(strings.TrimPrefix(p, "/"), "/")
			if h := rt.repos[name]; h != nil {
				// A refusal never reaches the format, so it is instrument's
				// to log, with the actor.
				if !s.admitRepo(w, r, name, false) {
					return
				}
				// The engine logs this one, with its repo and its cache
				// result; instrument must not log it a second time.
				dispatched(r)
				h.ServeHTTP(w, withoutCredentials(r))
				return
			}
			// An unknown or disabled repo answers 404 (spec §8.1). It is not
			// counted against any repo: there is none.
			http.NotFound(w, r)
		}
	})
}

// repoCSP is what every answer of a repo carries, the hosted files' policy
// (hosted spec §14): no script, no style, no frame, and a unique origin. A
// repo serves the upstream's bytes under its Content-Type on the instance's
// own origin, which is the admin UI's and its cookie's: an HTML or SVG file
// fetched through a proxy repo must not run there (step-1 spec §17).
const repoCSP = "default-src 'none'; sandbox"

// contained sets repoCSP and nosniff before the format answers, so that
// every path of every format carries them (a hit, a fill, a pass-through, a
// page, a refusal) without each one having to remember. The clients of the
// formats ignore both; only a browser reads them.
func contained(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hd := w.Header()
		hd.Set("Content-Security-Policy", repoCSP)
		hd.Set("X-Content-Type-Options", "nosniff")
		h.ServeHTTP(w, r)
	})
}

// repoHandler strips the repo prefix, so that a format sees a path that
// starts at its own root. /<repo> without the trailing slash is the repo's
// root, not a missing page: it is rewritten rather than redirected, so that
// the format answers it and counts it like any other request.
func repoHandler(name string, h http.Handler) http.Handler {
	stripped := http.StripPrefix("/"+name, h)
	bare := "/" + name
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == bare {
			r2 := r.Clone(r.Context())
			r2.URL.Path += "/"
			if r2.URL.RawPath != "" {
				r2.URL.RawPath += "/"
			}
			r = r2
		}
		stripped.ServeHTTP(w, r)
	})
}

// serveRoot is the one-line page at /: an instance must say what it is and
// where its guides are.
func (s *Server) serveRoot(w http.ResponseWriter, r *http.Request) {
	if !allowGetHead(w, r) {
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		fmt.Fprintf(w, "KissMirror %s — guides at %s\n", buildinfo.Version, guides.Path)
	}
}

// serveMetrics is /_metrics in the Prometheus text format (spec §11.4).
func serveMetrics(w http.ResponseWriter, r *http.Request, reg *metrics.Registry) {
	if !allowGetHead(w, r) {
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	// A failure here has already written part of the body; there is nothing
	// honest left to say to the client, and the scrape simply fails.
	_ = reg.WriteText(w)
}

// Listen binds both listeners. It is separate from Serve so that the bound
// addresses are known before the first request: `listen` may name port 0, and
// the operator — or a test — reads the ports that were chosen. Binding the
// admin listener here rather than in Serve also means that a port already in
// use stops the process at start, beside the public one.
func (s *Server) Listen() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ln == nil {
		ln, err := net.Listen("tcp", s.cfg.Listen)
		if err != nil {
			return fmt.Errorf("server: listen on %q: %w", s.cfg.Listen, err)
		}
		if s.tlsCfg != nil {
			// HTTP/1.1 only, on purpose: see the package comment. srv.Serve
			// on a TLS listener negotiates nothing else, where srv.ServeTLS
			// would add h2 and with it a second deadline model.
			ln = tls.NewListener(ln, s.tlsCfg)
		}
		s.ln = ln
	}
	if s.adminSrv != nil && s.adminLn == nil {
		ln, err := net.Listen("tcp", s.adminAddr)
		if err != nil {
			// The public listener is left bound: Shutdown closes it, and a
			// caller that gives up here exits anyway.
			return fmt.Errorf("server: admin listen on %q: %w", s.adminAddr, err)
		}
		s.adminLn = ln
	}
	for _, rl := range s.repoListeners {
		if rl.ln != nil {
			continue
		}
		ln, err := net.Listen("tcp", rl.addr)
		if err != nil {
			return fmt.Errorf("server: listen for repo %q on %q: %w", rl.repo, rl.addr, err)
		}
		if s.tlsCfg != nil {
			// The public listener's TLS, HTTP/1.1 only for the same reason.
			ln = tls.NewListener(ln, s.tlsCfg)
		}
		rl.ln = ln
	}
	return s.listenTunnel()
}

// Addr is the bound address, empty before Listen.
func (s *Server) Addr() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ln == nil {
		return ""
	}
	return s.ln.Addr().String()
}

// URL is how a client on this host reaches the instance: what the guides and
// the log line print.
func (s *Server) URL() string {
	addr := s.Addr()
	if addr == "" {
		return ""
	}
	scheme := "http"
	if s.tlsCfg != nil {
		scheme = "https"
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return scheme + "://" + addr
	}
	if ip := net.ParseIP(host); ip == nil || ip.IsUnspecified() {
		host = "localhost"
	}
	return scheme + "://" + net.JoinHostPort(host, port)
}

// Serve accepts on both listeners until Shutdown is called. A cancelled ctx
// is not an orderly stop: it closes them and drops what is in flight, which
// is what a caller that has given up wants.
//
// It returns when the public listener stops. The admin listener is closed
// then, whatever it was doing: an admin request that outlives the service it
// administers has nothing left to administer.
func (s *Server) Serve(ctx context.Context) error {
	if err := s.Listen(); err != nil {
		return err
	}
	s.mu.Lock()
	ln, adminLn := s.ln, s.adminLn
	s.mu.Unlock()

	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			s.srv.Close()
			s.closeAdmin()
			s.closeRepoListeners()
			s.closeTunnel()
		case <-done:
		}
	}()
	// The repo listeners run beside the public one and stop with it: Shutdown
	// shuts them down together, and a public listener that fails closes them.
	repoDone := make(chan error, len(s.repoListeners))
	for _, rl := range s.repoListeners {
		go func() { repoDone <- rl.srv.Serve(rl.ln) }()
	}
	defer func() {
		for range s.repoListeners {
			if err := <-repoDone; err != nil && !errors.Is(err, http.ErrServerClosed) {
				s.log.Error("a repo listener stopped", "err", err)
			}
		}
	}()
	// The tunnel listener too; Shutdown stops it, and its open tunnels are
	// Shutdown's to end (tunnel spec §8.3), so returning from here only
	// waits for its accept loop.
	defer s.serveTunnel()()
	if adminLn != nil {
		admin := make(chan error, 1)
		go func() { admin <- s.adminSrv.Serve(adminLn) }()
		defer func() {
			s.closeAdmin()
			if err := <-admin; err != nil && !errors.Is(err, http.ErrServerClosed) {
				// Nothing can be returned from here — the public listener's
				// error is the one the caller acts on — so it is logged.
				s.log.Error("the admin listener stopped", "err", err)
			}
		}()
	}
	if err := s.srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		s.closeRepoListeners()
		s.closeTunnel()
		return fmt.Errorf("server: %w", err)
	}
	return nil
}

// Shutdown stops the server the way spec §11.1 asks: /_health answers 503
// for `drain` while requests are still served, so that a load balancer takes
// this node out of rotation; then the listener closes and the requests in
// flight are given `grace` to finish. A cancelled ctx skips the drain — that
// is the second signal — and never shortens the grace: a client in the
// middle of a download is not the reason the operator is in a hurry.
func (s *Server) Shutdown(ctx context.Context, drain, grace time.Duration) error {
	s.draining.Store(true)
	// The admin listener closes at once: it is not behind a load balancer,
	// nothing retries against it, and an operator who asked for a shutdown is
	// not waiting to be taken out of rotation.
	s.closeAdmin()
	// The tunnel listener stops accepting at once too (tunnel spec §8.3),
	// while its open tunnels keep relaying through the drain and the grace;
	// a second signal closes them at once.
	defer s.stopTunnelAccepting(ctx)()
	if drain > 0 {
		t := time.NewTimer(drain)
		defer t.Stop()
		select {
		case <-t.C:
		case <-ctx.Done():
		}
	}
	stop, cancel := context.WithTimeout(context.Background(), grace)
	defer cancel()
	// The repo listeners stop with the public one and under the same grace,
	// all at once, so that the grace is not spent on one listener after
	// another (OCI spec §4.4: they share the drain).
	servers := []*http.Server{s.srv}
	for _, rl := range s.repoListeners {
		servers = append(servers, rl.srv)
	}
	errs := make([]error, len(servers))
	var wg sync.WaitGroup
	for i, srv := range servers {
		wg.Go(func() {
			if err := srv.Shutdown(stop); err != nil {
				// The grace period ran out: what is left is dropped, so that
				// the process can exit and the data directory's lock is
				// released.
				srv.Close()
				errs[i] = err
			}
		})
	}
	wg.Wait()
	// What is left of the grace is the open tunnels', then they are closed.
	s.endTunnels(stop)
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("server: shutdown: %w", err)
	}
	return nil
}

// errorLog turns net/http's own messages into slog records at debug level.
// They describe broken connections, one line each, and would otherwise go
// straight to standard error, beside the structured log.
func errorLog(l *slog.Logger) *log.Logger {
	return log.New(slogWriter{l}, "", 0)
}

type slogWriter struct{ l *slog.Logger }

func (w slogWriter) Write(p []byte) (int, error) {
	w.l.Debug("http", "msg", strings.TrimSpace(string(p)))
	return len(p), nil
}
