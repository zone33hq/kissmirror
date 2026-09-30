// Package apt is the apt repository format (apt spec): a pull-through cache
// of Debian and Ubuntu archives and of the third-party repositories laid out
// like them. InRelease is the anchor: it is revalidated, and every index
// file is served as the immutable object the hash in the held InRelease
// names, so that a client never sees an index that disagrees with the
// InRelease it was served. Package files are verified against the hash of
// an index that is itself verified against InRelease.
package apt

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/format"
	"github.com/jonhicks/kissmirror/internal/guides"
	"github.com/jonhicks/kissmirror/internal/store"
)

// Format is the apt repository format (format.Format).
type Format struct {
	deps     format.Deps
	now      func() time.Time
	events   *onceEvents
	suites   *registry
	lookups  *lookups
	unlisted *unlisted
}

// New builds the format. The size of the lookup LRU is apt.index_cache
// (§5.2), or its default when the format is built without a configuration
// (client-config).
func New(d format.Deps) *Format {
	now := d.Now
	if now == nil {
		now = time.Now
	}
	if d.Logger == nil {
		d.Logger = slog.New(slog.DiscardHandler)
	}
	size := config.DefaultAPTIndexCache
	if d.Config != nil && d.Config.APT.IndexCache > 0 {
		size = d.Config.APT.IndexCache
	}
	return &Format{
		deps: d, now: now, events: newOnceEvents(d.Events, now),
		suites: newRegistry(), lookups: newLookups(int64(size)), unlisted: newUnlisted(),
	}
}

// Name is the format's name in the configuration.
func (f *Format) Name() string { return config.FormatAPT }

// PackageName is the package a key belongs to, for the index (§7).
func (f *Format) PackageName(key string) string { return packageName(key) }

// Guides are the apt integration guides of §9.1.
func (f *Format) Guides() []guides.Template { return Templates() }

// Handler serves one apt repo. The request's path has the repo prefix
// stripped, so it starts with "/".
func (f *Format) Handler(repo *config.Repo) http.Handler {
	return &repoHandler{f: f, repo: repo}
}

type repoHandler struct {
	f    *Format
	repo *config.Repo
}

func (h *repoHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		// Read-only (§2): a write is refused before anything is looked up. A
		// refused method has no result (step-1 spec §6.8).
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed: this repository is a read-only mirror", http.StatusMethodNotAllowed)
		h.record(r, cache.Outcome{Status: http.StatusMethodNotAllowed}, start)
		return
	}
	// The key is the decoded path, and every upstream URL is built from it,
	// never from the request's spelling (§4, raw's rule). A path that cannot
	// be a key answers 400 before any upstream is asked; the one trailing
	// slash of a listing is not part of the key, and the repo root is the
	// only empty path.
	p := withoutDotSegments(strings.TrimPrefix(r.URL.Path, "/"))
	if key := strings.TrimSuffix(p, "/"); key != "" || p != "" {
		if err := store.ValidateKey(key); err != nil {
			h.record(r, cache.Fail(w, http.StatusBadRequest, cache.Result(""), "", "that path cannot name an object here"), start)
			return
		}
	}
	l := classify(p)
	switch l.class {
	case classListing:
		h.f.deps.Engine.ServePassthrough(w, r, h.otherRequest(l))
	case classRelease:
		h.serveRelease(w, r, l, start)
	case classIndex:
		h.serveIndex(w, r, l, start)
	case classPackage:
		h.servePackage(w, r, l, start)
	default:
		h.f.deps.Engine.ServeRevalidated(w, r, h.otherRequest(l))
	}
}

// withoutDotSegments drops the "." segments of a path: apt asks for a
// flat repository's files as its directory's URL and the index's Filename,
// "./<file>", and for its release files under "<dir>/./" when the sources
// line's suite is "./" (AI spec §4.1). A "." names the directory it is in,
// so the path without it is the same file, and one key. ".." is left for
// store.ValidateKey to refuse.
func withoutDotSegments(p string) string {
	if !strings.Contains("/"+p+"/", "/./") {
		return p
	}
	segs := strings.Split(p, "/")
	out := segs[:0]
	for i, s := range segs {
		// A final "." is the directory itself: its trailing slash stays.
		if s == "." {
			if i == len(segs)-1 {
				out = append(out, "")
			}
			continue
		}
		out = append(out, s)
	}
	return strings.Join(out, "/")
}

