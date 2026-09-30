package oci

import (
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/format"
	"github.com/jonhicks/kissmirror/internal/store"
)

// apiVersionHeader is what a client reads on the /v2/ probe to know it
// speaks to a registry (OCI spec §4.1). Every answer carries it, as a
// registry's do.
const (
	apiVersionHeader = "Docker-Distribution-API-Version"
	apiVersion       = "registry/2.0"
)

// pushRefused is the body of the 405 of OCI spec §4.3.
const pushRefused = "KissMirror is a pull-through cache; it accepts no push"

// statusClientClosed is what is recorded for a client that went away before
// it was answered, as the engine records it. Nothing is sent.
const statusClientClosed = 499

var (
	// tagsListN is the page size of tags/list: a number, bounded so that a
	// client cannot make an upstream build an unbounded answer through us.
	tagsListN = regexp.MustCompile(`^[0-9]{1,5}$`)
	// mediaTypeRE is a media type of RFC 6838, for the artifactType filter
	// of the referrers API.
	mediaTypeRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9!#$&^_.+-]{0,126}/[A-Za-z0-9][A-Za-z0-9!#$&^_.+-]{0,126}$`)
)

type repoHandler struct {
	f    *Format
	repo *config.Repo
}

// ServeHTTP answers one request of the table of OCI spec §4.3. The method is
// checked first, so that any push anywhere under /v2/ gets the same answer.
func (h *repoHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	w.Header().Set(apiVersionHeader, apiVersion)
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, pushRefused, http.StatusMethodNotAllowed)
		// A refused method has no result: it touches neither the hit ratio
		// nor the error rate (step-1 spec §6.8).
		h.record(r, cache.Outcome{Status: http.StatusMethodNotAllowed}, start)
		return
	}
	rt, ok := parseRoute(r.URL.Path)
	switch {
	case !ok, rt.kind == kindCatalog:
		// The catalog would list what the upstream has, which no pull needs
		// and a mirror cannot answer honestly (§3: out of scope).
		h.fail(w, r, http.StatusNotFound, cache.NotFound, "not found", start)
		return
	case rt.kind == kindProbe:
		h.probe(w, r, start)
		return
	case !validName(rt.name):
		h.badRequest(w, r, "invalid image name", start)
		return
	}
	name, ok := canonicalName(h.repo, rt.name)
	if !ok {
		h.fail(w, r, http.StatusNotFound, cache.NotFound, "no upstream of this repo serves that name", start)
		return
	}
	req := request{rt: rt, raw: rt.name, name: name}
	switch rt.kind {
	case kindManifest:
		h.manifest(w, r, req, start)
	case kindBlob:
		h.blob(w, r, req, start)
	case kindTags:
		h.tagsList(w, r, req, start)
	case kindReferrers:
		h.referrers(w, r, req, start)
	}
}

// request is one parsed request of an image: the name as the client sent
// it (raw), which each upstream is asked for in its own spelling, and the
// canonical name the repo keys it under.
type request struct {
	rt        route
	raw, name string
}

// probe answers /v2/ (§4.1).
func (h *repoHandler) probe(w http.ResponseWriter, r *http.Request, start time.Time) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", "2")
	w.WriteHeader(http.StatusOK)
	n := 0
	if r.Method != http.MethodHead {
		n, _ = io.WriteString(w, "{}")
	}
	h.record(r, cache.Outcome{Status: http.StatusOK, Bytes: int64(n)}, start)
}

// manifest routes a manifest by digest (§6.2) or by tag (§6.3).
func (h *repoHandler) manifest(w http.ResponseWriter, r *http.Request, req request, start time.Time) {
	if validTag(req.rt.ref) {
		h.tag(w, r, req, start)
		return
	}
	hex, err := parseDigest(req.rt.ref)
	if err != nil {
		msg := "invalid tag or digest"
		if errors.Is(err, errAlgorithm) {
			msg = err.Error()
		}
		h.badRequest(w, r, msg, start)
		return
	}
	h.serveManifest(w, r, req, h.upstreamFor(req.name), hex, tagLookup{})
}

