package hf

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/zone33hq/kissmirror/internal/cache"
	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/format"
	"github.com/zone33hq/kissmirror/internal/guides"
	"github.com/zone33hq/kissmirror/internal/metrics"
	"github.com/zone33hq/kissmirror/internal/store"
	"github.com/zone33hq/kissmirror/internal/upstream"
)

// readOnly is the line every write answers, the npm spec §4's (AI spec §5):
// uploads belong to the hosted step.
const readOnly = "this mirror is read-only; uploading is not available"

// statusClientClosed is what is recorded for a client that went away before
// it was answered, as the engine records it. Nothing is sent.
const statusClientClosed = 499

// backgroundFills bounds the whole-file fills a repo starts for Range
// requests on files it does not hold (survey U13): a streamed dataset asks
// for many ranges of a few files, and each file is fetched once, in the
// background, while its ranges are relayed. Past the bound a range is only
// relayed.
const backgroundFills = 4

// maxPathsInfoBody caps a paths-info request (survey U9): a form of paths.
const maxPathsInfoBody = 1 << 20

// maxForwardBody caps the form a paths-info is relayed as (the review of
// Plan U, U-M8). The client's body is read up to maxPathsInfoBody; its
// paths re-encoded as a form take at most three bytes per byte (an escape)
// and seven per path ("paths=" and "&") where JSON took at least three,
// so the form is under three times the body, and four leave room.
const maxForwardBody = 4 * maxPathsInfoBody

// maxPathsInfoPaths caps the paths of one paths-info request.
const maxPathsInfoPaths = 10000

// immutableCache is what a commit's answer tells the caches in front of the
// mirror, as the engine's immutable objects do; a branch's is no-cache.
const immutableCache = "public, max-age=31536000, immutable"

// expandRE is one expand[] value of an info request: a field name.
var expandRE = regexp.MustCompile(`^[A-Za-z]{1,64}$`)

type repoHandler struct {
	f    *Format
	repo *config.Repo
	pol  *policy
	// background holds a slot per whole-file fill started for a Range
	// (backgroundFills).
	background chan struct{}
}

// ServeHTTP routes one request of AI spec §5.2 as amended. The path is the
// escaped one (survey U12), so that a revision holding a '/' is one
// segment, as the Hub reads it.
func (h *repoHandler) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	start := time.Now()
	w := &guard{ResponseWriter: rw}
	rt, err := parseRoute(r.URL.EscapedPath())
	if !h.method(w, r, rt, start) {
		return
	}
	switch {
	case err != nil:
		h.answer(w, r, http.StatusBadRequest, "", "not a repo id, revision or path the Hub can hold", "", "", start)
		return
	case rt.kind == routeXetToken:
		h.answer(w, r, http.StatusNotFound, codeEntryNotFound, "this mirror does not serve Xet: files come through resolve", "", "", start)
		return
	case rt.kind == routeNone:
		h.answer(w, r, http.StatusNotFound, codeEntryNotFound, "this mirror does not serve this path", "", "", start)
		return
	case h.pol.denied(rt.repo.name()):
		h.denied(w, r, rt.repo, start)
		return
	}
	res, ok := h.resolve(w, r, rt, start)
	if !ok {
		return
	}
	switch rt.kind {
	case routeInfo:
		h.info(w, r, rt, res, start)
	case routeTree:
		h.tree(w, r, rt, res, start)
	case routePathsInfo:
		h.pathsInfo(w, r, rt, res, start)
	case routeResolve:
		h.file(w, r, rt, res, start)
	}
}

// method answers the methods the mirror does not serve (§5): a write gets
// the read-only line, as npm's does; POST is paths-info's only. It reports
// whether the request goes on.
func (h *repoHandler) method(w http.ResponseWriter, r *http.Request, rt route, start time.Time) bool {
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		if rt.kind == routePathsInfo {
			// The Hub answers a GET of paths-info with a 404 too.
			h.answer(w, r, http.StatusNotFound, codeEntryNotFound, "paths-info takes a POST", "", "", start)
			return false
		}
		return true
	case http.MethodPost:
		if rt.kind == routePathsInfo {
			return true
		}
	case http.MethodPut, http.MethodDelete, http.MethodPatch:
	default:
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		h.record(r, cache.Outcome{Status: http.StatusMethodNotAllowed}, start)
		return false
	}
	// A refused method has no result: it touches neither the hit ratio nor
	// the error rate (spec §6.8).
	w.Header().Set("Allow", "GET, HEAD")
	h.writeError(w, r, http.StatusMethodNotAllowed, "", readOnly, "")
	h.record(r, cache.Outcome{Status: http.StatusMethodNotAllowed}, start)
	return false
}

// resolved is what every route needs of a request: the canonical id, the
// upstream that answered for it, the commit and its info, and whether the
// repo is gated, read from the ref when one was asked (survey U18) and from
// the info always (gatedEither).
type resolved struct {
	canon  repoID
	up     *config.Upstream
	sha    string
	in     *info
	page   *cache.Page // the info's page, whose body the info route serves
	gated  bool
	result cache.Result // the worst of the lookups: a miss if any went upstream
}

