package cache

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/store"
)

// FileRequest names an immutable file (spec §6.2): a pypi distribution file
// or its metadata, an npm tarball (npm spec §4.3).
type FileRequest struct {
	Repo        *config.Repo
	Upstream    *config.Upstream
	Key         string
	Kind        store.Kind
	Package     string // the package name, for the index and the pin check
	ContentType string // used when the upstream sends none
	// Resolve says where the upstream keeps the file and which hash its index
	// gives for it: "<algo>:<hex>", algo one of sha256, sha512 or sha1 and hex
	// in lower case, or "" for none (npm spec §4.4). The fill verifies that
	// hash, whichever it is. Resolve is called only when the file is not
	// held, so that a hit never reads a page. Its errors map to answers:
	// ErrNotFound is a 404, ErrDenied a 403, anything else a 502, and so is a
	// hash that does not read.
	Resolve func(ctx context.Context) (url, hash string, err error)
	// ResolveVerifier is Resolve for a file whose index gives no hash of the
	// whole body (apk spec §4.5, §6): it returns the URL and a Verifier that
	// the fill feeds every byte to, in order, in place of the hash check. A
	// request sets Resolve or ResolveVerifier, never both.
	ResolveVerifier func(ctx context.Context) (url string, v Verifier, err error)
	// ETag, when set, is the answer's ETag in place of the sha256 the store
	// names the bytes by: a quoted strong entity tag, on a hit, a fill and a
	// pass-through alike. http.ServeContent evaluates If-None-Match and
	// If-Range against it, and a pass-through evaluates If-Range itself and
	// sends the upstream no condition of the client's, whose validators are
	// the upstream's own. The Hub names a regular file by its git blob sha1
	// (AI spec §5.3, survey U5).
	ETag string
	// Mutable answers the file no-cache instead of immutable, on a hit, a
	// fill and a pass-through: the file under a URL that names a branch may
	// be another one after the next revalidation (the tagURL rule, OCI spec
	// §6.3; survey U5). OpenFile ignores both fields, which describe an
	// answer.
	Mutable bool

	// Set by ServeBlob and ServeManifest, which are ServeFile for an object
	// named by its digest (OCI spec §12: "a FileRequest whose Resolve returns
	// the digest as the hash"). A format never sets them.
	blob     bool        // fetched with FetchBlob; another reference's copy is reused
	header   http.Header // headers of the fill's request: a manifest's Accept
	negative string      // the negative cache's name for a 404, "" for none
	narrow   bool        // asked in narrower terms than the object's: a 404 is not remembered
	platform string      // Meta.Platform of a manifest
	at       under       // tagURL for a manifest asked for by tag: answered no-cache, not immutable
}

// answerAt is the URL the file is answered under, with what the format asks
// of the answer.
func (q FileRequest) answerAt() under {
	at := q.at
	at.mutable, at.etag = q.Mutable, q.ETag
	return at
}

// ServeFile answers a GET or a HEAD for an immutable file: from the store,
// or through a download that every concurrent requester shares.
func (e *Engine) ServeFile(w http.ResponseWriter, r *http.Request, q FileRequest) (out Outcome) {
	defer e.finish(r, q.Repo.Name, &out, time.Now())
	return e.serveFile(w, r, q)
}

