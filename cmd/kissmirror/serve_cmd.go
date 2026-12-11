package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/zone33hq/kissmirror/internal/admin"
	"github.com/zone33hq/kissmirror/internal/admin/authapi"
	"github.com/zone33hq/kissmirror/internal/admin/hostedapi"
	"github.com/zone33hq/kissmirror/internal/adminui"
	"github.com/zone33hq/kissmirror/internal/authz"
	"github.com/zone33hq/kissmirror/internal/buildinfo"
	"github.com/zone33hq/kissmirror/internal/cache"
	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/dashboard"
	"github.com/zone33hq/kissmirror/internal/format"
	"github.com/zone33hq/kissmirror/internal/format/apt"
	"github.com/zone33hq/kissmirror/internal/format/maven"
	"github.com/zone33hq/kissmirror/internal/hosted"
	"github.com/zone33hq/kissmirror/internal/index"
	"github.com/zone33hq/kissmirror/internal/limiter"
	"github.com/zone33hq/kissmirror/internal/mcp"
	"github.com/zone33hq/kissmirror/internal/metrics"
	"github.com/zone33hq/kissmirror/internal/server"
	"github.com/zone33hq/kissmirror/internal/store"
	"github.com/zone33hq/kissmirror/internal/tunnel"
	"github.com/zone33hq/kissmirror/internal/workers"
)

// shutdownGrace is what requests in flight are given once the listener has
// closed (spec §11.1). The drain before it comes from the configuration. It
// is a variable so that a test can shorten it; nothing else writes it.
var shutdownGrace = 30 * time.Second

// adminLimiterWait replaces the admin UI's wait after five failed sign-ins
// (step-3 spec §6) when it is not zero. The integration test shortens it so
// that it does not wait ten seconds (§10); nothing else writes it, and no flag
// or environment variable reaches it, so a real run always has the ten
// seconds.
var adminLimiterWait time.Duration

// dashboardPublic is the start event and log line of `dashboard: public`.
const dashboardPublic = "the dashboard is public: anyone sees each repo's figures; pulls still follow read rights"

// credentialsWait is the limiter's wait after five failures from one
// address: ten seconds (step-3 spec §6, auth spec §6.2), or adminLimiterWait
// when a test has shortened it.
func credentialsWait() time.Duration {
	if adminLimiterWait > 0 {
		return adminLimiterWait
	}
	return 10 * time.Second
}

// passwordIterations replaces the cost of the password hashes authz makes
// when it is not zero. The tests of this package lower it, as adminLimiterWait
// is lowered; a real run always hashes at auth.DefaultIterations.
var passwordIterations int

func init() {
	register("serve", "serve the configured repositories", runServe)
}

// serveHooks are what a test replaces: the signals that stop the server, and
// a callback once it is listening, which is how a test finds the port when
// `listen` names port 0. A real run leaves both nil.
type serveHooks struct {
	signals <-chan os.Signal
	// ready is called with the public and the admin addresses, in that
	// order; the admin one is empty when there is no admin listener.
	ready func(addr, adminAddr string)
	// events, when set, is handed the event ring before anything is served,
	// so that a test can raise an event no request can provoke (an audit
	// log that fails) and read it back through /, /_status and /_mcp.
	events func(*metrics.Events)
	// hosted, when set, is handed the hosted service and the configuration
	// before anything is served, so that a test can publish into a repo
	// without driving its format's upload over HTTP.
	hosted func(*hosted.Service, *config.Config)
	// server, when set, is handed the server once its listeners are bound,
	// before ready: how a test reads the tunnel listener's and the repo
	// listeners' addresses.
	server func(*server.Server)
	// tunnelDialer, when set, replaces the tunnel listener's dialler, so
	// that a test maps fixture names to the addresses it needs and every
	// connection to a fixture on loopback (tunnel spec §14).
	tunnelDialer *tunnel.Dialer
}

func runServe(args []string, stdout, stderr io.Writer) int {
	return serveWith(args, stdout, stderr, serveHooks{})
}