// resolve runs the order of survey U8(d) up to the gated check: the ref,
// the canonical id and its deny check, the redirect of a variant, the info,
// the gated check. ok is false when the request was answered.
func (h *repoHandler) resolve(w http.ResponseWriter, r *http.Request, rt route, start time.Time) (res resolved, ok bool) {
	ctx := r.Context()
	res.canon, res.result = rt.repo, cache.Hit
	var rf *ref
	switch {
	case isCommit(rt.rev):
		res.sha = rt.rev
		// A commit needs no ref (§5.1). Its info held under the id as spelled
		// proves the id canonical: keys are only built from canonical ids.
		// Otherwise the default branch's ref names the canonical id.
		if res.up = h.heldInfo(ctx, rt.repo, rt.rev); res.up != nil {
			break
		}
		got, up, result, err := h.ref(ctx, rt.repo, "")
		switch {
		case err == nil:
			rf, res.up, res.result = &got, up, worse(res.result, result)
		case errors.Is(err, cache.ErrUpstream):
			// Nothing held and no answer: the info is asked under the id as
			// spelled, and fails too unless the upstream came back.
			res.up = firstCandidate(h.repo, rt.repo.name())
		default:
			h.lookupError(w, r, rt, err, start)
			return res, false
		}
	default:
		got, up, result, err := h.ref(ctx, rt.repo, rt.rev)
		if err != nil {
			h.lookupError(w, r, rt, err, start)
			return res, false
		}
		rf, res.up, res.result, res.sha = &got, up, result, got.SHA
	}
	if res.up == nil {
		h.answer(w, r, http.StatusNotFound, codeRepoNotFound, "no upstream of this repo serves "+rt.repo.name(), "", "", start)
		return res, false
	}
	if rf != nil {
		if !h.canonical(w, r, rt, &res, rf.ID, start) {
			return res, false
		}
		// An early refusal, which spares an unlisted gated repo's info
		// request. The info has the last word below (U-I1).
		res.gated = gatedValue(rf.Gated)
		if !h.gatedOK(w, r, rt, res, start) {
			return res, false
		}
	}
	in, page, result, err := h.lookupInfo(ctx, res.canon, res.up, res.sha)
	if err != nil {
		if errors.Is(err, cache.ErrNotFound) {
			err = errNoCommit
		}
		h.lookupError(w, r, rt, err, start)
		return res, false
	}
	res.in, res.page, res.result = in, page, worse(res.result, result)
	// With no ref, the info is what names the canonical id. The Transform
	// stores no info under an id it does not name (U-C1), and the store
	// reads a sidecar back only under its own key, so this is a safeguard:
	// an info stored under another id, by a version before that check, is
	// never trusted as that id's. Its own id is the canonical one, deny is
	// matched on it and the request is sent to it, as when a ref names it
	// (U7; the re-review of Plan U, R-M5).
	if rf == nil && !h.canonical(w, r, rt, &res, in.id, start) {
		return res, false
	}
	if rf != nil {
		res.gated = gatedEither(rf.Gated, in.gated)
	} else {
		res.gated = in.gated
	}
	if !h.gatedOK(w, r, rt, res, start) {
		return res, false
	}
	return res, true
}

// canonical takes the id the Hub's own answer names (a ref's or an info's)
// as the request's canonical id: deny is matched on it, and a request that
// spelled it otherwise is sent to it on the mirror (survey U7). ok is false
// when the request was answered.
func (h *repoHandler) canonical(w http.ResponseWriter, r *http.Request, rt route, res *resolved, id string, start time.Time) bool {
	res.canon = repoID{dataset: rt.repo.dataset, id: id}
	if h.pol.denied(res.canon.name()) {
		h.denied(w, r, res.canon, start)
		return false
	}
	if id != rt.repo.id {
		h.redirect(w, r, format.Prefix(r, "/"+h.repo.Name)+rt.before+id+rt.after, true, *res, start)
		return false
	}
	return true
}

// errNoCommit is a commit the upstream does not have.
var errNoCommit = errors.New("hf: no such commit")

// errHeldInfo is a held info that does not parse (lookupInfo).
var errHeldInfo = errors.New("hf: a held info does not parse")

// errOtherID is an info that names another repo than the one asked: the
// Hub's answer for a legacy id or a case variant, reached through its
// redirect. It is never stored (U7).
var errOtherID = errors.New("hf: the upstream's answer names another repo")

// gatedOK answers a gated repo that gated does not list (AI spec §8.1): a
// 403 GatedRepo, even when the upstream token could read it, so that what
// enters is decided in git.
func (h *repoHandler) gatedOK(w http.ResponseWriter, r *http.Request, rt route, res resolved, start time.Time) bool {
	if !res.gated || h.pol.accepted(rt.repo.name(), res.canon.name()) {
		return true
	}
	kind := "model"
	if res.canon.dataset {
		kind = "dataset"
	}
	msg := fmt.Sprintf("Access to %s %s is restricted: its licence has not been accepted for this mirror; an administrator accepts it by adding %s under gated: of the %s repo in the KissMirror configuration",
		kind, res.canon.id, res.canon.name(), h.repo.Name)
	h.answerRefused(w, r, codeGatedRepo, msg, res.up.Name, start)
	return false
}

// ref looks up a revision's ref, "" for the default branch (survey U2).
func (h *repoHandler) ref(ctx context.Context, r repoID, rev string) (ref, *config.Upstream, cache.Result, error) {
	where := "/revision/" + url.PathEscape(rev)
	if rev == "" {
		where = ""
	}
	pg, err := h.lookup(ctx, r.name(), nil, func(up *config.Upstream) cache.LookupRequest {
		return cache.LookupRequest{
			Repo: h.repo, Name: r.name(), Key: refKey(r, rev), Negative: refKey(r, rev),
			Kind: store.KindTag, Package: r.name(), ContentType: "application/json",
			URL: func(up *config.Upstream) string {
				return up.URL + r.apiPath() + where + "?expand%5B%5D=sha&expand%5B%5D=gated"
			},
			Status: hubStatus(up),
			Transform: func(p *upstream.PageResponse) (*upstream.PageResponse, error) {
				_, err := readRef(p.Body)
				return p, err
			},
		}
	})
	if err != nil {
		return ref{}, nil, "", err
	}
	b, err := pg.Body()
	if err != nil {
		return ref{}, nil, "", fmt.Errorf("hf: the ref could not be read: %w", err)
	}
	got, err := readRef(b)
	return got, pg.Upstream, pg.Result, err
}