// serveFile is ServeFile without the counting, which its callers do.
func (e *Engine) serveFile(w http.ResponseWriter, r *http.Request, q FileRequest) Outcome {
	if refused, ok := refuseMethod(w, r); !ok {
		return refused
	}
	// Defence in depth: the format has checked these, and a hand-made URL
	// must not get past them either (spec §6.5, §8.4). The metadata of a file
	// is matched under the file's own name too, so that a deny entry written
	// for a distribution covers its sidecar document.
	names := []string{q.Package, lastSegment(q.Key)}
	if q.Kind == store.KindMetadata {
		names = append(names, strings.TrimSuffix(lastSegment(q.Key), ".metadata"))
	}
	if Denied(q.Repo, names...) {
		return Fail(w, http.StatusForbidden, Refused, "", "blocked by the deny list")
	}
	if Candidate(q.Repo, q.Upstream.Name, q.Package) == nil {
		return Fail(w, http.StatusForbidden, Refused, q.Upstream.Name, "that upstream does not serve this package")
	}
	id := store.ID{Repo: q.Repo.Name, Upstream: q.Upstream.Name, Key: q.Key}
	c := e.client(q.Repo.Name, q.Upstream)
	if c == nil {
		return Fail(w, http.StatusInternalServerError, Failed, id.Upstream, "unknown upstream")
	}
	if q.Resolve != nil && q.ResolveVerifier != nil {
		e.log.Error("file request", "id", id.String(), "err", errTwoResolves)
		return Fail(w, http.StatusInternalServerError, Failed, id.Upstream, "the format sets both Resolve and ResolveVerifier")
	}
	if q.ETag != "" && !strongETag(q.ETag) {
		e.log.Error("file request", "id", id.String(), "err", "the ETag is not a quoted strong entity tag", "etag", q.ETag)
		return Fail(w, http.StatusInternalServerError, Failed, id.Upstream, "the format gives an ETag that is not quoted")
	}
	at := q.answerAt()
	var rawurl string
	var want expected
	var verifier Verifier
	resolved := false
	// A second round only happens when an object appeared, or vanished,
	// between two looks at the store.
	for round := 0; round < 3; round++ {
		obj, m, err := e.store.Open(r.Context(), id)
		if err == nil {
			return e.serveObject(w, r, id, obj, m, Hit, at)
		}
		if !errors.Is(err, store.ErrNotFound) {
			e.log.Error("store", "id", id.String(), "err", err)
			return Fail(w, http.StatusInternalServerError, Failed, id.Upstream, "the store failed")
		}
		if q.negative != "" && e.negativeFresh(LookupRequest{Repo: q.Repo, Name: q.negative}, q.Upstream) {
			return Fail(w, http.StatusNotFound, NotFound, id.Upstream, "not found upstream")
		}
		if !resolved {
			var hash string
			if rawurl, hash, verifier, err = q.resolve(r.Context()); err != nil {
				// Resolving reads a page, which the client can leave in the
				// middle of: that is a request with no result, not an error.
				if r.Context().Err() != nil {
					return Outcome{Status: clientClosedRequest, Upstream: id.Upstream}
				}
				return e.unresolved(w, err, id.Upstream)
			}
			if want, err = parseHash(hash); err != nil {
				// A format that hands over a hash the fill cannot read has a
				// bug, or read something odd in an index: either way nothing
				// is fetched that could not be checked.
				e.log.Warn("file not fetched", "id", id.String(), "err", err)
				return Fail(w, http.StatusBadGateway, Failed, id.Upstream, "the index gives a hash for this file that cannot be checked")
			}
			resolved = true
		}
		if q.blob {
			// The store may hold the bytes under another reference, or under
			// none after a crash between the blob and its sidecar (OCI spec
			// §6.1, §11): this reference is then described without a
			// download, and served like any hit, a HEAD or a Range included.
			// One that went again in between is looked up again. The bytes
			// may have come through a repo this client cannot read, so this
			// repo's own registry must have the digest first (auth spec §16,
			// amendment C1).
			switch e.confirmBlob(r.Context(), c, id, rawurl, want.hex) {
			case blobConfirmed:
				now := e.now()
				m := &store.Meta{
					Kind: q.Kind, Name: q.Package, URL: rawurl, SHA256: want.hex,
					ContentType: q.ContentType, FetchedAt: now, CheckedAt: now,
				}
				if e.linkBlob(r.Context(), id, m) {
					if out, ok := e.serveHeld(w, r, id, Hit, at); ok {
						return out
					}
					continue
				}
			case blobRefused:
				return Fail(w, http.StatusNotFound, NotFound, id.Upstream, "not found upstream")
			}
			// A client that left while the registry was asked gets no
			// answer, as one that left during Resolve: the fill below would
			// run on the engine's context and download, for nobody, a blob
			// the store already holds (auth spec §16, C1; task review).
			if r.Context().Err() != nil {
				return Outcome{Status: clientClosedRequest, Upstream: id.Upstream}
			}
		}
		src := source{
			client: c, url: rawurl, want: want, verifier: verifier, name: q.negative, narrow: q.narrow,
			meta: store.Meta{Kind: q.Kind, Name: q.Package, ContentType: q.ContentType, Platform: q.platform},
			blob: q.blob, header: q.header,
		}
		if e.mustPassThrough(r) || e.cannotStore(id) {
			out, status := e.relay(w, r, src, at)
			return e.afterPassthrough(w, out, status, id.Upstream)
		}
		f, err := e.startFill(id, src)
		switch {
		case err != nil:
			return Fail(w, http.StatusServiceUnavailable, Failed, id.Upstream, "shutting down")
		case f == nil:
			continue // the object is there now
		}
		defer f.release()
		status, err := f.waitStarted(r.Context())
		switch {
		case r.Context().Err() != nil:
			return Outcome{Status: clientClosedRequest, Upstream: id.Upstream}
		case err != nil:
			out := Fail(w, http.StatusBadGateway, Failed, id.Upstream, "the upstream failed")
			out.Err = err
			return out
		case status != http.StatusOK:
			return Fail(w, http.StatusNotFound, NotFound, id.Upstream, "not found upstream")
		}
		return e.streamFill(w, r, f, Miss, at)
	}
	return Fail(w, http.StatusBadGateway, Failed, id.Upstream, "the object could not be fetched")
}

