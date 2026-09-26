package server

import (
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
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
// requests is `log.requests`: which lines are written at all (see
// requestLineWanted); the hook still runs for every request, so the metrics
// and the tallies it feeds never depend on it.
func RequestLog(log *slog.Logger, trusted func(remote string) bool, requests string) func(*http.Request, string, cache.Outcome, time.Duration) {
	return func(r *http.Request, repo string, o cache.Outcome, took time.Duration) {
		result := string(o.Result)
		if result == "" {
			// A refused method or a client that left has no result; the
			// histogram labels it the same way (spec §6.8).
			result = "none"
		}
		if !requestLineWanted(requests, o.Status, result, o.Aborted()) {
			return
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
		// Who asked (auth spec §6.7): the front door's finding travels in
		// the request's context, which the format hands the engine.
		attrs = append(attrs, authAttrs(r)...)
		if o.Aborted() {
			// The body could not be delivered whole and the connection was
			// dropped: the status alone would say 200.
			attrs = append(attrs, "aborted", true)
		}
		log.Info("request", attrs...)
	}
}

// requestLineWanted is the selection `log.requests` makes (spec §11.5). A
// mirror in front of a build farm serves tens of thousands of clean hits a
// second, and a line for each costs cores and disk for information nobody
// reads at that rate; the lines that are read are the ones about something
// going wrong. "all" (and an unset value) keeps every line; "errors" keeps a
// status of 400 or more, a stale answer (an upstream failure was papered
// over with a held copy) and a transfer that was cut; "none" keeps nothing.
// A line with no result — a request that named no repo — is kept under
// "errors" by its status alone.
func requestLineWanted(mode string, status int, result string, aborted bool) bool {
	switch mode {
	case config.LogRequestsNone:
		return false
	case config.LogRequestsErrors:
		return status >= 400 || result == string(cache.Stale) || aborted
	default:
		return true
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

// ClientAddr is the client as the logs name it: the rightmost element of
// X-Forwarded-For that no trusted proxy accounts for, when the connection
// itself comes from a trusted proxy; the connection's own address otherwise.
// The port is dropped; it says nothing and changes every request.
//
// Rightmost-untrusted, not leftmost: a proxy *appends* the peer it saw, so a
// client that sends a header of its own puts its string at the front of the
// list. Taking the first element would let the thing being recorded dictate
// what the log says about it — exactly what `trusted_proxies` exists to
// prevent. Walking from the right and stopping at the first element no
// trusted proxy vouches for yields the address the innermost trusted hop
// really saw, however much the client prepended.
//
// The value must parse as an IP address; anything else — and any element left
// of something that does not parse — is a claim rather than an address, and
// the peer is used instead. An IPv6 zone is dropped: it names an interface of
// the machine that wrote it, not the client.
//
// trusted is asked about the connection's own address and about each element
// (`trusted_proxies`). A nil trusted trusts nobody, which is the default of
// spec §11.5 and the only safe one for an anonymous listener.
func ClientAddr(r *http.Request, trusted func(remote string) bool) string {
	peer := RemoteAddr(r)
	if trusted == nil || !trusted(r.RemoteAddr) {
		return peer
	}
	hops := strings.Split(r.Header.Get("X-Forwarded-For"), ",")
	for i := len(hops) - 1; i >= 0; i-- {
		hop := strings.TrimSpace(hops[i])
		if zone := strings.IndexByte(hop, '%'); zone >= 0 {
			hop = hop[:zone]
		}
		if hop == "" {
			continue
		}
		if trusted(hop) {
			continue
		}
		if net.ParseIP(hop) == nil {
			// Whatever a client wrote. Nothing to its left can be believed
			// either: the list is only as good as its rightmost real hop.
			break
		}
		return hop
	}
	return peer
}

// RemoteAddr is the address the connection really came from, without its
// port. Nothing a client sends can change it.
func RemoteAddr(r *http.Request) string {
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return r.RemoteAddr
}