// otherRequest describes a revalidated object that is served as it is
// stored: an other-class file, a listing, and an index file of a suite or a
// flat repository whose release file gives neither SHA256 nor SHA512 (§4.3,
// §4.5). Pins and the deny list match
// the path, as raw.
func (h *repoHandler) otherRequest(l location) cache.LookupRequest {
	return cache.LookupRequest{
		Repo: h.repo, Name: l.path, Key: l.path, Kind: store.KindRaw,
		URL:         func(up *config.Upstream) string { return up.URL + escapePath(l.path) },
		ContentType: contentType(l),
	}
}

// releaseRequest describes a release file: a page, revalidated every ttl,
// served stale while the upstream is down (§4.2).
func (h *repoHandler) releaseRequest(p string) cache.LookupRequest {
	l := classify(p)
	return cache.LookupRequest{
		Repo: h.repo, Name: p, Key: p, Kind: store.KindPage,
		URL:         func(up *config.Upstream) string { return up.URL + escapePath(p) },
		ContentType: contentType(l),
	}
}

// serveRelease answers InRelease, Release and Release.gpg (§4.2). The first
// two are read as they go out: each one served becomes the table its suite's
// index files are resolved through, and the source of the suite's
// candidates for package lookups (brief §A.4). Release.gpg is served as it
// is stored.
func (h *repoHandler) serveRelease(w http.ResponseWriter, r *http.Request, l location, start time.Time) {
	if l.rel == releaseGPG {
		q := h.releaseRequest(l.path)
		h.f.deps.Engine.ServeRevalidated(w, r, q)
		return
	}
	// Two rounds at most: a copy replaced between the lookup that described
	// it and the read of its bytes is looked up once more.
	for round := 0; round < 2; round++ {
		pg, err := h.f.deps.Engine.Page(r.Context(), h.releaseRequest(l.path), nil)
		if err != nil {
			h.pageError(w, r, err, start)
			return
		}
		body, err := pg.Body()
		switch {
		case errors.Is(err, cache.ErrReplaced) || errors.Is(err, store.ErrNotFound):
			continue
		case err != nil:
			h.f.deps.Logger.Error("apt: release file not read", "repo", h.repo.Name, "path", l.path, "err", err)
			h.failUp(w, r, http.StatusBadGateway, cache.Failed, pg.Upstream.Name, "the release file could not be read", start)
			return
		}
		hs := h.note(l, pg, body)
		h.checkValidUntil(hs)
		h.record(r, h.send(w, r, body, pg), start)
		return
	}
	h.fail(w, r, http.StatusBadGateway, cache.Failed, "the release file kept changing while it was read", start)
}

// note records a release file in the registry and raises the events of a
// suite whose index files lose the consistency rule (§4.2, §4.3): once per
// repo and suite per start.
func (h *repoHandler) note(l location, pg *cache.Page, body []byte) *heldSuite {
	parse := parseRelease
	if l.rel == inRelease {
		parse = parseInRelease
	}
	k := suiteKey{repo: h.repo.Name, upstream: pg.Upstream.Name, root: l.root, suite: l.suite}
	hs := h.f.suites.note(k, pg.Meta.SHA256, func() (*releaseFile, error) { return parse(body) })
	suite := suiteName(l.root, l.suite)
	switch {
	case hs.release == nil:
		h.f.events.add("unparsed\x00"+h.repo.Name+"\x00"+suite, "warn", h.repo.Name, pg.Upstream.Name,
			"the %s of %s does not parse (%v): its index files are served as they come, without the consistency rule", l.rel, suite, hs.err)
	case hs.table == nil:
		h.f.events.add("nosha256\x00"+h.repo.Name+"\x00"+suite, "warn", h.repo.Name, pg.Upstream.Name,
			"the %s of %s has neither a SHA256 nor a SHA512 section: its index files are served as they come, without the consistency rule", l.rel, suite)
	}
	return hs
}

// validUntilWarning is how close to its Valid-Until a suite's release file
// is when a warning is raised (§4.6).
const validUntilWarning = 24 * time.Hour

// checkValidUntil raises the warning of §4.6, once per suite per day: apt
// refuses a release file past its Valid-Until whatever the mirror does, so
// a mirror cut off from its upstream keeps a suite usable until then only.
func (h *repoHandler) checkValidUntil(hs *heldSuite) {
	if hs.release == nil || hs.release.ValidUntil.IsZero() {
		return
	}
	now := h.f.now()
	until := hs.release.ValidUntil
	if until.Sub(now) >= validUntilWarning {
		return
	}
	suite := suiteName(hs.key.root, hs.key.suite)
	verb := "expires"
	if !until.After(now) {
		verb = "expired"
	}
	h.f.events.add("validuntil\x00"+h.repo.Name+"\x00"+suite+"\x00"+now.UTC().Format(time.DateOnly), "warn", h.repo.Name, hs.key.upstream,
		"the release file of %s %s at %s (Valid-Until): apt refuses it after that, whatever the mirror holds", suite, verb, until.Format(time.RFC1123))
}

