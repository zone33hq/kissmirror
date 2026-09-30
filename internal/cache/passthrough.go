package cache

import (
	"io"
	"net/http"

	"github.com/zone33hq/kissmirror/internal/upstream"
)

// Headers of the client's request that a pass-through forwards, and headers
// of the upstream's answer that it relays.
var (
	// Accept is forwarded because the negotiation is the upstream's (step-1
	// spec §2): a registry chooses the manifest format by it (OCI spec §6.3).
	forwardedHeaders = []string{"Range", "If-Range", "If-None-Match", "If-Modified-Since", "Accept"}
	// Content-Encoding is relayed because a pass-through hands the client the
	// upstream's own bytes: the framing of those bytes goes with them, or the
	// client cannot decode what it is given. Docker-Content-Digest is what a
	// registry client checks a manifest against; Link carries the pagination
	// of a tags list, and OCI-Filters-Applied what a referrers answer
	// filtered (OCI spec §4.3).
	relayedHeaders = []string{"Content-Type", "Content-Encoding", "Content-Length", "Content-Range", "Accept-Ranges", "ETag", "Last-Modified",
		"Docker-Content-Digest", "Link", "OCI-Filters-Applied"}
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
	return e.relay(w, r, source{client: c, url: rawurl}, ownURL)
}

// relay is passthrough for the upstream request a source describes: the GET
// or the HEAD of a blob goes through FetchBlob, whose redirects are the
// registry's (OCI spec §7.2). at carries what the format asks of the answer:
// its ETag in place of the upstream's, and no-cache (FileRequest).
func (e *Engine) relay(w http.ResponseWriter, r *http.Request, src source, at under) (Outcome, int) {
	c := src.client
	// The source's own headers (the Accept a manifest is asked with) are the
	// default; what the client sent wins.
	header := src.header.Clone()
	if header == nil {
		header = http.Header{}
	}
	for _, k := range forwardedHeaders {
		if v := r.Header.Get(k); v != "" {
			header.Set(k, v)
		}
	}
	if at.etag != "" {
		// The client's conditions name the answer's ETag, not the upstream's
		// (the Hub's CDN names a file by its Xet hash): none of them reaches
		// the upstream, and a Range is kept only when its If-Range names the
		// ETag, which is what the upstream's bytes are. If-None-Match,
		// If-Modified-Since and If-Range are all deleted: an upstream 304 on a
		// date never carries the format's ETag, or the client would keep a
		// stale file under the new validator.
		header.Del("If-None-Match")
		header.Del("If-Modified-Since")
		header.Del("If-Range")
		if ir := r.Header.Get("If-Range"); ir != "" && ir != at.etag {
			header.Del("Range")
		}
	}
	resp, err := src.fetch(r.Context(), r.Method, header)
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
	if at.etag != "" {
		// The file, whole or in part, carries the format's ETag; anything
		// else the upstream says carries none, since its own is foreign.
		switch resp.StatusCode {
		case http.StatusOK, http.StatusPartialContent, http.StatusNotModified:
			h.Set("ETag", at.etag)
		default:
			h.Del("ETag")
		}
	}
	if at.mutable {
		h.Set("Cache-Control", "no-cache")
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
