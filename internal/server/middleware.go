package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"runtime/debug"
	"sync/atomic"
	"time"
)

// origPathKey carries the path the client asked for past the strip of the
// repo prefix. A format sees the path from its own root, which is what it
// needs; the request log must name the URL the client used.
type origPathKey struct{}

// RequestPath is the path the client asked for, without its query string. It
// is what the request log and the panic log name, bounded by boundedPath.
func RequestPath(r *http.Request) string {
	if p, ok := r.Context().Value(origPathKey{}).(string); ok {
		return p
	}
	return r.URL.Path
}

// dispatchKey carries the flag the router raises when a request reached a
// repo. The engine logs those, with the repo and the cache result; instrument
// logs the rest, and the flag is how it tells them apart.
type dispatchKey struct{}

// dispatched marks a request as answered by a repo's format.
func dispatched(r *http.Request) {
	if p, ok := r.Context().Value(dispatchKey{}).(*atomic.Bool); ok {
		p.Store(true)
	}
}

// instrument wraps every request in the front door's ResponseWriter, so that
// the status, the bytes and the write deadline are the same for every
// endpoint, formats included; it remembers the path the client asked for; and
// it writes the log line of every request that named no repo.
//
// Until Plan D those requests were silent, because the log was the engine's
// hook and nothing but a repo reaches the engine. An operator debugging a 404
// on /_guides/, a scrape that never arrives or a dashboard nobody can load
// had nothing to read (spec §11.5: one line per client request).
func (s *Server) instrument(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var toRepo atomic.Bool
		ctx := context.WithValue(r.Context(), origPathKey{}, r.URL.Path)
		ctx = context.WithValue(ctx, dispatchKey{}, &toRepo)
		r = r.WithContext(ctx)
		// Once per request, before routing (auth spec §6): every endpoint
		// below reads the finding, and the metric counts it once, with
		// what the endpoint made of it.
		if s.authz != nil {
			var st *authState
			r, st = s.authenticate(r)
			defer func() { s.authRequests.Inc(st.result()) }()
		}
		cw := newWriter(w, s.grace, s.rate, s.chunk)
		// net/http does not clear a write deadline between two requests of
		// the same connection, and it flushes the end of the response after
		// the handler returns: the deadline is set once more here, so that
		// neither that flush nor the next request inherits a deadline this
		// one set for a large write long ago.
		defer cw.deadline(0)
		started := time.Now()
		next.ServeHTTP(cw, r)
		if !toRepo.Load() {
			s.logRequest(r, cw, time.Since(started))
		}
	})
}

// logRequest writes the one line of a request that named no repo. /_health
// and /_metrics are polled every few seconds by a load balancer and by
// Prometheus, so they go to debug: a machine that asks the same question for
// ever is not news, and four info lines a minute for the life of the process
// would bury the ones that are. Anything else is a person, and goes to info.
func (s *Server) logRequest(r *http.Request, cw *writer, took time.Duration) {
	level := slog.LevelInfo
	switch r.URL.Path {
	case "/_health", "/_metrics":
		level = slog.LevelDebug
	}
	status := cw.status
	if status == 0 {
		// A handler that wrote nothing: net/http sends 200 when the body is
		// empty, and that is what the client saw.
		status = http.StatusOK
	}
	if !requestLineWanted(s.logRequests, status, "", false) {
		return
	}
	client := ClientAddr(r, s.trusted)
	attrs := []any{
		"method", r.Method,
		"path", boundedPath(r),
		"status", status,
		"bytes", cw.n,
		"duration_ms", float64(took.Microseconds()) / 1000,
		"client", client,
	}
	if remote := RemoteAddr(r); remote != client {
		attrs = append(attrs, "remote", remote)
	}
	attrs = append(attrs, authAttrs(r)...)
	// The same message as the engine's line, with neither repo nor result:
	// that is what "this request named no repo" looks like in the log.
	s.log.Log(r.Context(), level, "request", attrs...)
}

// recoverer keeps one broken request from taking the process with it.
//
// http.ErrAbortHandler is re-panicked untouched: the engine drops a
// connection that way on purpose, when a body could not be delivered whole
// and the client must see a broken transfer rather than a short file
// (spec §6.6). net/http understands that panic and says nothing about it.
func (s *Server) recoverer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			v := recover()
			if v == nil {
				return
			}
			if err, ok := v.(error); ok && errors.Is(err, http.ErrAbortHandler) {
				panic(v)
			}
			s.log.Error("panic while answering a request",
				"method", r.Method, "path", boundedPath(r), "client", ClientAddr(r, s.trusted),
				"panic", v, "stack", string(debug.Stack()))
			if cw, ok := w.(interface{ wrote() bool }); ok && cw.wrote() {
				// The header is already gone. Finishing the response
				// would hand the client a truncated body that looks
				// complete, which is exactly what §6.7 refuses; the
				// connection is dropped instead, the way the engine
				// drops a transfer it could not finish.
				panic(http.ErrAbortHandler)
			}
			http.Error(w, "internal error", http.StatusInternalServerError)
		}()
		next.ServeHTTP(w, r)
	})
}

// allowGetHead answers 405 to anything but a GET or a HEAD on the fixed
// endpoints. The repos answer it themselves, through the engine, because
// only they can count it against their repo.
func allowGetHead(w http.ResponseWriter, r *http.Request) bool {
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		return true
	}
	w.Header().Set("Allow", "GET, HEAD")
	http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	return false
}
