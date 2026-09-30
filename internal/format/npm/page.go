package npm

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/zone33hq/kissmirror/internal/cache"
	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/metrics"
	"github.com/zone33hq/kissmirror/internal/store"
	"github.com/zone33hq/kissmirror/internal/upstream"
)

// maxDocument caps a rendered document (npm spec §4.2): a client that
// installs from a larger one would time out on it anyway, and the mirror
// must not hold it in memory. The engine caps what it stores at the same
// size. Tests lower it.
var maxDocument = upstream.MaxPage

// maxDocumentAge caps what a client may cache a document for: PyPI's ten
// minutes (step-1 spec §8.3). The mirror revalidates on its own ttl; a
// client that kept a document for a day would not see a release for a day.
const maxDocumentAge = 600 * time.Second

// errTooLarge is a rendered document over maxDocument.
var errTooLarge = errors.New("npm: the document is too large")

// document answers GET and HEAD /<name> (npm spec §4.2), in the variant
// the request's Accept asks for.
func (h *repoHandler) document(w http.ResponseWriter, r *http.Request, name string, start time.Time) {
	h.serveDocument(w, r, name, wantsAbbrev(r.Header.Get("Accept")), "", start)
}

// version answers GET /<name>/<version>, from the full document (§4.2).
func (h *repoHandler) version(w http.ResponseWriter, r *http.Request, name, v string, start time.Time) {
	h.serveDocument(w, r, name, false, "v:"+v, start)
}

// distTags answers GET /-/package/<name>/dist-tags, from the full document.
func (h *repoHandler) distTags(w http.ResponseWriter, r *http.Request, name string, start time.Time) {
	h.serveDocument(w, r, name, false, "dist-tags", start)
}

// serveDocument answers a document or what is derived from it: sub is ""
// for the document itself, "v:<version>" or "dist-tags".
func (h *repoHandler) serveDocument(w http.ResponseWriter, r *http.Request, name string, abbrev bool, sub string, start time.Time) {
	if !validKey(docKey(name, abbrev)) {
		h.badRequest(w, r, "not an npm package name", start)
		return
	}
	base, ok := h.base(r)
	if !ok {
		h.badRequest(w, r, "npm: the request names no host", start)
		return
	}
	// Two rounds at most: a copy replaced between the lookup that described
	// it and the read of its bytes is looked up once more (cache.ErrReplaced).
	for round := 0; round < 2; round++ {
		pg, err := h.f.deps.Engine.Page(r.Context(), h.docRequest(name, abbrev), docHeader(abbrev))
		if err != nil {
			h.pageError(w, r, err, start)
			return
		}
		// The page is not used past the render: its bytes, the stored
		// document, can go while the answer is written (review 1 C1).
		up, res := pg.Upstream, pg.Result
		var a reply
		d, err := h.render(r.Context(), pg, name, abbrev)
		if err == nil {
			a, err = derive(d, sub)
		}
		switch {
		case errors.Is(err, cache.ErrReplaced) || errors.Is(err, store.ErrNotFound):
			continue
		case err != nil && r.Context().Err() != nil:
			// The client left while it waited for a render (spec §6.8).
			h.record(r, cache.Outcome{Status: 499}, start)
			return
		case errors.Is(err, errNoVersion):
			h.failUp(w, r, http.StatusNotFound, cache.NotFound, up.Name, "no such version", start)
			return
		case errors.Is(err, errTooLarge):
			h.event("warn", up.Name, "the document of %s is larger than %d MiB: it is refused, and the package cannot be installed through this mirror", name, maxDocument>>20)
			h.failUp(w, r, http.StatusBadGateway, cache.Failed, up.Name, "the document is too large to serve", start)
			return
		case err != nil:
			h.f.deps.Logger.Error("npm: document not rendered", "repo", h.repo.Name, "upstream", up.Name, "package", name, "err", err)
			h.failUp(w, r, http.StatusBadGateway, cache.Failed, up.Name, "the document could not be read", start)
			return
		}
		out := h.send(w, r, a, base, cacheControl(up.TTL), sub == "", res, up.Name)
		h.record(r, out, start)
		return
	}
	h.fail(w, r, http.StatusBadGateway, cache.Failed, "the document kept changing while it was read", start)
}