// tagLookup is what a tag request's record carries instead of the
// manifest's: the result of the tag's lookup and the time the request
// began. Empty for a manifest by digest, whose record is the engine's own.
type tagLookup struct {
	result  cache.Result
	started time.Time
}

// tag resolves a tag to a digest, then serves the manifest it names from
// the upstream that resolved it. The tag is resolved with the engine's fixed
// Accept list, so that one tag is one object whatever the client accepts;
// the manifest then goes out with the client's own Accept, like any
// manifest by digest (§6.3).
//
// The request is the tag's: it is a miss when the tag was filled even if
// the manifest was held, and its duration includes the tag's lookup (§6.3,
// step-1 spec §6.8). So the engine is given the tag's result and the
// request's start, which its record of the manifest uses instead of its own.
func (h *repoHandler) tag(w http.ResponseWriter, r *http.Request, req request, start time.Time) {
	info, err := h.f.eng.ResolveTag(r.Context(), cache.TagRequest{
		Repo: h.repo, Name: req.name, Tag: req.rt.ref,
		URL: func(up *config.Upstream) string {
			return up.URL + "v2/" + nameFor(up, req.raw) + "/manifests/" + req.rt.ref
		},
	})
	if err != nil {
		h.unresolved(w, r, info, err, start)
		return
	}
	h.f.origins.put(originKey(h.repo.Name, req.name), info.Upstream.Name)
	h.serveManifest(w, r, req, info.Upstream, info.Hex, tagLookup{result: info.Result, started: start})
}

// unresolved answers a tag that could not be resolved, the way the engine
// maps the errors of a file's Resolve (step-1 spec §6.8).
func (h *repoHandler) unresolved(w http.ResponseWriter, r *http.Request, info cache.TagInfo, err error, start time.Time) {
	up := ""
	if info.Upstream != nil {
		up = info.Upstream.Name
	}
	var out cache.Outcome
	switch {
	case r.Context().Err() != nil:
		// The client left while the upstream was asked: a request with no
		// result, and nobody to send an answer to.
		out = cache.Outcome{Status: statusClientClosed, Upstream: up}
	case errors.Is(err, store.ErrInvalidKey):
		// A name or a tag the store cannot hold: the request is what is
		// wrong, as with any 400, and it has no result.
		out = cache.Fail(w, http.StatusBadRequest, "", up, "that image name or tag cannot be stored")
	case errors.Is(err, cache.ErrNotFound):
		out = cache.Fail(w, http.StatusNotFound, cache.NotFound, up, "not found upstream")
	case errors.Is(err, cache.ErrDenied):
		out = cache.Fail(w, http.StatusForbidden, cache.Refused, up, "blocked by the deny list")
	case errors.Is(err, cache.ErrClosed):
		out = cache.Fail(w, http.StatusServiceUnavailable, cache.Failed, up, "shutting down")
	default:
		out = cache.Fail(w, http.StatusBadGateway, cache.Failed, up, "the tag could not be resolved upstream")
	}
	h.record(r, out, start)
}

// serveManifest asks the engine for one manifest by digest, with the
// platform an index taught us when there is one, and reads the answer on its
// way out when it is an index, so that the platform manifests it names get
// their platform when they are asked for (§8).
func (h *repoHandler) serveManifest(w http.ResponseWriter, r *http.Request, req request, up *config.Upstream, hex string, tl tagLookup) {
	platform, _ := h.f.platforms.get(hex)
	// Every Accept line: skopeo sends one media type a line, six of them,
	// and nvcr.io answers 404 to the first alone (Plan S ruling S18). A list
	// longer than maxAccept is replaced by the four manifest types: the
	// digest fixes the bytes whatever the list says.
	accept := strings.Join(r.Header.Values("Accept"), ", ")
	if len(accept) > maxAccept {
		accept = cache.AcceptManifests
	}
	q := cache.ManifestRequest{
		Repo: h.repo, Upstream: up, Name: req.name, Hex: hex, Platform: platform,
		Accept:  accept,
		URL:     up.URL + "v2/" + nameFor(up, req.raw) + "/manifests/sha256:" + hex,
		Result:  tl.result,
		Started: tl.started,
	}
	if r.Method == http.MethodHead {
		h.f.eng.ServeManifest(w, r, q)
		return
	}
	ir := &indexReader{ResponseWriter: w}
	h.f.eng.ServeManifest(ir, r, q)
	for child, p := range platformsOf(ir.index()) {
		h.f.platforms.put(child, p)
	}
}

