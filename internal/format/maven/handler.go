package maven

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/zone33hq/kissmirror/internal/cache"
	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/store"
	"github.com/zone33hq/kissmirror/internal/upstream"
)

// Content types, used when the upstream sends none.
const (
	xmlType     = "application/xml"
	textType    = "text/plain; charset=utf-8"
	octetStream = "application/octet-stream"
)

// readOnly is the line a write is refused with (§2, npm spec §4): hosted
// Maven repositories are the hosted step.
const readOnly = "this mirror is read-only; publishing is not available"

// testHookAnchored is called when anchor returns: for testing only, nil in
// production. A test clears the low-disk flag there, between the anchor and
// the fill (maven spec §12).
var testHookAnchored func()

// errChecksumUnavailable is what anchor gives when a checksum file cannot
// be kept because the disk is nearly full: the upstream may well publish
// one, so it is not "no checksum". The artifact is then proxied, unverified
// and never stored (maven spec §12), since the low-disk flag can clear
// before a fill starts, and a fill with no hash would store it unchecked.
var errChecksumUnavailable = errors.New("maven: checksum file not kept on a nearly full disk")

type repoHandler struct {
	f    *Format
	repo *config.Repo
}

func (h *repoHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	switch r.Method {
	case http.MethodGet, http.MethodHead:
	case http.MethodPut, http.MethodPost, http.MethodDelete, http.MethodPatch:
		// Read-only (§2): mvn deploy is refused before anything is looked
		// up. A refused method has no result (step-1 spec §6.8).
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, readOnly, http.StatusMethodNotAllowed)
		h.record(r, cache.Outcome{Status: http.StatusMethodNotAllowed}, start)
		return
	default:
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		h.record(r, cache.Outcome{Status: http.StatusMethodNotAllowed}, start)
		return
	}
	// The key is the decoded path, and every upstream URL is built from it,
	// never from the request's spelling (§4, raw's rule). A path that cannot
	// be a key answers 400 before any upstream is asked; the one trailing
	// slash of a listing is not part of the key, and the repo root is the
	// only empty path.
	p := strings.TrimPrefix(r.URL.Path, "/")
	if key := strings.TrimSuffix(p, "/"); key != "" || p != "" {
		if err := store.ValidateKey(key); err != nil {
			h.record(r, cache.Fail(w, http.StatusBadRequest, cache.Result(""), "", "that path cannot name an object here"), start)
			return
		}
	}
	l := classify(p)
	switch l.class {
	case classListing:
		h.f.deps.Engine.ServePassthrough(w, r, h.listingRequest(l))
	case classMetadata:
		h.serveMetadata(w, r, l)
	case classMetadataSum:
		h.serveMetadataSum(w, r, l, start)
	case classArtifact:
		h.serveArtifact(w, r, l, start)
	case classChecksum:
		h.serveChecksum(w, r, l, start)
	case classSnapshot:
		// A plain snapshot changes with every deploy: revalidated as raw
		// (§4.1), and listed under its package.
		if h.denied(l) {
			h.fail(w, r, http.StatusForbidden, cache.Refused, "blocked by the deny list", start)
			return
		}
		q := h.rawRequest(l)
		q.Package = l.packageName()
		h.f.deps.Engine.ServeRevalidated(w, r, q)
	default:
		if l.path == prefixesPath && !h.prefixesServed() {
			h.fail(w, r, http.StatusNotFound, cache.NotFound, "not found", start)
			return
		}
		if l.path == prefixesPath {
			// Its computed checksums go out with the metadata's max-age
			// (§4.2), and so does the file they are computed over.
			w = &ageWriter{ResponseWriter: w, maxAge: h.metadataMaxAge(l.path)}
		}
		h.f.deps.Engine.ServeRevalidated(w, r, h.rawRequest(l))
	}
}

// prefixesServed reports whether the repo serves .meta/prefixes.txt and
// its computed checksums (§4.2): only when it has one upstream and no pin.
// The file lists the prefixes of one upstream, and Maven 4 asks nothing of
// a repository outside the prefixes it lists: on a repo with several
// upstreams, or a pin, Central's file would hide the other upstreams'
// groups (a company group pinned before Central). A 404 turns Maven 4's
// filter off for the repo.
func (h *repoHandler) prefixesServed() bool {
	return len(h.repo.Upstreams) == 1 && len(h.repo.Upstreams[0].Names) == 0
}

