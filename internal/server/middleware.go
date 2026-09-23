package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"runtime/debug"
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

// instrument wraps every request in the front door's ResponseWriter, so that
// the status, the bytes and the write deadline are the same for every
// endpoint, formats included, and remembers the path the client asked for.
func (s *Server) instrument(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r = r.WithContext(context.WithValue(r.Context(), origPathKey{}, r.URL.Path))
		cw := newWriter(w, s.grace, s.rate, s.chunk)
		// net/http does not clear a write deadline between two requests of
		// the same connection, and it flushes the end of the response after
		// the handler returns: the deadline is set once more here, so that
		// neither that flush nor the next request inherits a deadline this
		// one set for a large write long ago.
		defer cw.deadline(0)
		next.ServeHTTP(cw, r)
	})
}

// recoverer keeps one broken request from taking the process with it.
//
// http.ErrAbortHandler is re-panicked untouched: the engine drops a
// connection that way on purpose, when a body could not be delivered whole
// and the client must see a broken transfer rather than a short file
// (spec §6.6). net/http understands that panic and says nothing about it.
func recoverer(log *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer func() {
				v := recover()
				if v == nil {
					return
				}
				if err, ok := v.(error); ok && errors.Is(err, http.ErrAbortHandler) {
					panic(v)
				}
				log.Error("panic while answering a request",
					"method", r.Method, "path", boundedPath(r), "client", ClientAddr(r),
					"panic", v, "stack", string(debug.Stack()))
				if cw, ok := w.(*writer); ok && cw.status != 0 {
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