// lookupInfo looks up a commit's info, fetched with blobs=true (survey U1), and
// parses it, through the cache of parsed infos. A held info that does not
// parse, which a fetched one cannot be since the Transform parsed it, was
// kept by a version that read less of it: it is an immutable page, never
// revalidated, so it is removed and fetched once more rather than failing
// the commit for good (the review of Plan U, U-M7).
func (h *repoHandler) lookupInfo(ctx context.Context, r repoID, up *config.Upstream, sha string) (*info, *cache.Page, cache.Result, error) {
	in, pg, result, err := h.lookupInfoOnce(ctx, r, up, sha)
	if !errors.Is(err, errHeldInfo) {
		return in, pg, result, err
	}
	id := store.ID{Repo: h.repo.Name, Upstream: up.Name, Key: infoKey(r, sha)}
	h.f.log.Warn("hf: a held info does not parse, fetched again", "id", id.String(), "err", err)
	if derr := h.f.deps.Engine.Delete(ctx, id); derr != nil {
		h.f.log.Warn("hf: the held info could not be removed", "id", id.String(), "err", derr)
		return nil, nil, "", err
	}
	return h.lookupInfoOnce(ctx, r, up, sha)
}

func (h *repoHandler) lookupInfoOnce(ctx context.Context, r repoID, up *config.Upstream, sha string) (*info, *cache.Page, cache.Result, error) {
	key := infoKey(r, sha)
	id := infoID{repo: h.repo.Name, upstream: up.Name, key: key}
	pg, err := h.lookup(ctx, r.name(), up, func(up *config.Upstream) cache.LookupRequest {
		return cache.LookupRequest{
			Repo: h.repo, Name: r.name(), Key: key, Negative: key, Immutable: true,
			Kind: store.KindPage, Package: r.name(), ContentType: "application/json",
			URL: func(up *config.Upstream) string {
				return up.URL + r.apiPath() + "/revision/" + sha + "?blobs=true"
			},
			Status: hubStatus(up),
			Transform: func(p *upstream.PageResponse) (*upstream.PageResponse, error) {
				body, err := stripXet(p.Body)
				if err != nil {
					return nil, err
				}
				in, err := parseInfo(body)
				if err != nil {
					return nil, err
				}
				if in.sha != sha {
					return nil, fmt.Errorf("%w: the info of %s names the commit %s", errJSON, sha, in.sha)
				}
				// Keys are built from canonical ids only (U7): the info of a
				// legacy id or a variant, which the Hub gives through its
				// redirect, names another id, and stored under the one asked
				// it would answer for it with no ref asked, past a deny of
				// the id it names (the review of Plan U, U-C1).
				if in.id != r.id {
					return nil, fmt.Errorf("%w: the info of %s names the repo %s", errOtherID, r.id, in.id)
				}
				h.f.infos.put(id, in)
				return &upstream.PageResponse{Status: p.Status, Header: p.Header, Body: body}, nil
			},
		}
	})
	if err != nil {
		return nil, nil, "", err
	}
	in, err := h.f.infos.load(id, func() (*info, bool, error) {
		b, err := pg.Body()
		if err != nil {
			return nil, false, fmt.Errorf("hf: the info could not be read: %w", err)
		}
		in, err := parseInfo(b)
		if err != nil {
			return nil, false, fmt.Errorf("%w: %w", errHeldInfo, err)
		}
		// Not kept when it names another id than its key's, which only a
		// version before the Transform's id check could store: the request
		// is sent to the id it names (resolve), and nothing under the key
		// is trusted (the re-review of Plan U, R-M5).
		return in, in.id == r.id, nil
	})
	if err != nil {
		return nil, nil, "", err
	}
	return in, pg, pg.Result, nil
}

// heldInfo is the upstream that holds a commit's info under the id as
// spelled, nil when none does. It asks the store, never an upstream.
func (h *repoHandler) heldInfo(ctx context.Context, r repoID, sha string) *config.Upstream {
	for _, up := range cache.Candidates(h.repo, r.name()) {
		if h.f.deps.Engine.Held(ctx, store.ID{Repo: h.repo.Name, Upstream: up.Name, Key: infoKey(r, sha)}) {
			return up
		}
	}
	return nil
}

// lookup asks the candidates of name for a document in turn, only when it
// is given: a lookup per upstream, so that each is built with its own
// hubStatus.
func (h *repoHandler) lookup(ctx context.Context, name string, only *config.Upstream, mk func(*config.Upstream) cache.LookupRequest) (*cache.Page, error) {
	ups := cache.Candidates(h.repo, name)
	if only != nil {
		ups = []*config.Upstream{only}
	}
	for _, up := range ups {
		q := mk(up)
		id := store.ID{Repo: h.repo.Name, Upstream: up.Name, Key: q.Key}
		ttl := time.Duration(up.NotFoundTTL)
		if h.f.unreadable.fresh(id, h.now(), ttl) {
			return nil, errUnreadable
		}
		pg, err := h.f.deps.Engine.PageFrom(ctx, q, up, http.Header{}, false)
		if errors.Is(err, cache.ErrNotFound) && only == nil {
			continue
		}
		if why := unreadable(err); why != "" {
			h.f.unreadable.put(id, h.now(), ttl)
			h.f.log.Warn("hf: the upstream's answer cannot be read", "repo", h.repo.Name, "upstream", up.Name, "key", q.Key, "err", err)
			if h.f.events != nil {
				h.f.events.Add(metrics.Event{Level: "warn", Repo: h.repo.Name, Upstream: up.Name,
					Message: fmt.Sprintf("the Hub's answer for %s %s", name, why)})
			}
		}
		return pg, err
	}
	return nil, cache.ErrNotFound
}