// docRequest describes one variant of a package's document to the engine.
// The name is what pins and the deny list match: the decoded name, scope
// included (npm spec §5.3).
func (h *repoHandler) docRequest(name string, abbrev bool) cache.LookupRequest {
	return cache.LookupRequest{
		Repo: h.repo, Name: name, Key: docKey(name, abbrev), Kind: store.KindPage, Package: name,
		// An upstream's url is the registry's root, and always ends in "/":
		// the document is that URL and the name, spelt as npm spells it.
		URL:         func(up *config.Upstream) string { return up.URL + escapedName(name) },
		ContentType: "application/json",
	}
}

// docHeader is what a variant's page request carries upstream. It never
// varies with the client: one stored body answers every client.
func docHeader(abbrev bool) http.Header {
	return http.Header{"Accept": []string{upstreamAccept(abbrev)}}
}

// pageError maps the errors of the engine's page lookup to answers.
func (h *repoHandler) pageError(w http.ResponseWriter, r *http.Request, err error, start time.Time) {
	switch {
	case errors.Is(err, context.Canceled) || r.Context().Err() != nil:
		// The client left before it was answered: nothing is sent, and the
		// request has no result (spec §6.8).
		h.record(r, cache.Outcome{Status: 499}, start)
	case errors.Is(err, cache.ErrDenied):
		h.fail(w, r, http.StatusForbidden, cache.Refused, "blocked by the deny list", start)
	case errors.Is(err, cache.ErrNotFound):
		h.fail(w, r, http.StatusNotFound, cache.NotFound, "not found upstream", start)
	case errors.Is(err, cache.ErrClosed):
		h.fail(w, r, http.StatusServiceUnavailable, cache.Failed, "shutting down", start)
	default:
		h.fail(w, r, http.StatusBadGateway, cache.Failed, "the upstream failed", start)
	}
}

// reply is what a request receives: a rendered copy or a slice of one,
// with the sentinel where its base goes.
type reply struct {
	body  []byte
	sum   [sha256.Size]byte
	bases int
}

// render returns the rendered copy of a stored document: from the cache
// when it holds one, from the render in progress when there is one, and
// rendered here otherwise.
func (h *repoHandler) render(ctx context.Context, pg *cache.Page, name string, abbrev bool) (*rendered, error) {
	f := h.f
	k := renderKey{repo: h.repo.Name, upstream: pg.Upstream.Name, name: name, abbrev: abbrev, fetchedAt: pg.Meta.FetchedAt.UnixNano()}
	if v, ok := f.docs.Get(k); ok {
		return v, nil
	}
	f.mu.Lock()
	// Looked up again under the lock: a render that ended since has put
	// its copy in the cache before it left the table.
	if v, ok := f.docs.Get(k); ok {
		f.mu.Unlock()
		return v, nil
	}
	if fl := f.flights[k]; fl != nil {
		fl.waiters++
		f.mu.Unlock()
		select {
		case <-fl.done:
			return fl.v, fl.err
		case <-ctx.Done():
			f.mu.Lock()
			fl.waiters--
			f.mu.Unlock()
			return nil, ctx.Err()
		}
	}
	fl := &renderFlight{done: make(chan struct{}), err: errors.New("npm: the render failed")}
	f.flights[k] = fl
	rewrite := f.rewrite
	f.mu.Unlock()
	defer func() {
		if fl.err == nil {
			f.docs.Put(k, fl.v)
		}
		f.mu.Lock()
		delete(f.flights, k)
		f.mu.Unlock()
		close(fl.done)
	}()
	// The render is not tied to this request: if its client leaves, the
	// others waiting for it still get it, and so does the next request.
	fl.v, fl.err = h.renderNow(pg, name, rewrite)
	return fl.v, fl.err
}

