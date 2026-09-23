package cache

import (
	"io"
	"net/http"

	"github.com/jonhicks/kissmirror/internal/upstream"
)

// Headers of the client's request that a pass-through forwards, and headers
// of the upstream's answer that it relays.
var (
	forwardedHeaders = []string{"Range", "If-Range", "If-None-Match", "If-Modified-Since"}
	// Content-Encoding is relayed because a pass-through hands the client the
	// upstream's own bytes: the framing of those bytes goes with them, or the
	// client cannot decode what it is given.
	relayedHeaders = []string{"Content-Type", "Content-Encoding", "Content-Length", "Content-Range", "Accept-Ranges", "ETag", "Last-Modified"}
)

// passthrough proxies one request to the upstream without caching it: a
// Range or a HEAD for an object that is not cached, an object that cannot be
// stored, or a disk that is nearly full (spec §6.6, §10). It returns the
// upstream's status, 0 when the upstream could not be reached; in that case
// nothing was written.
//
// The status and the headers are relayed before the body is known to be
// whole, which is what a proxy does. A body that then breaks drops the
// connection, so an HTTP/1.1 client sees a truncated answer; a client below
// HTTP/1.1 whose answer carries no length cannot tell, and nothing here can
// change that — the upstream's framing is the client's only evidence.
func (e *Engine) passthrough(w http.ResponseWriter, r *http.Request, c *upstream.Client, rawurl string) (Outcome, int) {
	header := http.Header{}
	for _, k := range forwardedHeaders {
		if v := r.Header.Get(k); v != "" {
			header.Set(k, v)
		}
	}
	resp, err := c.Fetch(r.Context(), r.Method, rawurl, header)
	if err != nil {
		return Outcome{}, 0
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone || resp.StatusCode >= 500 {
		// Nothing relays this body; a bounded drain gives the connection back.
		upstream.Drain(resp.Body)
		return Outcome{}, resp.StatusCode // the caller decides: next candidate, 404 or 502
	}
	h := w.Header()
	for _, k := range relayedHeaders {
		if v := resp.Header.Get(k); v != "" {
			h.Set(k, v)
		}
	}
	h.Set(CacheHeader, string(Passthrough))
	cw := &countingWriter{ResponseWriter: w}
	cw.WriteHeader(resp.StatusCode)
	if r.Method != http.MethodHead {
		if _, err := io.Copy(cw, resp.Body); err != nil {
			// The declared length was not delivered: the connection is
			// dropped, so that the client sees a truncated answer, not a
			// short file.
			return Outcome{Result: Passthrough, Status: resp.StatusCode, Upstream: c.Upstream.Name, Bytes: cw.n, abort: true}, resp.StatusCode
		}
	}
	return Outcome{Result: Passthrough, Status: resp.StatusCode, Upstream: c.Upstream.Name, Bytes: cw.n}, resp.StatusCode
}