// now is the format's clock.
func (h *repoHandler) now() time.Time {
	if h.f.deps.Now != nil {
		return h.f.deps.Now()
	}
	return time.Now()
}

func firstCandidate(repo *config.Repo, name string) *config.Upstream {
	if ups := cache.Candidates(repo, name); len(ups) > 0 {
		return ups[0]
	}
	return nil
}

// hubStatus reads the Hub's statuses as what they mean (survey U8(a)): an
// anonymous request for a repo that does not exist is answered 401 with no
// error code, which is a 404. With a token configured the same answer
// stays a failure: a wrong token must not look like every repo gone (the
// OCI rule, tag.go).
func hubStatus(up *config.Upstream) func(int, http.Header) int {
	return func(status int, hd http.Header) int {
		if status == http.StatusUnauthorized && up.Auth == nil && hd.Get(headerErrorCode) == "" {
			return http.StatusNotFound
		}
		return status
	}
}

// lookupError answers a lookup that failed (§5.4, survey U8(b)). A ref
// that is not found is a RevisionNotFound when the repo's default branch
// is there, a RepoNotFound otherwise; the engine gives only "not found".
func (h *repoHandler) lookupError(w http.ResponseWriter, r *http.Request, rt route, err error, start time.Time) {
	ctx := r.Context()
	switch {
	case ctx.Err() != nil:
		h.record(r, cache.Outcome{Status: statusClientClosed}, start)
	case errors.Is(err, errNoCommit):
		h.answer(w, r, http.StatusNotFound, codeRevisionNotFound, "Invalid rev id: "+rt.rev, "", "", start)
	case errors.Is(err, cache.ErrNotFound):
		if rt.rev != "" && !isCommit(rt.rev) {
			if _, _, _, derr := h.ref(ctx, rt.repo, ""); derr == nil {
				h.answer(w, r, http.StatusNotFound, codeRevisionNotFound, "Invalid rev id: "+rt.rev, "", "", start)
				return
			}
		}
		h.answer(w, r, http.StatusNotFound, codeRepoNotFound, "Repository Not Found: "+rt.repo.name(), "", "", start)
	case errors.Is(err, cache.ErrDenied):
		h.denied(w, r, rt.repo, start)
	case errors.Is(err, store.ErrInvalidKey):
		h.answer(w, r, http.StatusBadRequest, "", "that id or revision cannot be stored", "", "", start)
	case errors.Is(err, cache.ErrClosed):
		h.answerResult(w, r, http.StatusServiceUnavailable, cache.Failed, "", "shutting down", "", start)
	case errors.Is(err, errUnreadable):
		// Said once already, when the answer was read (lookup).
		h.answerResult(w, r, http.StatusBadGateway, cache.Failed, "", "the upstream's answer cannot be read by this mirror", "", start)
	default:
		h.f.log.Warn("hf: lookup failed", "repo", h.repo.Name, "id", rt.repo.name(), "rev", rt.rev, "err", err)
		h.answerResult(w, r, http.StatusBadGateway, cache.Failed, "", "the upstream failed and nothing is held", "", start)
	}
}

// info answers GET /api/<type>/<id>[/revision/<rev>] (survey U16): the
// stored info, whatever else the query holds (blobs, securityStatus), a
// superset of what the client asked; a projection by expand[] is relayed,
// uncached, since the stored info cannot answer for fields it lacks.
func (h *repoHandler) info(w *guard, r *http.Request, rt route, res resolved, start time.Time) {
	if expand, ok := r.URL.Query()["expand[]"]; ok {
		h.expandedInfo(w, r, res, expand, start)
		return
	}
	body, err := res.page.Body()
	if err != nil {
		h.answerResult(w, r, http.StatusBadGateway, cache.Failed, "", "the info could not be read", "", start)
		return
	}
	h.sendJSON(w, r, body, res, rt, start)
}

// sendJSON writes a document the mirror answers from the store.
func (h *repoHandler) sendJSON(w http.ResponseWriter, r *http.Request, body []byte, res resolved, rt route, start time.Time) {
	hd := w.Header()
	hd.Set("Content-Type", "application/json; charset=utf-8")
	hd.Set("Content-Length", strconv.Itoa(len(body)))
	hd.Set(cache.CacheHeader, string(res.result))
	hd.Set("Cache-Control", cacheControl(rt))
	w.WriteHeader(http.StatusOK)
	n := 0
	if r.Method != http.MethodHead {
		n, _ = w.Write(body)
	}
	h.record(r, cache.Outcome{Result: res.result, Status: http.StatusOK, Upstream: res.up.Name, Bytes: int64(n)}, start)
}

// cacheControl is what an answer tells the caches in front of the mirror:
// a commit's never changes, a branch's may after the next revalidation.
func cacheControl(rt route) string {
	if isCommit(rt.rev) {
		return immutableCache
	}
	return "no-cache"
}

// expandedInfo relays an info asked with expand[] (survey U16).
func (h *repoHandler) expandedInfo(w *guard, r *http.Request, res resolved, expand []string, start time.Time) {
	if len(expand) > 64 {
		h.answer(w, r, http.StatusBadRequest, "", "too many expand[] fields", "", "", start)
		return
	}
	q := make([]string, 0, len(expand))
	for _, e := range expand {
		if !expandRE.MatchString(e) {
			h.answer(w, r, http.StatusBadRequest, "", "an expand[] field is a name", "", "", start)
			return
		}
		q = append(q, "expand%5B%5D="+e)
	}
	target := res.up.URL + res.canon.apiPath() + "/revision/" + res.sha + "?" + strings.Join(q, "&")
	h.forward(w, r, res, target, start)
}