// unresolved maps the error of a Resolve to an answer.
func (e *Engine) unresolved(w http.ResponseWriter, err error, up string) Outcome {
	switch {
	case errors.Is(err, ErrNotFound):
		return Fail(w, http.StatusNotFound, NotFound, up, "not found upstream")
	case errors.Is(err, ErrDenied):
		return Fail(w, http.StatusForbidden, Refused, up, "blocked by the deny list")
	case errors.Is(err, ErrClosed):
		return Fail(w, http.StatusServiceUnavailable, Failed, up, "shutting down")
	}
	return Fail(w, http.StatusBadGateway, Failed, up, "the file could not be located upstream")
}

// mustPassThrough reports whether a request for an object that is not held
// is proxied instead of downloaded: a HEAD, a Range, or a nearly full disk
// (spec §6.6, §10).
func (e *Engine) mustPassThrough(r *http.Request) bool {
	return r.Method == http.MethodHead || r.Header.Get("Range") != "" || e.lowDisk.Load()
}

// afterPassthrough finishes a pass-through whose upstream did not give a
// body to relay.
func (e *Engine) afterPassthrough(w http.ResponseWriter, out Outcome, status int, upstream string) Outcome {
	switch {
	case out.Result != "":
		return out
	case status == http.StatusNotFound || status == http.StatusGone:
		return Fail(w, http.StatusNotFound, NotFound, upstream, "not found upstream")
	}
	return Fail(w, http.StatusBadGateway, Failed, upstream, "the upstream failed")
}