// maxReleaseAge caps the max-age of a release file for a forever ttl.
const maxReleaseAge = time.Hour

// send writes a release file from its bytes: the upstream's content type and
// Last-Modified, the sha256 as ETag, and a max-age capped at the ttl (§4.2).
// http.ServeContent answers the conditional requests, the ranges and HEAD.
func (h *repoHandler) send(w http.ResponseWriter, r *http.Request, body []byte, pg *cache.Page) cache.Outcome {
	hd := w.Header()
	hd.Set("Content-Type", pg.Meta.ContentType)
	hd.Set("ETag", `"`+pg.Meta.SHA256+`"`)
	age := maxReleaseAge
	if ttl := pg.Upstream.TTL; !ttl.Forever && ttl.D < age {
		age = max(ttl.D, 0)
	}
	hd.Set("Cache-Control", "max-age="+strconv.FormatInt(int64(age/time.Second), 10))
	hd.Set(cache.CacheHeader, string(pg.Result))
	var modified time.Time
	if t, err := http.ParseTime(pg.Meta.LastModified); err == nil {
		modified = t
	}
	cw := &countingWriter{ResponseWriter: w, status: http.StatusOK}
	http.ServeContent(cw, r, "", modified, bytes.NewReader(body))
	return cache.Outcome{Result: pg.Result, Status: cw.status, Upstream: pg.Upstream.Name, Bytes: cw.n}
}

// countingWriter counts what a response sent, for the outcome.
type countingWriter struct {
	http.ResponseWriter
	status int
	n      int64
}

func (c *countingWriter) WriteHeader(status int) {
	c.status = status
	c.ResponseWriter.WriteHeader(status)
}

func (c *countingWriter) Write(b []byte) (int, error) {
	n, err := c.ResponseWriter.Write(b)
	c.n += int64(n)
	return n, err
}

// serveIndex answers an index file (§4.3): the suite's release file gives
// its sha256, and the file is served as the immutable object of that hash,
// so that a plain path and its by-hash name are one stored object and a
// client gets exactly the bytes its InRelease named. A name the table does
// not list answers 404, except a package name, which the package path
// answers, and a name with no "." — a directory asked without its slash —
// which is a listing (§15 row 4.1).
func (h *repoHandler) serveIndex(w http.ResponseWriter, r *http.Request, l location, start time.Time) {
	// A package name here is matched by its package too, whichever branch
	// serves it: the package path, or serveUntabled, which stores it.
	names := []string{l.path}
	if pkg := packageName(l.path); pkg != "" {
		names = append(names, pkg)
	}
	if cache.Denied(h.repo, names...) {
		h.fail(w, r, http.StatusForbidden, cache.Refused, "blocked by the deny list", start)
		return
	}
	hs, err := h.heldRelease(r.Context(), l)
	switch {
	case errors.Is(err, cache.ErrNotFound):
		// No release file at all: what is under dists/ is served as it
		// comes, like any other file.
		h.serveUntabled(w, r, l)
		return
	case err != nil:
		h.pageError(w, r, err, start)
		return
	}
	up := h.upstream(hs.key.upstream)
	if hs.table == nil || up == nil {
		h.serveUntabled(w, r, l)
		return
	}
	ct := contentType(l)
	var dir, algo, want, url string
	if d, a, hx, ok := byHash(l.rel); ok {
		// A by-hash name is taken as it is (§4.3 step 2): it names bytes of
		// this generation or of one before, which the upstream keeps and the
		// client asked for by their hash. A sha512 name is the file of that
		// sha512 in the release file of this generation or the one before,
		// kept under its sha256 when the table is SHA256. The name says
		// nothing of what the file is: it is labelled by the path the table
		// gives its hash.
		var named string
		algo, want, named = h.f.suites.byHashName(hs.key, a, hx)
		dir, url = d, up.URL+escapePath(l.path)
		if named != "" {
			ct = compressionType(named)
		}
	} else if fh, ok := hs.table[l.rel]; ok {
		// A plain path is resolved through the newest table only: the one
		// the client asking was most likely served.
		dir, algo, want = dirOf(l.rel), hs.algo, fh.Hex
		url = indexURL(up, hs, dir, l.rel, want)
	} else if isPackageFile(lastSegment(l.path)) {
		// A package name the table does not list: a flat repository keeping
		// its .deb files under dists/<suite>/ outside pool/. The package
		// path finds it in a held index, or proxies it.
		h.servePackage(w, r, l, start)
		return
	} else if !strings.Contains(lastSegment(l.path), ".") {
		// A directory of the suite asked without its slash (main,
		// main/binary-amd64): a listing, passed through and never stored, as
		// serveUntabled answers it (§15 row 4.1).
		h.f.deps.Engine.ServePassthrough(w, r, h.otherRequest(l))
		return
	}
	if want == "" {
		// Not in this suite: apt takes a 404 for an optional file that is
		// not published, and moves on.
		h.failUp(w, r, http.StatusNotFound, cache.NotFound, up.Name, "not listed in the suite's release file", start)
		return
	}
	out := h.f.deps.Engine.ServeFile(w, r, cache.FileRequest{
		Repo: h.repo, Upstream: up, Key: indexKey(l.root, l.suite, dir, algo, want), Kind: store.KindFile,
		ContentType: ct,
		Resolve: func(context.Context) (string, string, error) {
			return url, tableHash(algo, want), nil
		},
	})
	if out.Status == http.StatusOK {
		h.f.suites.markServed(h.repo.Name, want)
	}
}