// forward relays a request through Engine.Forward, which answers and
// counts it, and sends its answer without xetHash (survey U9, U24). An
// upstream's 401 is a gated file the upstream token cannot read, or a
// token the upstream refuses: the first is GatedRepo (survey U8(e)), the
// second a failure, never a 401, which from the mirror means its own
// credentials.
func (h *repoHandler) forward(w *guard, r *http.Request, res resolved, target string, start time.Time) {
	b := newBuffered()
	fr := r
	if r.Method == http.MethodHead {
		// Forward takes GET and POST: a HEAD is asked as a GET, and answered
		// below with the GET's headers and no body (the review of Plan U,
		// U-M1).
		fr = r.Clone(r.Context())
		fr.Method = http.MethodGet
	}
	out := h.f.deps.Engine.Forward(b, fr, cache.ForwardRequest{Repo: h.repo, Upstream: res.up, URL: target, MaxBody: maxForwardBody,
		Headers: []string{headerErrorCode, headerErrorMessage}})
	if out.Status == statusClientClosed {
		return
	}
	switch {
	case b.status == http.StatusUnauthorized && res.gated:
		h.upstreamGated(w, r, res)
		return
	case b.status == http.StatusUnauthorized:
		h.writeError(w, r, http.StatusBadGateway, "", "the upstream refused the mirror's credentials", "")
		return
	}
	body := b.body.Bytes()
	if b.status == http.StatusOK {
		stripped, err := stripXet(body)
		if err != nil {
			h.writeError(w, r, http.StatusBadGateway, "", "the upstream's answer is not JSON", "")
			return
		}
		body = stripped
	}
	hd := w.Header()
	for _, k := range []string{"Content-Type", "X-Content-Type-Options", cache.CacheHeader, headerErrorCode, headerErrorMessage} {
		if v := b.h.Get(k); v != "" {
			hd.Set(k, headerText(v))
		}
	}
	hd.Set("Content-Length", strconv.Itoa(len(body)))
	hd.Set("Cache-Control", "no-store")
	w.WriteHeader(b.status)
	if r.Method != http.MethodHead {
		_, _ = w.Write(body)
	}
}

// tree answers GET /api/<type>/<id>/tree/<rev>[/<path>] (survey U11): one
// page of the listing, kept under the commit and the query, with its next
// page on the mirror. A path the info shows is no directory is an
// EntryNotFound with no upstream request (transformers'
// additional_chat_templates, datasets' data).
func (h *repoHandler) tree(w *guard, r *http.Request, rt route, res resolved, start time.Time) {
	if rt.path != "" && !res.in.dirs[rt.path] {
		h.answer(w, r, http.StatusNotFound, codeEntryNotFound, fmt.Sprintf("%s does not exist on %q", rt.path, res.sha), res.sha, res.up.Name, start)
		return
	}
	q, ok := treeQuery(r.URL.Query())
	if !ok {
		h.answer(w, r, http.StatusBadRequest, "", "recursive and expand are true or false, limit a number up to 1000, cursor the Hub's", "", "", start)
		return
	}
	query := q.Encode()
	where := ""
	if rt.path != "" {
		where = "/" + escapePath(rt.path)
	}
	key := treeKey(res.canon, res.sha, rt.path, query)
	pg, err := h.lookup(r.Context(), res.canon.name(), res.up, func(up *config.Upstream) cache.LookupRequest {
		return cache.LookupRequest{
			Repo: h.repo, Name: res.canon.name(), Key: key, Negative: key, Immutable: true,
			Kind: store.KindPage, Package: res.canon.name(), ContentType: "application/json",
			URL: func(up *config.Upstream) string {
				return up.URL + res.canon.apiPath() + "/tree/" + res.sha + where + "?" + query
			},
			Status: hubStatus(up),
			Transform: func(p *upstream.PageResponse) (*upstream.PageResponse, error) {
				body, err := newTreePage(p.Body, p.Header.Get("Link"))
				if err != nil {
					return nil, err
				}
				return &upstream.PageResponse{Status: p.Status, Header: p.Header, Body: body}, nil
			},
		}
	})
	if errors.Is(err, cache.ErrNotFound) {
		h.answer(w, r, http.StatusNotFound, codeEntryNotFound, fmt.Sprintf("%s does not exist on %q", rt.path, res.sha), res.sha, res.up.Name, start)
		return
	}
	if err != nil {
		h.lookupError(w, r, rt, err, start)
		return
	}
	b, err := pg.Body()
	var page treePage
	if err == nil {
		page, err = readTreePage(b)
	}
	if err != nil {
		h.answerResult(w, r, http.StatusBadGateway, cache.Failed, "", "the tree page could not be read", "", start)
		return
	}
	if page.Next != "" {
		// Absolute, since huggingface_hub follows it as it is (survey U11),
		// and on the commit, since the cursor is the commit's.
		next := url.Values{}
		for k, v := range q {
			next[k] = v
		}
		next.Set("cursor", page.Next)
		w.link = "<" + guides.HostFrom(r, h.f.deps.Trusted) + format.Prefix(r, "/"+h.repo.Name) +
			"/" + res.canon.apiPath() + "/tree/" + res.sha + where + "?" + next.Encode() + `>; rel="next"`
	}
	res.result = worse(res.result, pg.Result)
	h.sendJSON(w, r, page.Entries, res, rt, start)
}