// blob asks the engine for one blob (§6.1).
func (h *repoHandler) blob(w http.ResponseWriter, r *http.Request, req request, start time.Time) {
	hex, err := parseDigest(req.rt.ref)
	if err != nil {
		h.badRequest(w, r, err.Error(), start)
		return
	}
	up := h.upstreamFor(req.name)
	h.f.eng.ServeBlob(w, r, cache.BlobRequest{
		Repo: h.repo, Upstream: up, Name: req.name, Hex: hex,
		URL: up.URL + "v2/" + nameFor(up, req.raw) + "/blobs/sha256:" + hex,
	})
}

// tagsList passes tags/list through, uncached (§4.3). The page size and the
// position are forwarded, since pagination is what they are for; anything
// else in the query is dropped, so that nothing a client adds reaches an
// upstream.
func (h *repoHandler) tagsList(w http.ResponseWriter, r *http.Request, req request, start time.Time) {
	in, out := r.URL.Query(), url.Values{}
	if n := in.Get("n"); n != "" {
		if !tagsListN.MatchString(n) {
			h.badRequest(w, r, "invalid tags/list query", start)
			return
		}
		out.Set("n", n)
	}
	if last := in.Get("last"); last != "" {
		if !validTag(last) {
			h.badRequest(w, r, "invalid tags/list query", start)
			return
		}
		out.Set("last", last)
	}
	// The upstream's Link names the next page on the upstream; the client
	// must find it on the path it used here.
	lw := &linkWriter{ResponseWriter: w, base: format.Prefix(r, "/v2") + "/" + req.raw + "/tags/list"}
	h.passthrough(lw, r, req, "tags/"+req.name+"/list", "/tags/list", out, start)
}

// linkWriter rewrites the Link header of a tags/list page before it goes
// out. The engine relays the upstream's, which points at the upstream's own
// path, or at its host: a client that followed it would leave the mirror,
// or ask this instance for a path under the upstream's spelling of the name
// and without the repo prefix it came with.
type linkWriter struct {
	http.ResponseWriter
	base    string // the path of the tags/list the client asked for
	written bool
}

func (w *linkWriter) WriteHeader(status int) {
	w.rewrite()
	w.ResponseWriter.WriteHeader(status)
}

func (w *linkWriter) Write(p []byte) (int, error) {
	w.rewrite()
	return w.ResponseWriter.Write(p)
}

func (w *linkWriter) Flush() {
	w.rewrite()
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *linkWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *linkWriter) rewrite() {
	if w.written {
		return
	}
	w.written = true
	h := w.Header()
	if link := h.Get("Link"); link != "" {
		if next := nextLink(link, w.base); next != "" {
			h.Set("Link", next)
		} else {
			h.Del("Link")
		}
	}
}

// nextLink turns the upstream's Link into one on base: the page position of
// its URL (n and last, the parameters of the distribution API, each checked
// as a client's would be) on the client's own path, and the link's
// parameters as they were. It returns "" for a Link it cannot read, which is
// then dropped: a client that loses the next page sees a shorter list, while
// a link it should not follow could take it off the mirror.
func nextLink(link, base string) string {
	start, end := strings.IndexByte(link, '<'), strings.IndexByte(link, '>')
	if start < 0 || end < start {
		return ""
	}
	u, err := url.Parse(link[start+1 : end])
	if err != nil {
		return ""
	}
	in, out := u.Query(), url.Values{}
	if n := in.Get("n"); tagsListN.MatchString(n) {
		out.Set("n", n)
	}
	if last := in.Get("last"); validTag(last) {
		out.Set("last", last)
	}
	// Only the first link is kept: a registry sends one, and a second
	// would be another URL of the upstream's.
	params, _, _ := strings.Cut(link[end+1:], ",")
	next := base
	if len(out) > 0 {
		next += "?" + out.Encode()
	}
	return "<" + next + ">" + params
}