// serveUntabled answers a path under dists/<suite>/, or an index path of a
// flat repository's directory, with no table to resolve it through: no
// release file at all, one that does not parse, or one with neither a
// SHA256 nor a SHA512 section (§4.3): as it comes, like an other-class
// file. Nor is there a table to tell a file from a directory (main,
// main/binary-amd64 asked without the slash): a name with no "." is passed
// through, as classify does outside dists/, so that no listing is stored at
// the parent key of the suite's files (§15 row 4.1). Only the uncompressed
// Packages, Sources and Release of such a suite go uncached.
func (h *repoHandler) serveUntabled(w http.ResponseWriter, r *http.Request, l location) {
	if !strings.Contains(lastSegment(l.path), ".") {
		h.f.deps.Engine.ServePassthrough(w, r, h.otherRequest(l))
		return
	}
	h.f.deps.Engine.ServeRevalidated(w, r, h.otherRequest(l))
}

// heldRelease returns the release file an index path is resolved through:
// the one the format served or read last for the suite, which is what the
// client asking for the index was most likely served. When none is known
// (after a start), the suite's InRelease is looked up through the engine,
// revalidated if stale and held while the upstream is down, and Release when
// the upstream publishes no InRelease.
//
// Only a release file that is not found moves on to the next name. One
// replaced under both reads of its two rounds is there, and changing: it is
// an upstream failure, as serveRelease answers it, not a reason to take the
// Release — which an upstream may not publish, and the index would then be
// served as if the suite had no release file at all, outside the
// consistency rule (§4.3).
func (h *repoHandler) heldRelease(ctx context.Context, l location) (*heldSuite, error) {
	if hs := h.f.suites.latest(h.repo.Name, l.root, l.suite); hs != nil {
		return hs, nil
	}
	for _, name := range []string{inRelease, release} {
		rl := classify(suiteDir(l.root, l.suite) + name)
		hs, err := h.readRelease(ctx, rl)
		if errors.Is(err, cache.ErrNotFound) {
			continue
		}
		return hs, err
	}
	return nil, cache.ErrNotFound
}

// readRelease looks a release file up through the engine and notes it: in
// two rounds at most, as serveRelease does, a copy replaced between the
// lookup and the read of its bytes being looked up once more. It returns
// cache.ErrNotFound only when the upstream has no such file.
func (h *repoHandler) readRelease(ctx context.Context, rl location) (*heldSuite, error) {
	for round := 0; round < 2; round++ {
		pg, err := h.f.deps.Engine.Page(ctx, h.releaseRequest(rl.path), nil)
		if err != nil {
			return nil, err
		}
		body, err := pg.Body()
		switch {
		case errors.Is(err, cache.ErrReplaced) || errors.Is(err, store.ErrNotFound):
			continue
		case err != nil:
			return nil, cache.ErrUpstream
		}
		return h.note(rl, pg, body), nil
	}
	return nil, cache.ErrUpstream
}

