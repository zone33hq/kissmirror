package server

import (
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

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
// trusted decides whether the connection's X-Forwarded-For may name the
// client (`trusted_proxies`); nil trusts nobody, which is the default.
func RequestLog(log *slog.Logger, trusted func(remote string) bool) func(*http.Request, string, cache.Outcome, time.Duration) {
	return func(r *http.Request, repo string, o cache.Outcome, took time.Duration) {
		result := string(o.Result)
		if result == "" {
			// A refused method or a client that left has no result; the
			// histogram labels it the same way (spec §6.8).
			result = "none"
		}
		client := ClientAddr(r, trusted)
		attrs := []any{
			"repo", repo,
			"method", r.Method,
			"path", boundedPath(r),
			"status", o.Status,
			"result", result,
			"bytes", o.Bytes,
			"duration_ms", float64(took.Microseconds()) / 1000,
			"client", client,
		}
		// Whenever a header replaced the client address, the connection's own
		// address is logged beside it: even from a trusted proxy the header is
		// a claim the proxy passed on, so the log keeps who really connected.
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

// maxLoggedPath bounds what one log line spends on a path. net/http accepts
// a request line up to MaxHeaderBytes (1 MiB by default), so without a bound
// an anonymous client decides how large every line of the log is.
const maxLoggedPath = 1024

// boundedPath is RequestPath truncated to maxLoggedPath bytes, with a marker
// where it was cut. The cut is made on a rune boundary, so that the line
// stays valid UTF-8 whatever the client sent.
func boundedPath(r *http.Request) string {
	return boundPath(RequestPath(r))
}

func boundPath(p string) string {
	if len(p) <= maxLoggedPath {
		return p
	}
	cut := p[:maxLoggedPath]
	// A truncated or invalid rune at the end is dropped rather than logged as
	// a replacement character.
	for len(cut) > 0 {
		if c, size := utf8.DecodeLastRuneInString(cut); c == utf8.RuneError && size <= 1 {
			cut = cut[:len(cut)-1]
			continue
		}
		break
	}
	return cut + "…"
}

// ClientAddr is the client as the logs name it: the first value of
// X-Forwarded-For when a trusted reverse proxy set one, the connection's
// address otherwise. The port is dropped; it says nothing and changes every
// request.
//
// trusted is asked about the connection's own address (`trusted_proxies`).
// A nil trusted trusts nobody, which is the default of spec §11.5 and the
// only safe one for an anonymous listener: without it any client could
// decide what the log says about it, and a log that can be dictated by the
// thing it records is not evidence.
func ClientAddr(r *http.Request, trusted func(remote string) bool) string {
	if trusted != nil && trusted(r.RemoteAddr) {
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			if first := strings.TrimSpace(strings.Split(xff, ",")[0]); first != "" {
				return first
			}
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