// treeQuery is a tree page's query as the Hub normalises it: recursive and
// expand as true or false, limit when given (at most 1 000, the Hub's
// bound), cursor when given. Anything else a client adds is dropped, so
// that it reaches neither a key nor the upstream.
func treeQuery(in url.Values) (url.Values, bool) {
	out := url.Values{}
	for _, k := range []string{"recursive", "expand"} {
		b, ok := parseBool(in.Get(k))
		if !ok {
			return nil, false
		}
		out.Set(k, strconv.FormatBool(b))
	}
	if l := in.Get("limit"); l != "" {
		n, err := strconv.Atoi(l)
		if err != nil || n < 1 || n > 1000 {
			return nil, false
		}
		out.Set("limit", strconv.Itoa(n))
	}
	if c := in.Get("cursor"); c != "" {
		if !validCursor(c) {
			return nil, false
		}
		out.Set("cursor", c)
	}
	return out, true
}

// parseBool reads a query flag as Python's clients write it.
func parseBool(s string) (bool, bool) {
	switch strings.ToLower(s) {
	case "", "false", "0":
		return false, true
	case "true", "1":
		return true, true
	}
	return false, false
}

// pathsInfo relays POST /api/<type>/<id>/paths-info/<rev> (survey U9),
// uncached, to the commit the revision names, with the paths sorted and
// deduplicated into the form the Hub reads.
func (h *repoHandler) pathsInfo(w *guard, r *http.Request, rt route, res resolved, start time.Time) {
	if r.ContentLength > maxPathsInfoBody {
		h.answer(w, r, http.StatusRequestEntityTooLarge, "", "the request body is larger than 1 MiB", "", "", start)
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxPathsInfoBody+1))
	switch {
	case err != nil && r.Context().Err() != nil:
		h.record(r, cache.Outcome{Status: statusClientClosed}, start)
		return
	case err != nil:
		h.answer(w, r, http.StatusBadRequest, "", "the request body could not be read", "", "", start)
		return
	case len(raw) > maxPathsInfoBody:
		h.answer(w, r, http.StatusRequestEntityTooLarge, "", "the request body is larger than 1 MiB", "", "", start)
		return
	}
	paths, expand, ok := readPathsInfo(r.Header.Get("Content-Type"), raw)
	if !ok {
		h.answer(w, r, http.StatusBadRequest, "", "paths-info takes paths, each a file or directory path, and expand", "", "", start)
		return
	}
	form := url.Values{"paths": paths, "expand": {strconv.FormatBool(expand)}}.Encode()
	fr := r.Clone(r.Context())
	fr.Body = io.NopCloser(strings.NewReader(form))
	fr.ContentLength = int64(len(form))
	fr.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	fr.Header.Del("Content-Encoding")
	h.forward(w, fr, res, res.up.URL+res.canon.apiPath()+"/paths-info/"+res.sha, start)
}

// readPathsInfo reads a paths-info body, a form or JSON (survey §8.3),
// into its paths, sorted and deduplicated, and its expand flag.
func readPathsInfo(contentType string, raw []byte) ([]string, bool, bool) {
	var paths []string
	var expand bool
	mt, _, _ := mime.ParseMediaType(contentType)
	if mt == "application/json" {
		var in struct {
			Paths  []string `json:"paths"`
			Expand bool     `json:"expand"`
		}
		if json.Unmarshal(raw, &in) != nil {
			return nil, false, false
		}
		paths, expand = in.Paths, in.Expand
	} else {
		v, err := url.ParseQuery(string(raw))
		if err != nil {
			return nil, false, false
		}
		var ok bool
		if expand, ok = parseBool(v.Get("expand")); !ok {
			return nil, false, false
		}
		paths = v["paths"]
	}
	if len(paths) == 0 || len(paths) > maxPathsInfoPaths {
		return nil, false, false
	}
	for _, p := range paths {
		if !validPath(p) {
			return nil, false, false
		}
	}
	slices.Sort(paths)
	return slices.Compact(paths), expand, true
}

// file answers HEAD and GET of /<id>/resolve/<rev>/<path> (AI spec §5.3,
// §6.2, survey U1, U5, U6, U13). After the gated check: the file's entry
// in the info (a 404 wins over a refusal, so that datasets' <name>.py
// probe of a repo without one stays a 404, U22), then the class policy,
// then the bytes.
func (h *repoHandler) file(w *guard, r *http.Request, rt route, res resolved, start time.Time) {
	e, ok := res.in.files[rt.path]
	if !ok {
		h.answer(w, r, http.StatusNotFound, codeEntryNotFound, "Entry not found", res.sha, res.up.Name, start)
		return
	}
	if class := h.pol.refused(rt.path, rt.repo.name(), res.canon.name()); class != "" {
		h.refuse(w, r, res, rt.path, class, start)
		return
	}
	if r.Method == http.MethodHead {
		h.head(w, r, rt, res, e, start)
		return
	}
	q := h.fileRequest(rt, res, e)
	if r.Header.Get("Range") != "" && !h.f.deps.Engine.Held(r.Context(), store.ID{Repo: h.repo.Name, Upstream: res.up.Name, Key: q.Key}) {
		h.fillLater(q)
	}
	// failed is a fill of a gated repo that the engine failed: its answer
	// waits for the Outcome, which says whether the upstream refused the
	// file or could not be had.
	failed := false
	w.onWrite = func(status int) (int, bool) {
		switch {
		case (status == http.StatusOK || status == http.StatusPartialContent) && !sizeAgrees(w.Header(), status, e.size):
			// A relayed answer, which neither the store nor a fill has
			// checked: one whose size is not the file's (an error page,
			// another object's bytes) must not go out under the file's
			// ETag, which a resumed download trusts (the review of Plan U,
			// U-M4).
			h.writeError(w.ResponseWriter, r, http.StatusBadGateway, "", "the upstream's answer is not the size of the file", "")
			return status, true
		case status == http.StatusOK || status == http.StatusPartialContent || status == http.StatusNotModified:
			setFileHeaders(w.Header(), res.sha, rt.path, e)
			if status != http.StatusNotModified {
				w.Header().Set("Accept-Ranges", "bytes")
			}
		case (status == http.StatusUnauthorized || status == http.StatusForbidden) && res.gated:
			// The engine relays an upstream's 401 or 403 on a pass-through
			// (survey U8(e)): a gated repo's refusal.
			h.upstreamGated(w.ResponseWriter, r, res)
			return status, true
		case status == http.StatusUnauthorized:
			h.writeError(w.ResponseWriter, r, http.StatusBadGateway, "", "the upstream refused the mirror's credentials", "")
			return status, true
		case status == http.StatusBadGateway && res.gated:
			failed = true
			return status, true
		case status == http.StatusNotFound:
			h.writeError(w.ResponseWriter, r, http.StatusNotFound, codeEntryNotFound, "Entry not found upstream", res.sha)
			return status, true
		}
		return status, false
	}
	out := h.f.deps.Engine.ServeFile(w, r, q)
	if failed {
		// Only the upstream's own refusal is GatedRepo; an outage, a broken
		// fill or a mismatch stays a 502, which a client retries (the review
		// of Plan U, U-I2).
		if upstreamRefused(out.Err) {
			h.upstreamGated(w.ResponseWriter, r, res)
		} else {
			h.writeError(w.ResponseWriter, r, http.StatusBadGateway, "", "the upstream failed", "")
		}
	}
}