// rawRequest describes a revalidated object served as it is stored: an
// other-class file, a plain snapshot, and a listing. Pins and the deny list
// match the path, as raw's do (§5.3); the engine checks the deny list
// against it.
func (h *repoHandler) rawRequest(l location) cache.LookupRequest {
	return cache.LookupRequest{
		Repo: h.repo, Name: l.path, Key: l.path, Kind: store.KindRaw,
		URL: func(up *config.Upstream) string { return up.URL + escapePath(l.path) },
	}
}

// listingRequest describes a listing, proxied (§4.1). Pins and the deny
// list match it as the directory it names, with a trailing "/", and a
// checksum or signature suffix cut from a file that fits no layout: the
// directory of a pinned group, com/acme with or without its slash, and
// com/acme.sha1 beside it, follow com/acme/* to the pinned upstream, so
// that no path naming the group reaches another (§5.3).
func (h *repoHandler) listingRequest(l location) cache.LookupRequest {
	q := h.rawRequest(l)
	dir, _ := cutSum(strings.TrimSuffix(l.path, "/"))
	q.Name = dir + "/"
	return q
}

// metadataRequest describes a maven-metadata.xml (§4.2): a page, which the
// engine revalidates every ttl and serves stale while the upstream is down.
func (h *repoHandler) metadataRequest(p string) cache.LookupRequest {
	return cache.LookupRequest{
		Repo: h.repo, Name: p, Key: p, Kind: store.KindPage, ContentType: xmlType,
		URL: func(up *config.Upstream) string { return up.URL + escapePath(p) },
	}
}

// denied reports whether the deny list matches an artifact path: the path
// itself, or its groupId:artifactId (§5.3).
func (h *repoHandler) denied(l location) bool {
	return cache.Denied(h.repo, l.path, l.packageName())
}

// serveMetadata answers a maven-metadata.xml (§4.2), with a max-age of the
// ttl.
func (h *repoHandler) serveMetadata(w http.ResponseWriter, r *http.Request, l location) {
	mw := &ageWriter{ResponseWriter: w, maxAge: h.metadataMaxAge(l.path)}
	h.f.deps.Engine.ServeRevalidated(mw, r, h.metadataRequest(l.path))
}

// maxMetadataAge caps the max-age of metadata for a forever ttl.
const maxMetadataAge = time.Hour

// metadataMaxAge is the max-age a metadata answer and its computed
// checksums go out with (§4.2): the shortest ttl of the upstreams that may
// answer for it, capped at an hour.
func (h *repoHandler) metadataMaxAge(p string) time.Duration {
	age := maxMetadataAge
	for _, up := range cache.Candidates(h.repo, p) {
		if !up.TTL.Forever && up.TTL.D < age {
			age = max(up.TTL.D, 0)
		}
	}
	return age
}

// cacheControl is the header value of a max-age.
func cacheControl(age time.Duration) string {
	return "max-age=" + strconv.FormatInt(int64(age/time.Second), 10)
}