// servePackage answers a package file (§4.4). A file held under one of the
// repo's upstreams is served from the store with no index read. On a miss
// the indexes the clients use (readable) say which upstream lists it and
// with which sha256; a file none of them lists is proxied from the first
// upstream, not stored, and remembered as unlisted until the repo's epoch
// moves (registry).
func (h *repoHandler) servePackage(w http.ResponseWriter, r *http.Request, l location, start time.Time) {
	pkg := packageName(l.path)
	if cache.Denied(h.repo, pkg, lastSegment(l.path)) {
		h.fail(w, r, http.StatusForbidden, cache.Refused, "blocked by the deny list", start)
		return
	}
	for _, up := range h.repo.Upstreams {
		if h.held(r.Context(), up, l.path) {
			h.serveFile(w, r, l, pkg, up, func(ctx context.Context) (string, string, error) {
				// The copy went between the look and the serve: the lookup
				// decides, for this upstream only.
				if m, ok, _ := h.lookup(ctx, l); ok && m.up == up {
					return m.url, engineHash(m.hex), nil
				}
				return "", "", cache.ErrNotFound
			})
			return
		}
	}
	// A file found unlisted in this epoch is not looked up again (§4.4 step
	// 4): the indexes that could list it are the ones already read.
	key, epoch := h.repo.Name+"\x00"+l.path, h.f.suites.epoch(h.repo.Name)
	if !h.f.unlisted.has(key, epoch) {
		m, ok, complete := h.lookup(r.Context(), l)
		if ok {
			h.serveFile(w, r, l, pkg, m.up, func(context.Context) (string, string, error) {
				return m.url, engineHash(m.hex), nil
			})
			return
		}
		if complete {
			h.f.unlisted.add(key, epoch)
		}
	}
	// No match (§4.4 step 4): a client whose lists did not come through the
	// mirror, an index gone from the store and the upstream, an index no
	// client was served, or a start since the last apt-get update. apt
	// verifies the file against its own lists. One event per repo per start,
	// naming the first such file: such a client asks for many, the event ring
	// is small, and one line says what to do about all of them. Each file is
	// in the request log as a passthrough.
	h.f.events.add("unlisted\x00"+h.repo.Name, "info", h.repo.Name, "",
		"%s is listed in no index the mirror holds: proxied, not cached; so is every other such file of this repo, each in the request log (run apt-get update through the mirror)", l.path)
	q := h.otherRequest(l)
	q.Kind, q.Package = store.KindFile, pkg
	h.f.deps.Engine.ServePassthrough(w, r, q)
}

// serveFile serves a package file through the engine, which answers and
// counts the request, the deny list included.
func (h *repoHandler) serveFile(w http.ResponseWriter, r *http.Request, l location, pkg string, up *config.Upstream, resolve func(context.Context) (string, string, error)) {
	h.f.deps.Engine.ServeFile(w, r, cache.FileRequest{
		Repo: h.repo, Upstream: up, Key: l.path, Kind: store.KindFile, Package: pkg,
		ContentType: contentType(l), Resolve: resolve,
	})
}

// held reports whether the store holds a package file under an upstream,
// without reading an index, fetching anything or recording an access stamp:
// the serve that follows records the hit's one stamp.
func (h *repoHandler) held(ctx context.Context, up *config.Upstream, key string) bool {
	return h.f.deps.Engine.Held(ctx, store.ID{Repo: h.repo.Name, Upstream: up.Name, Key: key})
}

// upstream returns the repo's upstream of that name, or nil.
func (h *repoHandler) upstream(name string) *config.Upstream {
	for _, up := range h.repo.Upstreams {
		if up.Name == name {
			return up
		}
	}
	return nil
}

// pageError maps the errors of a release lookup to answers.
func (h *repoHandler) pageError(w http.ResponseWriter, r *http.Request, err error, start time.Time) {
	switch {
	case errors.Is(err, context.Canceled) || r.Context().Err() != nil:
		// The client left before it was answered: nothing is sent, and the
		// request has no result (step-1 spec §6.8).
		h.record(r, cache.Outcome{Status: 499}, start)
	case errors.Is(err, cache.ErrDenied):
		h.fail(w, r, http.StatusForbidden, cache.Refused, "blocked by the deny list", start)
	case errors.Is(err, cache.ErrNotFound):
		h.fail(w, r, http.StatusNotFound, cache.NotFound, "not found upstream", start)
	case errors.Is(err, cache.ErrClosed):
		h.fail(w, r, http.StatusServiceUnavailable, cache.Failed, "shutting down", start)
	default:
		h.fail(w, r, http.StatusBadGateway, cache.Failed, "the upstream failed and nothing is held", start)
	}
}

func (h *repoHandler) fail(w http.ResponseWriter, r *http.Request, status int, res cache.Result, msg string, start time.Time) {
	h.failUp(w, r, status, res, "", msg, start)
}

func (h *repoHandler) failUp(w http.ResponseWriter, r *http.Request, status int, res cache.Result, upstream, msg string, start time.Time) {
	h.record(r, cache.Fail(w, status, res, upstream, msg), start)
}

func (h *repoHandler) record(r *http.Request, out cache.Outcome, start time.Time) {
	h.f.deps.Engine.Record(r, h.repo.Name, out, time.Since(start))
}