// sizeAgrees reports whether an answer of a file is of the file's size.
// Only an answer relayed from the upstream is checked (the re-review of
// Plan U, R-M2): a hit and a fill always agree, the store and the fill's
// check having seen the bytes, and a hit of several ranges is a 206
// multipart/byteranges that names no total. A relay agrees when it is a
// 200 whose Content-Length is the size or a 206 whose Content-Range total
// is; a relayed multipart 206, whose size cannot be checked, is refused on
// purpose, as is a 200 with no length.
func sizeAgrees(h http.Header, status int, size int64) bool {
	if h.Get(cache.CacheHeader) != string(cache.Passthrough) {
		return true
	}
	if status == http.StatusPartialContent {
		_, total, ok := strings.Cut(h.Get("Content-Range"), "/")
		n, err := strconv.ParseInt(total, 10, 64)
		return ok && err == nil && n == size
	}
	n, err := strconv.ParseInt(h.Get("Content-Length"), 10, 64)
	return err == nil && n == size
}

// upstreamRefused reports whether a fill failed on the upstream's refusal
// of a gated file (survey §8.4): a 401 or a 403 whose code is GatedRepo,
// or none (the Hub's answer to a token it does not know).
func upstreamRefused(err error) bool {
	var se *cache.UpstreamStatusError
	if !errors.As(err, &se) || (se.Status != http.StatusUnauthorized && se.Status != http.StatusForbidden) {
		return false
	}
	code := se.Header.Get(headerErrorCode)
	return code == "" || code == codeGatedRepo
}

// fileRequest describes a file's bytes to the engine: its blob key, and a
// fill of the commit's resolve URL checked against the info's hash and size
// (survey U4, U5, U5b). Its Package is the canonical id, which the index
// credits the blob to (survey U21).
func (h *repoHandler) fileRequest(rt route, res resolved, e entry) cache.FileRequest {
	algo, want, key := algoGitSHA1, e.oid, gitSHA1Key(e.oid)
	if e.lfs() {
		algo, want, key = algoSHA256, e.sha256, sha256Key(e.sha256)
	}
	target := res.up.URL + res.canon.resolvePath() + "/resolve/" + res.sha + "/" + escapePath(rt.path)
	return cache.FileRequest{
		Repo: h.repo, Upstream: res.up, Key: key, Kind: store.KindFile, Package: res.canon.name(),
		ContentType: "application/octet-stream",
		ResolveVerifier: func(context.Context) (string, cache.Verifier, error) {
			v, err := newVerifier(algo, want, e.size)
			return target, v, err
		},
		ETag:    fileETag(e),
		Mutable: !isCommit(rt.rev),
	}
}

// head answers a HEAD of a file from the info, with no upstream request
// (survey U1). Under a branch it is a relative 307 to the commit's URL, as
// the Hub answers for its own files (survey U6): the client then GETs the
// commit's URL, and gets the bytes the HEAD described even when the branch
// moves in between.
func (h *repoHandler) head(w http.ResponseWriter, r *http.Request, rt route, res resolved, e entry, start time.Time) {
	if !isCommit(rt.rev) {
		h.redirect(w, r, format.Prefix(r, "/"+h.repo.Name)+rt.before+res.canon.id+"/resolve/"+res.sha+"/"+escapePath(rt.path), false, res, start)
		return
	}
	hd := w.Header()
	setFileHeaders(hd, res.sha, rt.path, e)
	hd.Set("Accept-Ranges", "bytes")
	hd.Set("Content-Type", "application/octet-stream")
	hd.Set("Content-Length", strconv.FormatInt(e.size, 10))
	hd.Set("Cache-Control", immutableCache)
	hd.Set(cache.CacheHeader, string(res.result))
	w.WriteHeader(http.StatusOK)
	h.record(r, cache.Outcome{Result: res.result, Status: http.StatusOK, Upstream: res.up.Name}, start)
}