// serveMetadataSum answers maven-metadata.xml.<algo> and
// .meta/prefixes.txt.<algo> (§4.2): the file is obtained exactly as a
// request for it would obtain it, revalidated when stale, and the digest of
// the bytes the mirror holds is the answer, with the metadata's
// Cache-Control. Nothing is stored and nothing is asked of the upstream for
// this path, so the pair a client fetches agrees.
func (h *repoHandler) serveMetadataSum(w http.ResponseWriter, r *http.Request, l location, start time.Time) {
	mp := strings.TrimSuffix(l.path, "."+l.algo)
	q := h.metadataRequest(mp)
	if mp == prefixesPath && !h.prefixesServed() {
		h.fail(w, r, http.StatusNotFound, cache.NotFound, "not found", start)
		return
	}
	if mp == prefixesPath {
		q = h.rawRequest(location{path: mp})
	}
	for round := 0; round < 3; round++ {
		pg, err := h.f.deps.Engine.Page(r.Context(), q, nil)
		if err != nil {
			h.lookupError(w, r, err, "", start)
			return
		}
		// The digest is of the whole copy, streamed from the store, as the
		// file itself is served whole: never of its first MaxPage bytes,
		// and without the file in memory for each request. The files it
		// is computed for are metadata, which are small: one larger than
		// upstream.MaxPage (an upstream's doing) gets a 502 without being
		// read, so that a 40-byte answer never costs a read of a file of
		// any size.
		if pg.Meta != nil && pg.Meta.Size > upstream.MaxPage {
			h.f.deps.Logger.Warn("maven: metadata too large for a computed checksum", "repo", h.repo.Name, "path", mp, "size", pg.Meta.Size)
			h.fail(w, r, http.StatusBadGateway, cache.Failed, "the metadata is too large for a checksum", start)
			return
		}
		rc, err := pg.Open()
		var sum string
		if err == nil {
			sum, err = streamSum(r.Context(), l.algo, rc)
		}
		switch {
		case errors.Is(err, cache.ErrReplaced) || errors.Is(err, store.ErrNotFound):
			continue // the copy was replaced under us: look it up once more
		case r.Context().Err() != nil:
			h.record(r, cache.Outcome{Status: 499, Upstream: pg.Upstream.Name}, start)
			return
		case err != nil:
			h.f.deps.Logger.Error("maven: metadata not read", "repo", h.repo.Name, "path", mp, "err", err)
			h.fail(w, r, http.StatusBadGateway, cache.Failed, "the metadata could not be read", start)
			return
		}
		hd := w.Header()
		hd.Set("Content-Type", textType)
		hd.Set("Content-Length", strconv.Itoa(len(sum)))
		hd.Set("Cache-Control", cacheControl(h.metadataMaxAge(mp)))
		hd.Set(cache.CacheHeader, string(pg.Result))
		w.WriteHeader(http.StatusOK)
		n := 0
		if r.Method != http.MethodHead {
			n, _ = io.WriteString(w, sum)
		}
		h.record(r, cache.Outcome{Result: pg.Result, Status: http.StatusOK, Upstream: pg.Upstream.Name, Bytes: int64(n)}, start)
		return
	}
	h.fail(w, r, http.StatusBadGateway, cache.Failed, "the metadata could not be read", start)
}

// streamSum is the digest of a page's stream, which it closes. It stops
// reading when the request's context ends: a client that went away does
// not leave the mirror hashing the file for nobody.
func streamSum(ctx context.Context, algo string, rc io.ReadCloser) (string, error) {
	defer rc.Close()
	return digest(algo, ctxReader{ctx, rc})
}

// ctxReader reads until its context ends.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

// serveArtifact answers an artifact (§4.3). A file held under one of the
// candidates is served from the store with no upstream request. On a miss
// the checksum file beside it on the upstream is the anchor: fetched first
// and stored, and the artifact is verified against it by the fill.
func (h *repoHandler) serveArtifact(w http.ResponseWriter, r *http.Request, l location, start time.Time) {
	if h.denied(l) {
		h.fail(w, r, http.StatusForbidden, cache.Refused, "blocked by the deny list", start)
		return
	}
	if len(cache.Candidates(h.repo, l.path)) == 0 {
		h.fail(w, r, http.StatusNotFound, cache.NotFound, "not found", start)
		return
	}
	up, hash, err := h.artifactUpstream(r.Context(), l)
	switch {
	case errors.Is(err, errChecksumUnavailable):
		h.passthrough(w, r, l, up)
	case err != nil:
		h.resolveError(w, r, err, up.Name, start)
	case up == nil:
		h.fail(w, r, http.StatusNotFound, cache.NotFound, "not found upstream", start)
	default:
		h.serveVerified(w, r, l, up, hash, start)
	}
}

// passthrough proxies an artifact from one upstream without storing it
// (maven spec §12): its checksum file could not be kept on a nearly full
// disk, so nothing can verify a fill, and the client's own check of the
// upstream's checksum file is the only one. The engine is handed the repo
// with that upstream alone, so that the bytes come from the upstream whose
// checksum file the client checks them against (§4.3).
func (h *repoHandler) passthrough(w http.ResponseWriter, r *http.Request, l location, up *config.Upstream) {
	one := *h.repo
	one.Upstreams = []*config.Upstream{up}
	q := h.rawRequest(l)
	q.Repo = &one
	out := h.f.deps.Engine.ServePassthrough(w, r, q)
	h.noteOutcome(up, l.path, out)
}

