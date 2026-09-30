package pypi

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/zone33hq/kissmirror/internal/cache"
	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/store"
)

// upstreamHeader is what every page request carries upstream (spec §8.3).
// It is built once: it never varies with the client, on purpose — one stored
// body answers every client, whatever each of them asked for.
var upstreamHeader = http.Header{"Accept": []string{UpstreamAccept}}

// page answers GET /<repo>/simple/<project>/ (spec §8.3).
func (h *repoHandler) page(w http.ResponseWriter, r *http.Request, project string, start time.Time) {
	out, ok := Negotiate(r.Header.Get("Accept"))
	if !ok {
		// Nothing the format can produce is acceptable. Like a 301, this is an
		// answer about the request itself and not about the cache: no result.
		w.Header().Set("Vary", "Accept")
		http.Error(w, "no acceptable representation: ask for HTML or PEP 691 JSON", http.StatusNotAcceptable)
		h.record(r, cache.Outcome{Status: http.StatusNotAcceptable}, start)
		return
	}
	key := pageKeyFor(project)
	if !validKey(key) {
		h.badRequest(w, r, start)
		return
	}
	q := h.pageRequest(project, key)

	// Two rounds at most: a copy replaced between the lookup that described it
	// and the read of its bytes is looked up once more (cache.ErrReplaced).
	for round := 0; round < 2; round++ {
		pg, err := h.f.deps.Engine.Page(r.Context(), q, upstreamHeader)
		if err != nil {
			h.pageError(w, r, err, start)
			return
		}
		doc, err := h.render(pg, project, out)
		switch {
		case errors.Is(err, cache.ErrReplaced) || errors.Is(err, store.ErrNotFound):
			continue
		case err != nil:
			h.f.deps.Logger.Error("pypi: page not rendered", "repo", h.repo.Name, "upstream", pg.Upstream.Name, "project", project, "err", err)
			h.failUp(w, r, http.StatusBadGateway, cache.Failed, pg.Upstream.Name, "the page could not be rendered", start)
			return
		}
		res := h.send(w, r, doc.body, doc.etag, out.ContentType(), CacheControl(pg.Upstream.TTL), pg.Result, pg.Upstream.Name)
		h.record(r, res, start)
		return
	}
	h.fail(w, r, http.StatusBadGateway, cache.Failed, "the page kept changing while it was read", start)
}

// pageRequest describes the project page of a repo to the engine.
func (h *repoHandler) pageRequest(project, key string) cache.LookupRequest {
	return cache.LookupRequest{
		Repo: h.repo, Name: project, Key: key, Kind: store.KindPage, Package: project,
		// An upstream's url is the root of the simple index, exactly what one
		// would give pip as --index-url (spec §5.3), and it always ends in "/":
		// the project's page is that URL plus the project and a slash. The
		// "simple/" of the store key (§4.2) is a key prefix and nothing else —
		// appending it here would ask https://pypi.org/simple/simple/requests/.
		URL: func(up *config.Upstream) string {
			return up.URL + url.PathEscape(project) + "/"
		},
		// An upstream that sends no content type is an HTML index: that is
		// what every repository manager did before PEP 691.
		ContentType: htmlCharset,
	}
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

// failUp is fail for an answer that names the upstream it came from.
func (h *repoHandler) failUp(w http.ResponseWriter, r *http.Request, status int, res cache.Result, upstream, msg string, start time.Time) {
	h.record(r, cache.Fail(w, status, res, upstream, msg), start)
}

// render returns the page as the client asked for it, from the rendered-page
// cache when the upstream's bytes have not changed since it was rendered.
func (h *repoHandler) render(pg *cache.Page, project string, out Output) (*rendered, error) {
	k := pageKey{
		repo: h.repo.Name, upstream: pg.Upstream.Name, project: project,
		json: out.IsJSON(), fetchedAt: pg.Meta.FetchedAt.UnixNano(),
	}
	if v, ok := h.f.pages.Get(k); ok {
		return v, nil
	}
	parsed, err := h.parse(pg, project)
	if err != nil {
		return nil, err
	}
	var body []byte
	if out.IsJSON() {
		if body, err = RenderJSON(parsed, pg.Upstream.Name); err != nil {
			return nil, err
		}
	} else {
		body = RenderHTML(parsed, pg.Upstream.Name)
	}
	v := &rendered{body: body, etag: ETag(body)}
	h.f.pages.Put(k, v)
	return v, nil
}

// parse reads the stored body with the parser its content type calls for, and
// drops what the repo will not serve (spec §8.3).
func (h *repoHandler) parse(pg *cache.Page, project string) (*Page, error) {
	body, err := pg.Body()
	if err != nil {
		return nil, err
	}
	base, err := url.Parse(pg.Meta.URL)
	if err != nil {
		return nil, err
	}
	var parsed *Page
	if isJSONContentType(pg.Meta.ContentType) {
		parsed, err = ParseJSON(body, base)
	} else {
		parsed, err = ParseHTML(body, base)
	}
	if err != nil {
		return nil, err
	}
	// The name of the rendered page is the one that was asked for: it is what
	// the links must point at, whatever spelling the upstream used.
	parsed.Name = project
	Filter(parsed, pg.Upstream, h.repo, h.f.events)
	return parsed, nil
}
