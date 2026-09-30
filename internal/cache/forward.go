package cache

import (
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/upstream"
)

// maxForwardAnswer is the largest answer Forward relays, the cap of a page
// (npm spec §4.5). An answer is read whole before anything is sent, so that
// one that breaks or runs over is a clean 502 rather than a truncated body;
// the audit report of a large lockfile is a few MiB. Tests lower it.
var maxForwardAnswer int64 = upstream.MaxPage

// ForwardRequest names a request relayed to one upstream and back, never
// stored: npm's audit and search (npm spec §4.5).
type ForwardRequest struct {
	Repo     *config.Repo
	Upstream *config.Upstream
	URL      string // the upstream URL, query string included when the caller wants it
	MaxBody  int64  // the request body cap; 413 beyond
	// Headers are the answer's headers relayed besides Content-Type and
	// Content-Encoding, whatever the status: the Hub's X-Error-Code and
	// X-Error-Message, which huggingface_hub reads its errors from (AI spec
	// §5.4; the review of Plan U, U-M2). None for npm.
	Headers []string
}

// Forward relays a GET or a POST to q.URL through the upstream's client and
// relays the answer back. The request body, read up to q.MaxBody (413
// beyond, before the upstream is asked), goes with the request's
// Content-Type and Accept, and nothing else the client sent: its
// Authorization in particular never reaches an upstream, which gets its own
// credentials from the configuration (npm spec §4.6). The answer's status,
// Content-Type, or its absence, and body come back, whatever the status; an
// upstream that cannot be reached, an open breaker or an answer over 64 MiB
// is a 502.
//
// It is counted as a pass-through of that upstream. The deny list and the
// pins do not apply: the request names no package, and the format has chosen
// the upstream (npm spec §5.2).
func (e *Engine) Forward(w http.ResponseWriter, r *http.Request, q ForwardRequest) (out Outcome) {
	defer e.finish(r, q.Repo.Name, &out, time.Now())
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return Outcome{Status: http.StatusMethodNotAllowed}
	}
	c := e.client(q.Repo.Name, q.Upstream)
	if c == nil {
		return Fail(w, http.StatusInternalServerError, Failed, q.Upstream.Name, "unknown upstream")
	}
	header := http.Header{}
	for _, k := range []string{"Content-Type", "Accept"} {
		if v := r.Header.Get(k); v != "" {
			header.Set(k, v)
		}
	}
	var resp *http.Response
	var err error
	if r.Method == http.MethodPost {
		body, refused, ok := readBody(w, r, q.MaxBody)
		if !ok {
			return refused
		}
		resp, err = c.Post(r.Context(), q.URL, header, body)
	} else {
		resp, err = c.Fetch(r.Context(), http.MethodGet, q.URL, header)
	}
	if err != nil {
		if r.Context().Err() != nil {
			return Outcome{Status: clientClosedRequest, Upstream: q.Upstream.Name}
		}
		return Fail(w, http.StatusBadGateway, Failed, q.Upstream.Name, "the upstream failed")
	}
	defer resp.Body.Close()
	answer, err := io.ReadAll(io.LimitReader(resp.Body, maxForwardAnswer+1))
	switch {
	case err != nil && r.Context().Err() != nil:
		return Outcome{Status: clientClosedRequest, Upstream: q.Upstream.Name}
	case err != nil:
		return Fail(w, http.StatusBadGateway, Failed, q.Upstream.Name, "the upstream failed")
	case int64(len(answer)) > maxForwardAnswer:
		return Fail(w, http.StatusBadGateway, Failed, q.Upstream.Name, "the upstream's answer is too large to relay")
	}
	h := w.Header()
	// Content-Encoding goes with the bytes, as for a pass-through: the client
	// asked identity through Fetch and Post, but an upstream that encodes
	// anyway sends bytes the client can only decode with it.
	for _, k := range append([]string{"Content-Type", "Content-Encoding"}, q.Headers...) {
		if v := resp.Header.Get(k); v != "" {
			h.Set(k, v)
		}
	}
	if resp.Header.Get("Content-Type") == "" {
		// None is relayed as none (review 1 M2): the public registry answers
		// its bulk advisories without one. net/http would sniff the body and
		// invent one unless the header is present and empty; nosniff tells
		// the client not to guess either.
		h["Content-Type"] = nil
		h.Set("X-Content-Type-Options", "nosniff")
	}
	h.Set(CacheHeader, string(Passthrough))
	status := resp.StatusCode
	cw := &countingWriter{ResponseWriter: w}
	if !bodyAllowed(status) {
		cw.WriteHeader(status)
		return Outcome{Result: Passthrough, Status: status, Upstream: q.Upstream.Name}
	}
	h.Set("Content-Length", formatInt(int64(len(answer))))
	cw.WriteHeader(status)
	_, err = cw.Write(answer)
	// A client that did not receive the whole answer sees a broken transfer.
	return Outcome{Result: Passthrough, Status: status, Upstream: q.Upstream.Name, Bytes: cw.n, abort: err != nil}
}

// readBody reads the body of a request to forward, up to max bytes. ok is
// false when the request was answered instead: 413 for a body over max,
// whether its length was declared or not, 400 for a body that could not be
// read; a client that left is answered nothing. Both refusals are answers
// with no result, like a 400 of a format.
func readBody(w http.ResponseWriter, r *http.Request, max int64) (body []byte, refused Outcome, ok bool) {
	tooLarge := func() (Outcome, bool) {
		return Fail(w, http.StatusRequestEntityTooLarge, "", "", fmt.Sprintf("the request body is larger than %d bytes", max)), false
	}
	if r.ContentLength > max {
		refused, ok = tooLarge()
		return nil, refused, ok
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, max+1))
	switch {
	case err != nil && r.Context().Err() != nil:
		return nil, Outcome{Status: clientClosedRequest}, false
	case err != nil:
		return nil, Fail(w, http.StatusBadRequest, "", "", "the request body could not be read"), false
	case int64(len(body)) > max:
		refused, ok = tooLarge()
		return nil, refused, ok
	}
	return body, Outcome{}, true
}

// bodyAllowed reports whether an answer of that status carries a body.
func bodyAllowed(status int) bool {
	return status >= http.StatusOK && status != http.StatusNoContent && status != http.StatusNotModified
}