// artifactUpstream is the candidate that serves an artifact, and the
// anchor when choosing it took learning it (nil otherwise: serveVerified
// learns it on a miss). A candidate that holds the file is it. A repo with
// several candidates serves the first that has the path (§2): the first
// whose checksum file is there, or, for one that publishes none, whose
// artifact is; the order is a security decision, so a candidate that fails
// stops the search rather than handing the path to the next (npm spec
// §4.3, §5.3), and the error names it. None, and no error, is a 404.
func (h *repoHandler) artifactUpstream(ctx context.Context, l location) (*config.Upstream, *string, error) {
	cands := cache.Candidates(h.repo, l.path)
	for _, up := range cands {
		if h.held(ctx, up, l.path) {
			return up, nil, nil
		}
	}
	if cands = h.notAbsent(cands, l.path); len(cands) == 0 {
		return nil, nil, nil
	}
	if len(cands) == 1 {
		return cands[0], nil, nil
	}
	for i, up := range cands {
		hash, err := h.anchor(ctx, up, l)
		if err != nil {
			return up, nil, err
		}
		if hash != "" || i == len(cands)-1 {
			return up, &hash, nil
		}
		// No checksum here: does this upstream have the artifact at all?
		// It is fetched to the store to know, and then served from there.
		obj, _, err := h.f.deps.Engine.OpenFile(ctx, h.fileRequest(up, l.path, l.packageName(), octetStream, ""))
		switch {
		case err == nil:
			obj.Close()
			h.noChecksum(up, l)
			return up, &hash, nil
		case errors.Is(err, cache.ErrNotFound):
			h.noteAbsent(up, l.path)
			continue
		case errors.Is(err, cache.ErrUnavailable):
			// Not kept now (a nearly full disk): this upstream answers,
			// proxied.
			return up, &hash, nil
		}
		return up, nil, err
	}
	return nil, nil, nil
}

// serveVerified serves an artifact of an upstream through the engine, which
// answers and counts the request. On a miss the hash is the one given, or,
// when none is, the one the checksum file gives (anchor), learned before
// the engine is asked: a checksum file that cannot be kept on a nearly full
// disk proxies the artifact instead (passthrough, §12). An artifact stored
// without a checksum raises the event of §4.3.
func (h *repoHandler) serveVerified(w http.ResponseWriter, r *http.Request, l location, up *config.Upstream, given *string, start time.Time) {
	if given == nil && !h.held(r.Context(), up, l.path) {
		hash, err := h.anchor(r.Context(), up, l)
		switch {
		case errors.Is(err, errChecksumUnavailable):
			h.passthrough(w, r, l, up)
			return
		case err != nil:
			h.resolveError(w, r, err, up.Name, start)
			return
		}
		given = &hash
	}
	unverified := false
	q := h.fileRequest(up, l.path, l.packageName(), octetStream, "")
	q.Resolve = func(ctx context.Context) (string, string, error) {
		hash := ""
		if given != nil {
			hash = *given
		} else {
			// The artifact was held when serveVerified looked and has gone
			// since (a cleanup): the anchor is learned here. A checksum
			// file that cannot be kept then fails the request (502) rather
			// than let a fill store the artifact unchecked (§12).
			var err error
			if hash, err = h.anchor(ctx, up, l); err != nil {
				return "", "", err
			}
		}
		unverified = hash == ""
		return up.URL + escapePath(l.path), hash, nil
	}
	out := h.f.deps.Engine.ServeFile(w, r, q)
	if unverified && out.Result == cache.Miss && out.Status == http.StatusOK {
		h.noChecksum(up, l)
	}
	h.noteOutcome(up, l.path, out)
}

// noChecksum raises the event of §4.3 for an artifact stored with no
// checksum to verify it: one per repo per start, naming the first such
// path, since an event is a line for an operator (events.go).
func (h *repoHandler) noChecksum(up *config.Upstream, l location) {
	h.f.events.add("nochecksum\x00"+h.repo.Name, "info", h.repo.Name, up.Name,
		"%s has no checksum file upstream (.sha256 or .sha1): stored unverified; so is every other such artifact of this repo", l.path)
}