// renderNow renders a stored document. A large one waits for a slot first,
// and reads the stored bytes only once it has one, so that a burst of
// large documents holds no more than renderSlots of them at a time. The
// wait ignores the client: a render takes a second at most, and whoever
// else waits for it is served when it ends.
func (h *repoHandler) renderNow(pg *cache.Page, name string, rewrite rewriter) (*rendered, error) {
	if pg.Meta.Size > largeDocument {
		renderSlots <- struct{}{}
		defer func() { <-renderSlots }()
	}
	raw, err := pg.Body()
	if err != nil {
		return nil, err
	}
	docURL, err := url.Parse(pg.Meta.URL)
	if err != nil {
		return nil, fmt.Errorf("npm: the document's URL %q: %w", pg.Meta.URL, err)
	}
	d, err := rewrite(raw, name, docURL, h.keep(pg.Upstream, name))
	if err != nil {
		return nil, err
	}
	// The cap is on the copy; the base each client gets in place of the
	// sentinel changes its size by a few bytes per version.
	if len(d.body) > maxDocument {
		return nil, errTooLarge
	}
	return d, nil
}

// derive is the answer to what a request asks of a document: the whole
// copy, one version, or the dist-tags. What is derived is a slice of the
// copy, a few kilobytes, and is not cached: its validator is computed
// here, from the slice.
func derive(d *rendered, sub string) (reply, error) {
	if sub == "" {
		return reply{body: d.body, sum: d.sum, bases: d.bases}, nil
	}
	var b []byte
	var err error
	if v, ok := strings.CutPrefix(sub, "v:"); ok {
		b, err = versionOf(d, v)
	} else {
		b, err = distTagsOf(d)
	}
	if err != nil {
		return reply{}, err
	}
	return reply{body: b, sum: sha256.Sum256(b), bases: bytes.Count(b, []byte(sentinel))}, nil
}

// keep is the filter a document's versions go through (npm spec §6): the
// tarball must be on the upstream's own host or one of its file_hosts, and
// neither the file nor the package may be on the deny list. What it drops
// is not advertised, and a foreign host is said once to the operator.
func (h *repoHandler) keep(up *config.Upstream, name string) keepFunc {
	own, err := url.Parse(up.URL)
	if err != nil {
		// The configuration validated the URL: this is a bug, and allowing
		// no host at all is the safe way to be wrong.
		own = &url.URL{}
	}
	return func(u *url.URL, file string) bool {
		if !allowedHost(u, own, up.FileHosts) {
			h.event("warn", up.Name, "tarballs hosted on %s are not served: add it to file_hosts if it belongs to this upstream", u.Hostname())
			return false
		}
		return !cache.Denied(h.repo, name, file)
	}
}

// allowedHost is the rule the upstream client enforces again before it
// fetches anything: the upstream's own host, port included, or one of its
// file_hosts by host name.
func allowedHost(u, own *url.URL, fileHosts []string) bool {
	if own.Host != "" && strings.EqualFold(u.Host, own.Host) {
		return true
	}
	for _, h := range fileHosts {
		if strings.EqualFold(u.Hostname(), h) {
			return true
		}
	}
	return false
}

// event raises an event once per process, through the deduplicating ring.
func (h *repoHandler) event(level, upstream, msg string, args ...any) {
	if h.f.events == nil {
		return
	}
	h.f.events.Add(metrics.Event{Level: level, Repo: h.repo.Name, Upstream: upstream, Message: fmt.Sprintf(msg, args...)})
}

// etag is the validator of an answer (npm spec §4.2): the sha256 of the
// rendered copy's sha256 and the base the client gets, quoted (review 1
// C1). It changes when the upstream's document does and not otherwise, so a
// client that comes back with If-None-Match gets a 304 across restarts, and
// two hosts, whose bodies differ, never share one.
func etag(sum [sha256.Size]byte, base string) string {
	h := sha256.New()
	h.Write(sum[:])
	h.Write([]byte(base))
	return `"` + hex.EncodeToString(h.Sum(nil)) + `"`
}

// cacheControl is how long a client may keep a document: the upstream's
// ttl, capped at ten minutes.
func cacheControl(ttl config.TTL) string {
	d := maxDocumentAge
	if !ttl.Forever && ttl.D < d {
		d = ttl.D
	}
	if d < 0 {
		d = 0
	}
	return "max-age=" + strconv.FormatInt(int64(d/time.Second), 10)
}