// streamFill sends a download, in progress or just over, to one client that
// holds a reference on it. at is the URL that client asked for: the fill is
// shared, and a manifest's fill can answer its tag URL and its digest URL at
// once, each with its own Cache-Control.
func (e *Engine) streamFill(w http.ResponseWriter, r *http.Request, f *fill, res Result, at under) Outcome {
	ctx := r.Context()
	// Nothing is written before the download has bytes: until then it can
	// still fail, and this client can still be answered another way.
	_, done, ferr := f.waitBytes(ctx)
	if ctx.Err() != nil {
		return Outcome{Status: clientClosedRequest, Upstream: f.id.Upstream}
	}
	// Over already, and this client has been sent nothing: it deserves a whole
	// answer, never a 200 that is then cut.
	if done && ferr != nil {
		switch {
		case errors.Is(ferr, errLocal):
			// The upstream answered; it is this side that could not keep the
			// bytes. The client still gets them, from the same upstream.
			out, status := e.relay(w, r, f.src, at)
			return e.afterPassthrough(w, out, status, f.id.Upstream)
		default:
			out := Fail(w, http.StatusBadGateway, Failed, f.id.Upstream, "the upstream failed")
			out.Err = ferr
			return out
		}
	}
	f.mu.Lock()
	upstreamHeader, size := f.header, f.size
	f.mu.Unlock()
	if size < 0 && !r.ProtoAtLeast(1, 1) {
		// Below HTTP/1.1 there is neither a length nor chunking to tell a
		// truncated body from a complete one: the client waits and is served
		// from the store.
		return e.serveWhenStored(w, r, f, res, at)
	}
	h := w.Header()
	h.Set("Content-Type", contentType(firstNonEmpty(upstreamHeader.Get("Content-Type"), f.src.meta.ContentType)))
	if size >= 0 {
		h.Set("Content-Length", formatInt(size)) // so that the client detects a truncated transfer
	}
	if byDigest(f.src.meta.Kind) && f.src.want.algo == "sha256" {
		setDigest(h, f.src.want.hex)
	}
	if at.etag != "" {
		h.Set("ETag", at.etag)
	}
	if !setCaching(h, f.src.meta.Kind, at) {
		if lm := upstreamHeader.Get("Last-Modified"); lm != "" {
			h.Set("Last-Modified", lm)
		}
	}
	h.Set(CacheHeader, string(res))
	cw := &countingWriter{ResponseWriter: w}
	cw.WriteHeader(http.StatusOK)
	_, err := f.stream(ctx, cw, cw.Flush)
	if err == nil {
		e.stamps.Record(f.id, e.now()) // a served object, whichever way it was served (spec §6.7)
	}
	// A download that fails halfway, or a client that leaves, ends with a
	// dropped connection: never with a short body that looks complete.
	return Outcome{Result: res, Status: http.StatusOK, Upstream: f.id.Upstream, Bytes: cw.n, abort: err != nil}
}

// serveWhenStored waits for the end of the download and answers from the
// store: what a client that cannot detect a truncated body needs.
func (e *Engine) serveWhenStored(w http.ResponseWriter, r *http.Request, f *fill, res Result, at under) Outcome {
	err := f.waitDone(r.Context())
	switch {
	case r.Context().Err() != nil:
		return Outcome{Status: clientClosedRequest, Upstream: f.id.Upstream}
	case errors.Is(err, errLocal):
		out, status := e.relay(w, r, f.src, at)
		return e.afterPassthrough(w, out, status, f.id.Upstream)
	case err != nil:
		out := Fail(w, http.StatusBadGateway, Failed, f.id.Upstream, "the upstream failed")
		out.Err = err
		return out
	}
	if out, ok := e.serveHeld(w, r, f.id, res, at); ok {
		return out
	}
	// The download is over and nothing was stored: a path that cannot be
	// stored (spec §4.3), which this client cannot be served from the store.
	return Fail(w, http.StatusBadGateway, Failed, f.id.Upstream, "the object could not be stored")
}

// finish counts an answered request and, when its body could not be
// delivered whole, drops the connection. The counting comes first, so that a
// request log sees aborted transfers too.
func (e *Engine) finish(r *http.Request, repo string, out *Outcome, start time.Time) {
	e.Record(r, repo, *out, time.Since(start))
	if out.abort {
		panic(http.ErrAbortHandler)
	}
}

func formatInt(n int64) string { return strconv.FormatInt(n, 10) }