// referrers passes the referrers API through, uncached (§4.3): signatures
// and attestations are referrers, and none of them is verified here.
func (h *repoHandler) referrers(w http.ResponseWriter, r *http.Request, req request, start time.Time) {
	hex, err := parseDigest(req.rt.ref)
	if err != nil {
		h.badRequest(w, r, err.Error(), start)
		return
	}
	out := url.Values{}
	if at := r.URL.Query().Get("artifactType"); at != "" {
		if !mediaTypeRE.MatchString(at) {
			h.badRequest(w, r, "invalid referrers query", start)
			return
		}
		out.Set("artifactType", at)
	}
	h.passthrough(w, r, req, "referrers/"+req.name+"/sha256/"+hex, "/referrers/sha256:"+hex, out, start)
}

// passthrough hands one uncached request to the engine over the name's
// candidates, each asked for the name as it spells it.
//
// The engine matches the pins, the deny list and its negative cache against
// the request's Name. Here that Name is a key of its own (key), not the
// image's: a registry without the referrers API answers 404 to every
// referrers request, and under the image's name that answer would be a
// negative entry for the image itself. So the pins and the deny list are
// applied here, with the image's name: the candidates are chosen by it, and
// the engine is given a view of the repo in which they, and only they, can
// answer for anything.
func (h *repoHandler) passthrough(w http.ResponseWriter, r *http.Request, req request, key, suffix string, query url.Values, start time.Time) {
	if cache.Denied(h.repo, req.name) {
		h.fail(w, r, http.StatusForbidden, cache.Refused, "blocked by the deny list", start)
		return
	}
	view := &config.Repo{Name: h.repo.Name, Format: h.repo.Format, UnusedDays: h.repo.UnusedDays}
	for _, up := range cache.Candidates(h.repo, req.name) {
		open := *up
		open.Names = nil
		view.Upstreams = append(view.Upstreams, &open)
	}
	raw := ""
	if len(query) > 0 {
		raw = "?" + query.Encode()
	}
	h.f.eng.ServePassthrough(w, r, cache.LookupRequest{
		Repo: view, Name: key, Key: key,
		URL: func(up *config.Upstream) string {
			return up.URL + "v2/" + nameFor(up, req.raw) + suffix + raw
		},
	})
}

// upstreamFor is the upstream a manifest by digest or a blob of the image
// is asked from: the one that last resolved a tag of the image, while it is
// still a candidate for the name, else the first candidate. A tag found on
// the second upstream of a repo, because the first did not have it, names
// manifests and layers that live there too.
func (h *repoHandler) upstreamFor(name string) *config.Upstream {
	if origin, ok := h.f.origins.get(originKey(h.repo.Name, name)); ok {
		if up := cache.Candidate(h.repo, origin, name); up != nil {
			return up
		}
	}
	// canonicalName found a candidate for this name, so there is one.
	return cache.Candidates(h.repo, name)[0]
}

// originKey keys the origins map. Repo names hold no NUL.
func originKey(repo, name string) string { return repo + "\x00" + name }

// fail answers with a status and counts it once.
func (h *repoHandler) fail(w http.ResponseWriter, r *http.Request, status int, res cache.Result, msg string, start time.Time) {
	h.record(r, cache.Fail(w, status, res, "", msg), start)
}

// badRequest answers a request that cannot name anything a registry holds:
// 400, with no result, like a refused method (step-1 spec §6.8).
func (h *repoHandler) badRequest(w http.ResponseWriter, r *http.Request, msg string, start time.Time) {
	h.record(r, cache.Fail(w, http.StatusBadRequest, "", "", msg), start)
}

func (h *repoHandler) record(r *http.Request, out cache.Outcome, start time.Time) {
	h.f.eng.Record(r, h.repo.Name, out, time.Since(start))
}

// maxAccept bounds the Accept forwarded upstream: every real client's list
// is a few hundred bytes, and a fill's request is shared by every client
// that joins it, so one client must not make it carry a header the upstream
// refuses.
const maxAccept = 8 << 10