// fillLater starts the whole file's fill for a Range request on a file the
// store does not hold (survey U13): the range is relayed as step 1 relays
// it, and the next request is a hit. At most backgroundFills run per repo;
// the engine's single flight makes the ranges of one file one download, and
// its low-disk rule keeps a full disk from filling further. The fill
// belongs to the engine, not to the request that started it: it runs on the
// engine's context and shutdown waits for it.
func (h *repoHandler) fillLater(q cache.FileRequest) {
	select {
	case h.background <- struct{}{}:
	default:
		return
	}
	started := h.f.deps.Engine.Go(func(ctx context.Context) {
		defer func() { <-h.background }()
		obj, _, err := h.f.deps.Engine.OpenFile(ctx, q)
		if err != nil {
			h.f.log.Debug("hf: background fill", "repo", h.repo.Name, "key", q.Key, "err", err)
			return
		}
		obj.Close()
	})
	if !started {
		<-h.background
	}
}

// refuse answers a file whose class refuse lists and no allow lifts (AI
// spec §8.2): a 403 PolicyRefused naming the class, the setting and the
// exception to add, counted per repo and class and logged with the repo id
// and the file. It is not audited, as a deny is not.
func (h *repoHandler) refuse(w http.ResponseWriter, r *http.Request, res resolved, file, class string, start time.Time) {
	h.f.refused.Inc(h.repo.Name, class)
	h.f.log.Info("hf: file refused", "repo", h.repo.Name, "id", res.canon.name(), "file", file, "class", class)
	msg := fmt.Sprintf("%s is refused by this mirror: it is of class %s (%s), which refuse: lists for the %s repo; an allow: entry { repo: %s, classes: [%s], reason: ... } in the KissMirror configuration lifts it",
		file, class, classWhy[class], h.repo.Name, res.canon.name(), class)
	h.answerRefused(w, r, codePolicyRefused, msg, res.up.Name, start)
}

// upstreamGated answers a file of a listed gated repo that the upstream
// refused (survey U8(e)), with a 401 or a 403 and nothing else
// (upstreamRefused): 403 GatedRepo, not the Hub's 401, since a 401 from the
// mirror means the mirror's own credentials. One event per repo tells the
// operator which token to fix.
func (h *repoHandler) upstreamGated(w http.ResponseWriter, r *http.Request, res resolved) {
	if h.f.events != nil {
		h.f.events.Add(metrics.Event{Level: "warn", Repo: h.repo.Name, Upstream: res.up.Name,
			Message: fmt.Sprintf("the upstream refuses the files of the gated repo %s: its token must be set (auth:) and have accepted the repo's licence on the Hub", res.canon.name())})
	}
	h.writeError(w, r, http.StatusForbidden, codeGatedRepo,
		fmt.Sprintf("Access to %s is restricted upstream: the mirror's upstream token cannot read it", res.canon.name()), "")
}

// denied answers a repo id the deny list matches: 403 with no code, as
// step-1 §6.5, and the id in X-Error-Message.
func (h *repoHandler) denied(w http.ResponseWriter, r *http.Request, id repoID, start time.Time) {
	h.answerRefused(w, r, "", fmt.Sprintf("%s is denied by the %s repo's deny list", id.name(), h.repo.Name), "", start)
}

// redirect answers a 307 to a path of the mirror's own (survey U6, U7).
func (h *repoHandler) redirect(w http.ResponseWriter, r *http.Request, location string, keepQuery bool, res resolved, start time.Time) {
	if keepQuery && r.URL.RawQuery != "" {
		location += "?" + r.URL.RawQuery
	}
	hd := w.Header()
	hd.Set("Location", location)
	hd.Set("Cache-Control", "no-cache")
	hd.Set(cache.CacheHeader, string(res.result))
	w.WriteHeader(http.StatusTemporaryRedirect)
	up := ""
	if res.up != nil {
		up = res.up.Name
	}
	h.record(r, cache.Outcome{Result: res.result, Status: http.StatusTemporaryRedirect, Upstream: up}, start)
}

// answer writes an error the mirror decides, with the result its status
// gives (spec §6.8): a 404 is "not found", a 400 has none.
func (h *repoHandler) answer(w http.ResponseWriter, r *http.Request, status int, code, msg, commit, up string, start time.Time) {
	var res cache.Result
	switch {
	case status == http.StatusNotFound:
		res = cache.NotFound
	case status >= 500:
		res = cache.Failed
	}
	h.answerResult(w, r, status, res, code, msg, commit, start)
}

func (h *repoHandler) answerResult(w http.ResponseWriter, r *http.Request, status int, res cache.Result, code, msg, commit string, start time.Time) {
	n := h.writeError(w, r, status, code, msg, commit)
	h.record(r, cache.Outcome{Result: res, Status: status, Bytes: int64(n)}, start)
}

// answerRefused is a 403: a deny, a gated repo, a refused class.
func (h *repoHandler) answerRefused(w http.ResponseWriter, r *http.Request, code, msg, up string, start time.Time) {
	n := h.writeError(w, r, http.StatusForbidden, code, msg, "")
	h.record(r, cache.Outcome{Result: cache.Refused, Status: http.StatusForbidden, Upstream: up, Bytes: int64(n)}, start)
}

func (h *repoHandler) writeError(w http.ResponseWriter, r *http.Request, status int, code, msg, commit string) int {
	return writeError(w, r, status, code, msg, commit)
}

func (h *repoHandler) record(r *http.Request, out cache.Outcome, start time.Time) {
	h.f.deps.Engine.Record(r, h.repo.Name, out, time.Since(start))
}

// worse is the result of a request that ran two lookups: a miss when
// either went upstream, stale when either was served stale.
func worse(a, b cache.Result) cache.Result {
	switch {
	case a == cache.Miss || b == cache.Miss:
		return cache.Miss
	case a == cache.Stale || b == cache.Stale:
		return cache.Stale
	}
	return cache.Hit
}