func serveWith(args []string, _ io.Writer, stderr io.Writer, hooks serveHooks) int {
	const usage = "Usage: kissmirror serve [--config file] [--data dir] [--allow-case-insensitive-fs]"
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(stderr)
	path := fs.String("config", "", "configuration file")
	data := fs.String("data", "", "data directory; overrides `data` in the file")
	allow := fs.Bool("allow-case-insensitive-fs", false, "accept a case-insensitive filesystem (development only)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	cfg, err := config.Load(config.Options{Path: *path, Data: *data})
	if err != nil {
		fmt.Fprintln(stderr, "kissmirror:", err)
		return 1
	}
	log, err := newLogger(cfg.Log, stderr)
	if err != nil {
		fmt.Fprintln(stderr, "kissmirror:", err)
		return 1
	}
	if err := serve(cfg, log, *allow, hooks); err != nil {
		log.Error("kissmirror stopped", "err", err)
		return 1
	}
	return 0
}

// newLogger builds the process logger from `log` (spec §11.5): JSON by
// default, text for a terminal.
func newLogger(c config.Log, w io.Writer) (*slog.Logger, error) {
	var level slog.Level
	if err := level.UnmarshalText([]byte(c.Level)); err != nil {
		return nil, fmt.Errorf("log.level: %q is not a level (debug, info, warn, error)", c.Level)
	}
	opts := &slog.HandlerOptions{Level: level}
	switch strings.ToLower(c.Format) {
	case "text":
		return slog.New(slog.NewTextHandler(w, opts)), nil
	case "", "json":
		return slog.New(slog.NewJSONHandler(w, opts)), nil
	}
	return nil, fmt.Errorf("log.format: %q is not a format (json, text)", c.Format)
}

// serve runs the instance until a signal stops it. Everything it opens is
// closed in the reverse order, so that the data directory's lock is the last
// thing to go — and the workers stop before the index and the store, because
// their last flush writes to both.
func serve(cfg *config.Config, log *slog.Logger, allowCaseInsensitive bool, hooks serveHooks) error {
	// The repos this instance serves, each built-in or own (defaults
	// first-run spec §5.4): after an upgrade, this line is what shows that
	// nothing new was switched on.
	log.Info("repos", "active", cfg.ReposLine())
	st, err := store.OpenFS(cfg.Data, store.FSOptions{AllowCaseInsensitive: allowCaseInsensitive})
	if err != nil {
		return err
	}
	defer st.Close()

	reg, tallies, events := metrics.NewRegistry(), metrics.NewTallies(), metrics.NewEvents()
	registerBuildInfo(reg)
	if hooks.events != nil {
		hooks.events(events)
	}
	if cfg.Dashboard.Public() {
		// Public dashboard spec §4: said once, where the operator looks.
		events.Add(metrics.Event{Level: "info", Message: dashboardPublic})
		log.Info(dashboardPublic)
	}

	// The identities and the audit log (auth spec §5, §8), opened after the
	// store so that the data directory is marked before auth/ is created in
	// it, and closed after everything that writes to them: the audit log's
	// deferred Close runs after the server has drained and the workers have
	// stopped, since defers run in the reverse order.
	az, authStore, auditLog, err := openAuth(cfg, st.Root(), log, reg, events)
	if err != nil {
		return err
	}
	defer auditLog.Close()

	ix := index.NewLate(filepath.Join(st.Root(), index.FileName), st, log, events, reg, time.Now)
	defer ix.Close()

	eng, err := cache.New(cache.Options{
		Config: cfg, Store: st, Index: ix, Registry: reg, Tallies: tallies, Events: events,
		Logger: log, OnRequest: server.RequestLog(log, cfg.TrustsProxy, cfg.Log.Requests),
	})
	if err != nil {
		return err
	}
	defer eng.Close()

	// The engine side of hosted repos (hosted spec §6): its audit records go
	// through authz, fail closed, and an upload short of room asks for the
	// cleanup of a full disk, which evicts proxy objects only (Plan P ruling
	// R22). The workers start below, before anything is served, so the
	// closure always finds them.
	var work *workers.Workers
	hostedSvc, err := hosted.New(hosted.Deps{
		Config: cfg, Store: st, Index: ix, Engine: eng, Audit: az,
		Events: events, Metrics: reg, Logger: log, Now: time.Now,
		Cleanup: func(ctx context.Context) error {
			if work == nil {
				return nil
			}
			// Never behind a pass already running (review I5).
			_, err := work.TryCleanup(ctx, workers.ReasonDisk)
			return err
		},
	})
	if err != nil {
		return err
	}

	if hooks.hosted != nil {
		hooks.hosted(hostedSvc, cfg)
	}

	formats := newFormats(format.Deps{Engine: eng, Index: ix, Logger: log, Events: events, Now: time.Now, Trusted: cfg.TrustsProxy, Config: cfg,
		Hosted: hostedSvc, Registry: reg})
	guideReg := newGuides(formats)

	background, stopBackground := context.WithCancel(context.Background())
	defer stopBackground()

	// The index is opened before the workers start, so that their first
	// aggregates pass — which runs before the first tick — sees the store's
	// figures instead of an index that is not there yet; the rebuild, when one
	// is needed, stays in the index's own goroutine. The workers are stopped
	// before the index and the store, which their last flush writes to.
	ix.Start(background)
	work, err = workers.Start(background, workers.Deps{
		Config: cfg, Store: st, Index: ix, Engine: eng,
		Registry: reg, Tallies: tallies, Events: events, Logger: log,
		TokenUses: authStore, Tokens: az, Audit: auditLog,
		// Retention in the nightly pass, and reconcile's pointers.
		Hosted: hostedSvc,
	})
	if err != nil {
		return err
	}
	// "stopped" comes after this, so it is registered first: the last line of
	// a run must be the one that says the process is down, not an error from
	// the close that happened before it.
	defer log.Info("stopped")
	defer func() {
		if err := work.Close(); err != nil {
			// What is lost is the last period's counters — the stamps and the
			// tallies the final flush could not write, most often because the
			// index was never opened. The process cannot help it and nothing
			// is wrong with the data it served, so it is a warning that names
			// what went, not an error that makes systemd mark the unit failed.
			log.Warn("the last figures could not be written; this period's counters are lost", "err", err)
		}
	}()

	// The tunnel listener's tallies and server (tunnel spec §9.4): the
	// dashboard's closure reads tunnelSrv when a page is built, which is after
	// the listener below exists. Nil with no tunnel listener.
	var tunnelSrv *tunnel.Server
	tunnelTallies := tunnel.NewTallies(time.Now)
	// What is open now, for `tunnel ls` and the admin UI's page (§9.4). Nil
	// with no tunnel listener, which both then say; otherwise it reads
	// tunnelSrv when asked, after the listener below exists.
	var tunnelOpen func() []tunnel.Open
	if cfg.Tunnel.Listen != "" {
		tunnelOpen = func() []tunnel.Open { return tunnelSrv.Open() }
	}
	deps := dashboard.Deps{
		Config: cfg, Source: work, Engine: eng, Events: events, Tallies: tallies, Guides: guideReg,
		IndexReady: ix.Ready, Trusted: cfg.TrustsProxy, Started: time.Now(), Now: time.Now,
		// The built-in repos not listed, which the page offers with the line
		// to add (defaults first-run spec §5.3).
		Catalogue: config.Catalogue(),
		// The repos each viewer can read (auth spec §6.5).
		Authz: az,
		Tunnels: func(repo string) tunnel.Figures {
			f := tunnelTallies.Figures(repo)
			if tunnelSrv != nil {
				f.Open = tunnelSrv.OpenCount(repo)
			}
			return f
		},
	}

	// One service under the admin API and the admin UI (step-3 spec §7): a
	// purge from the browser and a purge from the CLI are the same call.
	svc := admin.NewService(admin.Deps{
		Config: cfg, Store: st, Index: ix, Engine: eng,
		Cleanup: func(ctx context.Context, reason string) (any, error) {
			rep, err := work.RunCleanup(ctx, reason)
			if errors.Is(err, workers.ErrIndexNotReady) {
				// The workers' sentinel is theirs; the status the operator
				// sees is the admin API's, so that every endpoint answers the
				// same 503 and the same sentence.
				err = admin.ErrIndexNotReady
			}
			return rep, err
		},
		Logger: log,
	})

	// The operations of hosted repos (hosted spec §9, §11), one set under
	// the admin socket and the admin UI, like the step-1 service.
	hostedOps := &hostedapi.Ops{Authz: az, Hosted: hostedSvc, Workers: work, Config: cfg}

	// Failed credentials are counted by address, whatever they were offered
	// to (auth spec §6.2): the repos' tokens in the server, the admin UI's
	// sign-in form, one limiter for both.
	failures := limiter.New(time.Now, credentialsWait())

	// The admin UI is always there since the auth step (auth spec §10): users
	// sign in with their own passwords, so "no password, no UI" became "no
	// root and no user, no sign-in", which the UI's own sign-in page says.
	// A non-nil Operator is what makes the signed-out dashboard offer "Sign
	// in".
	var ui *adminui.UI
	{
		// The UI reads the dashboard's document for the events and the
		// upstreams' health, built from the same Deps as / and /_status so
		// that the three always agree. The closure reads deps when a page is
		// rendered, after the Operator below has been set.
		ui = adminui.New(adminui.Deps{
			Config:   cfg,
			Authz:    az,
			Audit:    auditLog,
			AuditDir: filepath.Join(st.Root(), "audit"),
			Service:  svc,
			Status:   func() dashboard.StatusDoc { return dashboard.Build(deps) },
			Guides:   guideReg,
			Trusted:  cfg.TrustsProxy,
			// The limiter counts failures by the address the request log
			// writes, `trusted_proxies` honoured (§6).
			ClientAddr: func(r *http.Request) string { return server.ClientAddr(r, cfg.TrustsProxy) },
			// A sign-in that sent the password in clear is recorded in the
			// ring /_status and the events pages read (§4).
			Events:  events,
			Logger:  log,
			Limiter: failures,
			// The retention pages (hosted spec §9.4, §9.5).
			Hosted: hostedOps,
			// The open-tunnel page (tunnel spec §9.4).
			Tunnels: tunnelOpen,
		})
		deps.Operator = ui
	}

	statusHandler := dashboard.StatusHandler(deps)
	// `dashboard: false` replaces the page with the server's one-line text
	// page; /_status is not a page and stays either way, because it is what
	// `admin status` and any monitoring read (spec §11.1, §11.3).
	var pageHandler http.Handler
	if cfg.Dashboard.Enabled() {
		pageHandler = dashboard.Handler(deps)
	}
	// The admin socket acts as root (auth spec §6.6): the identity
	// endpoints, and the step-1 ones through authz, so that a purge from the
	// CLI is audited like one from the UI.
	adminHandler := authapi.Handler(authapi.Options{
		Authz: az, Audit: auditLog, Store: authStore, Admin: svc, Config: cfg, Status: statusHandler, Data: st.Root(),
		Hosted:  hostedOps,
		Tunnels: tunnelOpen,
	})

	// The tunnel listener (tunnel spec §5), only when tunnel.listen is set:
	// otherwise nothing of it exists and no port is added (§14, criterion
	// 1). It shares the limiter, so that a token tried on the tunnel
	// listener and one tried on a repo add up (§6.2), and the registry, the
	// events, the authorisation and the log of every other listener.
	if cfg.Tunnel.Listen != "" {
		dialer := hooks.tunnelDialer
		if dialer == nil {
			dialer = &tunnel.Dialer{Resolver: tunnel.ResolverFor(cfg.Tunnel.Resolver)}
		}
		tunnelSrv = tunnel.New(tunnel.Options{
			Config: cfg, Authz: az, Audit: az, Limiter: failures, Dialer: dialer,
			Registry: reg, Events: events, Logger: log, Now: time.Now,
			Observe: tunnelTallies.Observe, Opened: tunnelTallies.Opened,
		})
	}

	srv, err := server.New(server.Options{
		Config: cfg, Engine: eng, Formats: formats, Guides: guideReg,
		Registry: reg, Logger: log,
		Health:    func() bool { return writable(st) },
		Now:       time.Now,
		Dashboard: pageHandler,
		Status:    statusHandler,
		Admin:     adminHandler,
		AdminUI:   ui.Handler(),
		Authz:     az,
		Limiter:   failures,
		// /_guides/ shows a signed-in person the repos they can read, like
		// the dashboard (auth spec §6.5).
		Session: ui.Caller,
		// The read-only MCP endpoint (auth spec §9), on the main listener
		// only. MCP is given the unguarded service and wraps it per request
		// with authz.Admin; the full status document, which it filters; and
		// it answers its own 401s.
		MCP: mcp.New(mcp.Deps{
			Authz: az, Admin: svc, Status: func() dashboard.StatusDoc { return dashboard.Build(deps) },
			Events: events, Guides: guideReg, Config: cfg, Audit: auditLog, Logger: log,
		}),
		Tunnel: tunnelSrv,
	})
	if err != nil {
		return err
	}
	// The listeners are bound before anything is served, so that the
	// addresses they really took — `listen` may name port 0 — are in the
	// first log line, and so that a port in use stops the process at start.
	if err := srv.Listen(); err != nil {
		return err
	}
	log.Info("listening", "addr", srv.Addr(), "url", srv.URL(), "admin", srv.AdminAddr(),
		"version", buildinfo.Version, "repos", len(cfg.Repos), "data", st.Root(),
		"tls", cfg.TLS.Enabled(), "dashboard", string(cfg.Dashboard))
	// One more line per repo with a listener of its own (OCI spec §4.4), so
	// that the port each one took is in the log beside the public one's.
	for _, repo := range cfg.Repos {
		if addr := srv.RepoAddr(repo.Name); addr != "" {
			log.Info("listening", "repo", repo.Name, "addr", addr, "tls", cfg.TLS.Enabled())
		}
	}
	if addr := srv.TunnelAddr(); addr != "" {
		log.Info("listening", "tunnel", addr, "tls", cfg.TLS.Enabled())
	}
	warnPlainHTTP(cfg, len(az.Snapshot().Tokens()) > 0, len(az.Snapshot().Users()) > 0, log)
	warnNPMWithoutServices(cfg, log, events)
	warnAPTWithoutCompanions(cfg, log, events)
	warnMavenGroupNames(cfg, log, events)
	warnTunnel(cfg, az, log, events)
	warnOllamaUpstream(cfg, log)
	warnOpenProbe(az, log)
	if hooks.server != nil {
		hooks.server(srv)
	}
	if hooks.ready != nil {
		hooks.ready(srv.Addr(), srv.AdminAddr())
	}

	served := make(chan error, 1)
	go func() { served <- srv.Serve(context.Background()) }()

	signals := hooks.signals
	if signals == nil {
		ch := make(chan os.Signal, 2)
		signal.Notify(ch, syscall.SIGINT, syscall.SIGTERM)
		defer signal.Stop(ch)
		signals = ch
	}
	select {
	case err := <-served:
		// The server stopped serving on its own, its handlers not drained:
		// the next start resyncs the hosted part (Plan S ruling S107).
		ix.Abandon()
		return err
	case sig := <-signals:
		log.Info("shutting down", "signal", sig.String(), "drain", time.Duration(cfg.ShutdownDrain).String())
	}

	// A second signal skips the drain (spec §11.1); it never shortens the
	// grace period, so a download in progress still ends cleanly.
	skip, stopWatching := context.WithCancel(context.Background())
	defer stopWatching()
	go func() {
		select {
		case sig := <-signals:
			log.Warn("the drain is skipped", "signal", sig.String())
			stopWatching()
		case <-skip.Done():
		}
	}()
	err = srv.Shutdown(skip, time.Duration(cfg.ShutdownDrain), shutdownGrace)
	// Serve returns nil once Shutdown has stopped it: an error is a listener
	// that failed on its own, which the stop reports when Shutdown has none.
	if serr := <-served; err == nil {
		err = serr
	}
	if err != nil {
		// Handlers cut after the grace go on running (net/http does not
		// stop them), and a hosted commit one makes once the index is
		// closed leaves no row and no mark: the stop is not recorded as
		// clean, and the next start resyncs the hosted part (Plan S ruling
		// S107, re-review 1 M-new-2). The deferred ix.Close reads this.
		ix.Abandon()
	}
	stopBackground()
	if errors.Is(err, context.DeadlineExceeded) {
		// The grace ran out and what was still in flight was cut: that is the
		// designed end of a shutdown (spec §11.1), not a failure of the
		// process. Reporting it as one makes systemd mark every busy restart
		// `failed` and an orchestrator count it as a crash.
		log.Warn("requests still in flight were cut after the grace", "grace", shutdownGrace.String())
		err = nil
	}
	return err
}

// plainHTTPStart is the start-up warning of step-3 spec §4, which since the
// auth step covers the tokens too (auth spec §15).
const plainHTTPStart = "the listener is plain HTTP: every sign-in to the admin UI and every token a client sends will cross the network in clear; put TLS on the listener, or in front of it with the proxy in trusted_proxies forwarding X-Forwarded-Proto"

// warnPlainHTTP logs the start-up warning of step-3 spec §4 when a
// credential can reach this instance, the admin UI being enabled, tokens
// existing, or users existing, who sign in with passwords whether or not
// root has one (final review), with neither TLS on the listener nor a trusted proxy: no
// credential can then arrive protected, and the trusted network is the only
// protection it has (§9). With a trusted proxy the instance may well sit
// behind one that terminates TLS, which the configuration cannot tell, so it
// says nothing; the UI itself records the event when a sign-in does arrive
// in clear, which is the finding, rather than at every start. The log line
// names neither a password, nor its file, nor a token.
func warnPlainHTTP(cfg *config.Config, tokens, users bool, log *slog.Logger) {
	if !(cfg.AdminUI.Enabled() || tokens || users) || cfg.TLS.Enabled() || len(cfg.TrustedProxies) > 0 {
		return
	}
	log.Warn(plainHTTPStart)
}

// warnNPMWithoutServices logs one warning line and records one event for
// each npm repo that has no upstream with services (npm spec §5.2). Such a
// repo installs normally, but its audit and search requests have nowhere to
// be forwarded and answer 404 (§4.5); the operator who turned services off,
// or listed only private registries, learns it at start rather than from a
// developer's `npm audit`. It is a warning and not a refusal, because keeping
// a lockfile's package list inside the network is a legitimate choice.
func warnNPMWithoutServices(cfg *config.Config, log *slog.Logger, events *metrics.Events) {
	for _, repo := range cfg.Repos {
		if repo.Format != config.FormatNPM {
			continue
		}
		if slices.ContainsFunc(repo.Upstreams, func(u *config.Upstream) bool { return u.Services }) {
			continue
		}
		msg := "the npm repo " + repo.Name + " has no upstream with services: audit and search will answer 404"
		log.Warn(msg, "repo", repo.Name)
		events.Add(metrics.Event{Level: "warn", Repo: repo.Name, Message: msg})
	}
}

// warnAPTWithoutCompanions logs one warning line and records one event for
// each companion a distribution's archive repo is listed without: debian's
// debian-security, ubuntu's ubuntu-security and ubuntu-ports (apt spec
// §5.1). They exist only when listed (defaults spec §8), and the repo's
// guide then leaves that line of a sources file on the upstream (§9.1):
// the machines still take their security updates, but not from the mirror,
// which the operator learns at start rather than from a firewall log. It is
// a warning and not a refusal, because mirroring the archive alone is a
// legitimate choice.
func warnAPTWithoutCompanions(cfg *config.Config, log *slog.Logger, events *metrics.Events) {
	for _, u := range apt.UnlistedCompanions(cfg) {
		msg := "the " + u.Repo + " repo is listed without " + u.Companion + ": its guide sends " + u.Carries + " straight to the upstream"
		log.Warn(msg, "repo", u.Repo)
		events.Add(metrics.Event{Level: "warn", Repo: u.Repo, Message: msg})
	}
}

// warnMavenGroupNames logs one warning line and records one event for each
// names entry of a maven upstream written as a groupId:artifactId (maven
// spec §5.3): pins on a maven repo match paths, so the entry pins nothing,
// which the operator learns at start rather than from a build that never
// reaches the company repository. `kissmirror config check` says the same.
func warnMavenGroupNames(cfg *config.Config, log *slog.Logger, events *metrics.Events) {
	for _, w := range maven.NameWarnings(cfg) {
		log.Warn(w.Message, "repo", w.Repo)
		events.Add(metrics.Event{Level: "warn", Repo: w.Repo, Message: w.Message})
	}
}

// warnTunnel logs one warning line and records one event for each thing
// about the tunnel listener the start says without refusing (tunnel spec
// §4.3, §5.2, §6.3): a listener with no tunnel repo, a tunnel host an
// enabled upstream also reaches, a plain-HTTP listener, and each tunnel repo
// granted to anonymous while it sets no clients, a grant that serves no one
// and that the operator learns about here rather than from a client's 407.
// `kissmirror config check` says the first three, which need no identity.
func warnTunnel(cfg *config.Config, az *authz.Service, log *slog.Logger, events *metrics.Events) {
	ws := cfg.TunnelWarnings()
	for _, repo := range az.AnonymousTunnelGrants() {
		ws = append(ws, config.Warning{Repo: repo,
			Message: "anonymous is granted tunnel repo " + repo + ", which sets no clients: requests without credentials are refused (tunnel spec §6.3)"})
	}
	for _, w := range ws {
		if w.Repo != "" {
			log.Warn(w.Message, "repo", w.Repo)
		} else {
			log.Warn(w.Message)
		}
		events.Add(metrics.Event{Level: "warn", Repo: w.Repo, Message: w.Message})
	}
}

// ollamaPullWarning is the start-up warning of AI spec §14.5.
const ollamaPullWarning = "an oci repo has registry.ollama.ai as an upstream, but `ollama pull` through KissMirror is not supported yet: the Ollama client needs the registry to redirect downloads to another host. Download the model's GGUF file through an hf repo instead (the hf guide \"Use a model with Ollama\")"

// ollamaRegistry is the host of Ollama's registry, which the Ollama client
// pulls from.
const ollamaRegistry = "registry.ollama.ai"

// warnOllamaUpstream logs one warning line, naming every oci repo with an
// upstream at registry.ollama.ai (AI spec §14.5). The registry side of such
// a repo answers, but the Ollama client wants each blob GET redirected to
// another host, which the mirror does not do yet (§12): the operator learns
// it at start rather than from a user's failed pull. It is a warning and
// not a refusal, because the configuration is valid and will work once the
// mirror has that second host. No event is recorded: the line is about
// Ollama's client, not about the repos' health.
func warnOllamaUpstream(cfg *config.Config, log *slog.Logger) {
	var repos []string
	for _, repo := range cfg.Repos {
		if repo.Format != config.FormatOCI {
			continue
		}
		if slices.ContainsFunc(repo.Upstreams, func(u *config.Upstream) bool {
			p, err := url.Parse(u.URL)
			return err == nil && strings.EqualFold(p.Hostname(), ollamaRegistry)
		}) {
			repos = append(repos, repo.Name)
		}
	}
	if len(repos) > 0 {
		log.Warn(ollamaPullWarning, "repos", repos)
	}
}

// warnOpenProbe logs one warning line when the main listener's /v2/ is
// open to anonymous while hosted oci repos are pushed to through it (Plan S
// ruling S48): podman, skopeo and buildah never send their login there.
// The dashboard says the same, live, to whoever reads those repos; no event
// is recorded, since an event would name the hosted repos to viewers that
// read none of them.
func warnOpenProbe(az *authz.Service, log *slog.Logger) {
	if p, ok := az.OpenProbe(); ok {
		log.Warn(p.Warning(), "repos", p.Hosted, "open", p.Open)
	}
}

// writable probes the store the way /_health promises: a temporary file that
// is created and removed. A read-only mount or a full disk fails here, which
// is what takes the node out of a load balancer's rotation (spec §11.5).
func writable(st store.Store) bool {
	f, err := st.TempFile()
	if err != nil {
		return false
	}
	store.Discard(f)
	return true
}