// anchor is the checksum the upstream publishes beside an artifact (§4.3):
// <file>.sha256, else <file>.sha1, each obtained as an artifact-checksum
// file through the engine, from the store when held, otherwise fetched once
// and stored, so that the client's own check later sees the same file. It
// is "<algo>:<hex>" for the fill, or "" when the upstream publishes neither
// file or only ones that do not read; errChecksumUnavailable when a file
// could not be kept on a nearly full disk, which is not "neither" (§12).
//
// A file the upstream answered 404 for within its not_found_ttl (absent.go),
// and that the store does not hold since, is skipped, which saves Central's
// .sha256 on every fill. The memory never decides that an artifact goes
// unverified, though: when nothing else gave a checksum, the files it
// skipped are asked again, since any client can have asked for the
// checksum of a version before it was published.
func (h *repoHandler) anchor(ctx context.Context, up *config.Upstream, l location) (string, error) {
	if testHookAnchored != nil {
		defer testHookAnchored()
	}
	var skipped []anchorAlgo
	for _, a := range anchorAlgos {
		key := l.path + "." + a.algo
		if len(h.notAbsent([]*config.Upstream{up}, key)) == 0 && !h.held(ctx, up, key) {
			skipped = append(skipped, a)
			continue
		}
		if sum, err := h.anchorSum(ctx, up, l, a); sum != "" || err != nil {
			return sum, err
		}
	}
	for _, a := range skipped {
		if sum, err := h.anchorSum(ctx, up, l, a); sum != "" || err != nil {
			return sum, err
		}
	}
	return "", nil
}

// anchorSum obtains one checksum file of an artifact for anchor: "<algo>:<hex>",
// or "" when the upstream has no such file or one that does not read, or
// errChecksumUnavailable when it cannot be kept on a nearly full disk.
func (h *repoHandler) anchorSum(ctx context.Context, up *config.Upstream, l location, a anchorAlgo) (string, error) {
	key := l.path + "." + a.algo
	obj, _, err := h.f.deps.Engine.OpenFile(ctx, h.fileRequest(up, key, l.packageName(), textType, ""))
	switch {
	case errors.Is(err, cache.ErrNotFound):
		h.noteAbsent(up, key)
		return "", nil
	case errors.Is(err, cache.ErrUnavailable):
		// A nearly full disk keeps nothing: the artifact is proxied too,
		// never stored, and a proxied file is checked by its client alone
		// (step-1 spec §10, maven spec §12). The flag can clear before the
		// fill starts, so this is a distinct answer and not "no checksum",
		// which would let the fill store the artifact with no hash. Any
		// other reason not to keep a checksum file must not let the
		// artifact be stored unchecked either.
		if h.f.deps.Engine.Status().LowDisk {
			return "", errChecksumUnavailable
		}
		return "", err
	case err != nil:
		return "", err
	}
	defer obj.Close()
	if sum := readChecksum(obj, a.digits); sum != "" {
		return a.algo + ":" + sum, nil
	}
	return "", nil
}

