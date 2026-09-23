package server

import (
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/jonhicks/kissmirror/internal/cache"
)

// RequestLog returns the hook the engine calls once per answered request
// (cache.Options.OnRequest): one line per client request, with the repo, the
// path, the status, the result, the bytes, the duration, the upstream that
// answered and the client's address (spec §11.5).
//
// The path is logged without its query string: a client's query is not part
// of what KissMirror serves, and an upstream's can carry the signature of a
// pre-signed URL (spec §11.5). Nothing here reads a header that could hold a
// credential.
func RequestLog(log *slog.Logger) func(*http.Request, string, cache.Outcome, time.Duration) {
	return func(r *http.Request, repo string, o cache.Outcome, took time.Duration) {
		result := string(o.Result)
		if result == "" {
			// A refused method or a client that left has no result; the
			// histogram labels it the same way (spec §6.8).
			result = "none"
		}
		client := ClientAddr(r)
		attrs := []any{
			"repo", repo,
			"method", r.Method,
			"path", RequestPath(r),
			"status", o.Status,
			"result", result,
			"bytes", o.Bytes,
			"duration_ms", float64(took.Microseconds()) / 1000,
			"client", client,
		}
		// X-Forwarded-For is trusted from anyone, which is right for a log
		// behind a reverse proxy and wrong for anyone who reaches the listener
		// directly. So whenever a header replaced the client address, the
		// connection's own address is logged beside it: a spoofed header adds
		// a line to the log, it never erases who really connected. (A
		// trusted_proxies setting is a later step.)
		if remote := RemoteAddr(r); remote != client {
			attrs = append(attrs, "remote", remote)
		}
		if o.Upstream != "" {
			attrs = append(attrs, "upstream", o.Upstream)
		}
		if o.Aborted() {
			// The body could not be delivered whole and the connection was
			// dropped: the status alone would say 200.
			attrs = append(attrs, "aborted", true)
		}
		log.Info("request", attrs...)
	}
}

// ClientAddr is the client as the logs name it: the first value of
// X-Forwarded-For when a reverse proxy set one, the connection's address
// otherwise. The port is dropped; it says nothing and changes every request.
func ClientAddr(r *http.Request) string {
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		if first := strings.TrimSpace(strings.Split(xff, ",")[0]); first != "" {
			return first
		}
	}
	return RemoteAddr(r)
}

// RemoteAddr is the address the connection really came from, without its
// port. Nothing a client sends can change it.
func RemoteAddr(r *http.Request) string {
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return r.RemoteAddr
}
