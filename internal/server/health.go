package server

import (
	"io"
	"net/http"
)

// serveHealth answers /_health: 200 once the listener is up and the store is
// writable, 503 otherwise and during the shutdown drain, so that a load
// balancer takes this node out before it stops accepting (spec §11.1, §11.5).
//
// It is never cached: a cached health check is a lie by one polling interval.
func (s *Server) serveHealth(w http.ResponseWriter, r *http.Request) {
	if !allowGetHead(w, r) {
		return
	}
	status, body := http.StatusOK, "ok\n"
	switch {
	case s.draining.Load():
		status, body = http.StatusServiceUnavailable, "draining\n"
	case s.health != nil && !s.health():
		status, body = http.StatusServiceUnavailable, "the store is not writable\n"
	}
	h := w.Header()
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if r.Method != http.MethodHead {
		io.WriteString(w, body)
	}
}

// Draining reports whether the shutdown drain has begun.
func (s *Server) Draining() bool { return s.draining.Load() }