// serveChecksum answers a checksum or signature file of an artifact
// (§4.3): an immutable file, stored as the upstream wrote it and checked by
// nobody but the client. It comes from the upstream that serves the
// artifact (artifactUpstream), so that the client's check sees what the
// mirror verified against and never a checksum of another upstream's
// bytes; with several candidates and the artifact held by none, finding
// that upstream may fetch the artifact's checksum files, or the artifact,
// as the artifact's own request would. A checksum file the store holds
// already, fetched as the anchor of a fill, is served from there.
func (h *repoHandler) serveChecksum(w http.ResponseWriter, r *http.Request, l location, start time.Time) {
	if h.denied(l) {
		h.fail(w, r, http.StatusForbidden, cache.Refused, "blocked by the deny list", start)
		return
	}
	cands := cache.Candidates(h.repo, l.path)
	if len(cands) == 0 {
		h.fail(w, r, http.StatusNotFound, cache.NotFound, "not found", start)
		return
	}
	serve := func(up *config.Upstream) {
		out := h.f.deps.Engine.ServeFile(w, r, h.fileRequest(up, l.path, l.packageName(), textType, up.URL+escapePath(l.path)))
		h.noteOutcome(up, l.path, out)
	}
	// The artifact the file is beside: a checksum of a signature
	// (.asc.sha1) is beside the artifact too.
	art := l
	art.path, art.class, art.algo = strings.TrimSuffix(l.path, "."+l.algo), classArtifact, ""
	for _, up := range cands {
		if h.held(r.Context(), up, art.path) {
			// A file the upstream did not publish beside the artifact
			// is remembered (absent.go): asked again once its
			// not_found_ttl is over, not on each request (§8.2).
			if !h.held(r.Context(), up, l.path) && len(h.notAbsent([]*config.Upstream{up}, l.path)) == 0 {
				h.fail(w, r, http.StatusNotFound, cache.NotFound, "not found upstream", start)
				return
			}
			serve(up)
			return
		}
	}
	for _, up := range cands {
		if h.held(r.Context(), up, l.path) {
			serve(up)
			return
		}
	}
	if len(cands) == 1 {
		if len(h.notAbsent(cands, l.path)) == 0 {
			h.fail(w, r, http.StatusNotFound, cache.NotFound, "not found upstream", start)
			return
		}
		serve(cands[0])
		return
	}
	up, _, err := h.artifactUpstream(r.Context(), art)
	if errors.Is(err, errChecksumUnavailable) {
		// The upstream is known, only its checksum file could not be kept
		// on a nearly full disk: the file is served from it, proxied while
		// the disk is full, as the artifact is (§12).
		err = nil
	}
	switch {
	case err != nil:
		h.resolveError(w, r, err, up.Name, start)
	case up == nil || len(h.notAbsent([]*config.Upstream{up}, l.path)) == 0:
		h.fail(w, r, http.StatusNotFound, cache.NotFound, "not found upstream", start)
	default:
		serve(up)
	}
}

// notAbsent is the candidates that did not answer 404 for the path within
// their not_found_ttl (absent.go), in order.
func (h *repoHandler) notAbsent(cands []*config.Upstream, p string) []*config.Upstream {
	var out []*config.Upstream
	for _, up := range cands {
		if !h.f.absent.fresh(absentKey{h.repo.Name, up.Name, p}, time.Duration(up.NotFoundTTL), h.f.now()) {
			out = append(out, up)
		}
	}
	return out
}

// noteAbsent remembers that an upstream answered 404 for a path.
func (h *repoHandler) noteAbsent(up *config.Upstream, p string) {
	h.f.absent.put(absentKey{h.repo.Name, up.Name, p}, h.f.now())
}

// noteOutcome remembers the 404 of an answer the engine gave from an
// upstream's own 404.
func (h *repoHandler) noteOutcome(up *config.Upstream, p string, out cache.Outcome) {
	if out.Status == http.StatusNotFound && out.Result == cache.NotFound && out.Upstream == up.Name {
		h.noteAbsent(up, p)
	}
}

// fileRequest describes an immutable file of an upstream. url, when set,
// is what Resolve returns, with no hash: a checksum file, or an artifact
// fetched to learn whether the upstream has it; otherwise the caller sets
// Resolve.
func (h *repoHandler) fileRequest(up *config.Upstream, key, pkg, ctype, url string) cache.FileRequest {
	q := cache.FileRequest{
		Repo: h.repo, Upstream: up, Key: key, Kind: store.KindFile,
		Package: h.pinName(up, pkg, key), ContentType: ctype,
	}
	q.Resolve = func(context.Context) (string, string, error) {
		if url == "" {
			return up.URL + escapePath(key), "", nil
		}
		return url, "", nil
	}
	return q
}

// pinName is the name the engine's pin check matches for a file of an
// upstream (cache.Candidate), which is also what the sidecar records for
// the index. Pins match the path (§5.3), and the format chose the upstream
// among the path's candidates: the groupId:artifactId is given when the
// upstream is a candidate for it too, as every upstream without names is,
// and the path otherwise, which the upstream's names match. A path-pinned
// upstream's files are then listed under their path (apk's rule).
func (h *repoHandler) pinName(up *config.Upstream, pkg, path string) string {
	if pkg != "" && cache.Candidate(h.repo, up.Name, pkg) != nil {
		return pkg
	}
	return path
}

