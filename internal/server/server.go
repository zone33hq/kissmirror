// Package server is the public listener of spec §11.1: the routing of
// /<repo>/… to the repo's format, the fixed endpoints (/, /_health,
// /_metrics, /_guides/), the request log, and the shutdown with a drain.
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
// the rolling write deadline of ruling 3 is set on the connection, and over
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

	"github.com/jonhicks/kissmirror/internal/buildinfo"
	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/format"
	"github.com/jonhicks/kissmirror/internal/guides"
	"github.com/jonhicks/kissmirror/internal/metrics"
)

// Timeouts of the public listener (Plan C ruling 3). Bodies are never read,
// so ReadTimeout only bounds a client that opened a connection and stalled.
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

	// engine and now are not read by any endpoint of this step. /_status and
	// the dashboard of §11.3 read them, and the Options they arrive in are
	// fixed, so they are kept here rather than dropped and added back.
	engine *cache.Engine
	now    func() time.Time

	mu sync.Mutex
	ln net.Listener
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
	}

	repos := map[string]http.Handler{}
	for _, repo := range o.Config.Repos {
		f := o.Formats[repo.Format]
		if f == nil {
			return nil, fmt.Errorf("server: repo %q has format %q, which this build does not serve", repo.Name, repo.Format)
		}
		repos[repo.Name] = repoHandler(repo.Name, f.Handler(repo))
	}
	var guideHandler http.Handler
	if o.Guides != nil {
		guideHandler = guides.Handler(o.Guides, o.Config)
	}
	s.handler = s.instrument(recoverer(o.Logger)(s.router(repos, guideHandler, o.Registry)))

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
	return s, nil
}

// Handler is the whole stack, from the front door's ResponseWriter to the
// formats. Tests and later steps that serve it themselves use it; Serve uses
// the same value.
func (s *Server) Handler() http.Handler { return s.handler }

// router dispatches a request to a repo or to a fixed endpoint. Repo names
// cannot begin with '_' (store.ValidateRepo), so the reserved paths of spec
// §8.1 collide with nothing.
func (s *Server) router(repos map[string]http.Handler, guideHandler http.Handler, reg *metrics.Registry) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		switch {
		case p == "/":
			s.serveRoot(w, r)
		case strings.HasPrefix(p, "/_"):
			switch {
			case p == "/_health":
				s.serveHealth(w, r)
			case p == "/_metrics":
				serveMetrics(w, r, reg)
			case guideHandler != nil && (p == strings.TrimSuffix(guides.Path, "/") || strings.HasPrefix(p, guides.Path)):
				guideHandler.ServeHTTP(w, r)
			default:
				// /_status and the dashboard belong to a later step.
				http.NotFound(w, r)
			}
		default:
			name, _, _ := strings.Cut(strings.TrimPrefix(p, "/"), "/")
			if h := repos[name]; h != nil {
				h.ServeHTTP(w, r)
				return
			}
			// An unknown or disabled repo answers 404 (spec §8.1). It is not
			// counted against any repo: there is none.
			http.NotFound(w, r)
		}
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

// serveRoot is the one-line page of Plan C: the dashboard of §11.3 is a later
// step, and an instance must still say what it is and where its guides are.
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

// Listen binds the public listener. It is separate from Serve so that the
// bound address is known before the first request: `listen` may name port 0,
// and the operator — or a test — reads the port that was chosen.
func (s *Server) Listen() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ln != nil {
		return nil
	}
	ln, err := net.Listen("tcp", s.cfg.Listen)
	if err != nil {
		return fmt.Errorf("server: listen on %q: %w", s.cfg.Listen, err)
	}
	if s.tlsCfg != nil {
		// HTTP/1.1 only, on purpose: see the package comment. srv.Serve on a
		// TLS listener negotiates nothing else, where srv.ServeTLS would add
		// h2 and with it a second deadline model.
		ln = tls.NewListener(ln, s.tlsCfg)
	}
	s.ln = ln
	return nil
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

// Serve accepts until Shutdown is called. A cancelled ctx is not an orderly
// stop: it closes the listener and drops what is in flight, which is what a
// caller that has given up wants.
func (s *Server) Serve(ctx context.Context) error {
	if err := s.Listen(); err != nil {
		return err
	}
	s.mu.Lock()
	ln := s.ln
	s.mu.Unlock()

	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			s.srv.Close()
		case <-done:
		}
	}()
	if err := s.srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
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
	if err := s.srv.Shutdown(stop); err != nil {
		// The grace period ran out: what is left is dropped, so that the
		// process can exit and the data directory's lock is released.
		s.srv.Close()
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
