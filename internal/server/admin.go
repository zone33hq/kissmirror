package server

import (
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/jonhicks/kissmirror/internal/auth"
	"github.com/jonhicks/kissmirror/internal/config"
)

// The admin listener of spec §11.1. It is a second http.Server on a second
// listener rather than a route of the public one, because what separates the
// two is the socket: the admin API has no authentication in step 1, so the
// only thing standing between it and the internet is which address it binds.
// A route could be reached by anyone who reaches the public port.
//
// It carries no TLS (loopback, and a certificate for 127.0.0.1 is a fiction)
// and it is not drained (nothing load-balances it).

// setUpAdmin builds the second server when there is a handler and an address
// for it, and refuses an address that is not loopback: config.Load refuses
// it first, and this is the backstop for a Config built in code.
func (s *Server) setUpAdmin(o Options) error {
	if o.Admin == nil {
		return nil
	}
	addr := o.AdminListen
	if addr == "" {
		addr = o.Config.AdminListen
	}
	if addr == "" {
		// A handler with nowhere to listen is a wiring mistake, and a silent
		// one: the operator would find out by running `kissmirror admin`.
		return errNoAdminAddr
	}
	if !config.IsLoopback(addr) {
		return fmt.Errorf("admin_listen %q %s", addr, config.AdminNotLoopback)
	}
	s.adminAddr = addr
	s.adminSrv = &http.Server{
		// The same two wrappers the public listener has: a panic in an admin
		// handler must not take the process with it, and the operator's own
		// socket is at least as worth a log line as the anonymous one — only
		// purge and invalidate log themselves, so `ls`, `search` and `status`
		// would otherwise leave no trace at all.
		Handler:           s.recoverer(s.logAdmin(o.Admin)),
		ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout:       readTimeout,
		IdleTimeout:       idleTimeout,
		ErrorLog:          errorLog(s.log),
	}
	return nil
}

// logAdmin writes the one line per request of spec §11.5 for the admin
// listener. It carries listener=admin, so that an operator's own call is
// never read as a client's; only purge and invalidate log themselves, so
// without this `ls`, `search` and `status` leave no trace at all.
//
// The client is the connection's address and nothing else: this socket is on
// loopback and has no reverse proxy in front of it to believe.
func (s *Server) logAdmin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		aw := &adminWriter{ResponseWriter: w}
		started := time.Now()
		next.ServeHTTP(aw, r)
		status := aw.status
		if status == 0 {
			// A handler that wrote nothing: net/http sends 200 with an empty
			// body, and that is what the caller saw.
			status = http.StatusOK
		}
		attrs := []any{"listener", "admin", "method", r.Method, "path", boundedPath(r),
			"status", status, "bytes", aw.n,
			"duration_ms", float64(time.Since(started).Microseconds()) / 1000,
			"client", RemoteAddr(r)}
		if s.authz != nil {
			// The admin socket acts as root (auth spec §6.6), and its lines
			// say so like every other line names its actor (§6.7).
			attrs = append(attrs, "actor", auth.RootName)
		}
		s.log.Info("request", attrs...)
	})
}

// adminWriter records the status and the bytes of one admin answer. The
// public listener's own writer is not used here: it carries the rolling write
// deadline of a large transfer, and this API answers small JSON documents.
type adminWriter struct {
	http.ResponseWriter
	status int
	n      int64
}

func (w *adminWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *adminWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	n, err := w.ResponseWriter.Write(b)
	w.n += int64(n)
	return n, err
}

// wrote says that the header is already gone, which is what the recoverer
// asks before deciding whether it can still send a 500.
func (w *adminWriter) wrote() bool { return w.status != 0 }

// AdminAddr is the bound address of the admin listener, empty when there is
// none or before Listen.
func (s *Server) AdminAddr() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.adminLn == nil {
		return ""
	}
	return s.adminLn.Addr().String()
}

// closeAdmin stops the admin listener at once. It is called from Shutdown,
// from Serve's own cleanup and from the context watcher, so it is idempotent.
func (s *Server) closeAdmin() {
	s.mu.Lock()
	srv := s.adminSrv
	s.mu.Unlock()
	if srv == nil {
		return
	}
	s.adminOnce.Do(func() { srv.Close() })
}

// errNoAdminAddr is the wiring mistake above.
var errNoAdminAddr = errors.New("server: an admin handler was given without an address to listen on (set admin_listen, or Options.AdminListen)")