// held reports whether the store holds an object under an upstream, without
// fetching anything or recording an access stamp: the serve that follows
// records the hit's one stamp.
func (h *repoHandler) held(ctx context.Context, up *config.Upstream, key string) bool {
	return h.f.deps.Engine.Held(ctx, store.ID{Repo: h.repo.Name, Upstream: up.Name, Key: key})
}

// resolveError answers a file whose checksum, or whose presence, could not
// be learned from an upstream.
func (h *repoHandler) resolveError(w http.ResponseWriter, r *http.Request, err error, up string, start time.Time) {
	switch {
	case r.Context().Err() != nil:
		h.record(r, cache.Outcome{Status: 499, Upstream: up}, start)
	case errors.Is(err, cache.ErrNotFound):
		h.record(r, cache.Fail(w, http.StatusNotFound, cache.NotFound, up, "not found upstream"), start)
	case errors.Is(err, cache.ErrDenied):
		h.record(r, cache.Fail(w, http.StatusForbidden, cache.Refused, up, "blocked by the deny list"), start)
	case errors.Is(err, cache.ErrClosed):
		h.record(r, cache.Fail(w, http.StatusServiceUnavailable, cache.Failed, up, "shutting down"), start)
	default:
		h.f.deps.Logger.Warn("maven: file not located", "repo", h.repo.Name, "upstream", up, "path", r.URL.Path, "err", err)
		h.record(r, cache.Fail(w, http.StatusBadGateway, cache.Failed, up, "the file could not be located upstream"), start)
	}
}

// lookupError answers a metadata lookup that found nothing to serve.
func (h *repoHandler) lookupError(w http.ResponseWriter, r *http.Request, err error, up string, start time.Time) {
	switch {
	case r.Context().Err() != nil:
		h.record(r, cache.Outcome{Status: 499, Upstream: up}, start)
	case errors.Is(err, cache.ErrNotFound):
		h.record(r, cache.Fail(w, http.StatusNotFound, cache.NotFound, up, "not found"), start)
	case errors.Is(err, cache.ErrDenied):
		h.record(r, cache.Fail(w, http.StatusForbidden, cache.Refused, up, "blocked by the deny list"), start)
	case errors.Is(err, cache.ErrClosed):
		h.record(r, cache.Fail(w, http.StatusServiceUnavailable, cache.Failed, up, "shutting down"), start)
	default:
		h.record(r, cache.Fail(w, http.StatusBadGateway, cache.Failed, up, "the upstream failed and nothing is held"), start)
	}
}

func (h *repoHandler) fail(w http.ResponseWriter, r *http.Request, status int, res cache.Result, msg string, start time.Time) {
	h.record(r, cache.Fail(w, status, res, "", msg), start)
}

func (h *repoHandler) record(r *http.Request, out cache.Outcome, start time.Time) {
	h.f.deps.Engine.Record(r, h.repo.Name, out, time.Since(start))
}

// ageWriter sets the Cache-Control of a metadata answer that carries it (a
// 200, a 206 or a 304) and of no error: a 502 must not be kept by a cache
// in front of the mirror (apk's indexWriter). It keeps the engine's
// sendfile path.
type ageWriter struct {
	http.ResponseWriter
	maxAge  time.Duration
	written bool
}

func (w *ageWriter) WriteHeader(status int) {
	if !w.written {
		w.written = true
		switch status {
		case http.StatusOK, http.StatusPartialContent, http.StatusNotModified:
			w.Header().Set("Cache-Control", cacheControl(w.maxAge))
		}
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *ageWriter) Write(p []byte) (int, error) {
	if !w.written {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(p)
}

// ReadFrom hands the reader to the underlying writer, so that a file from
// the store still goes out through sendfile.
func (w *ageWriter) ReadFrom(src io.Reader) (int64, error) {
	if !w.written {
		w.WriteHeader(http.StatusOK)
	}
	if rf, ok := w.ResponseWriter.(io.ReaderFrom); ok {
		return rf.ReadFrom(src)
	}
	return io.Copy(w.ResponseWriter, src)
}

func (w *ageWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap lets http.ResponseController reach the connection.
func (w *ageWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
