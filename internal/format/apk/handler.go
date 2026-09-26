package apk

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/store"
)

// class is what the format does with a path (apk spec §4.1).
type class int

const (
	// classListing is a path that ends in "/", the repo root among them,
	// or that names a directory without it (dirName): proxied, never
	// cached.
	classListing class = iota
	// classIndex is <dir>/APKINDEX.tar.gz: a revalidated object, each
	// generation served noted for the package lookups (§4.2).
	classIndex
	// classPackage is <dir>/<file>.apk: an immutable file verified through a
	// held index of the same <dir> (§4.4).
	classPackage
	// classOther is anything else: a signing key, releases/, MIRRORS.txt,
	// last-updated (a revalidated object, as raw per §4.6).
	classOther
)

func (c class) String() string {
	switch c {
	case classListing:
		return "listing"
	case classIndex:
		return "index"
	case classPackage:
		return "package"
	}
	return "other"
}

// indexName is the file name of a repository's index.
const indexName = "APKINDEX.tar.gz"

// location is a path of the repo split the way the classes need it. Every
// field is a decoded path: the upstream URL is built from them, never from
// the request's spelling (spec §4, raw's rule).
type location struct {
	path  string // the whole path below the repo prefix, without the leading "/"
	class class
	// dir is everything before the last segment, without the "/" between
	// them, "" for a file at the root: Alpine's v3.24/main/x86_64, Wolfi's
	// x86_64. name is the last segment.
	dir, name string
}

// classify sorts a path into its class, in the order of §4.1: listing,
// index, package, other. Alpine's <branch>/<section>/<arch>/ and Wolfi's
// <arch>/ are sorted by the same rules: the class is the file name's, under
// any prefix.
//
// A listing is not only a path that ends in "/": a path whose last segment
// names a directory (dirName) is one too, as apt's rule has it (apt spec
// §4.1). dl-cdn.alpinelinux.org answers <branch> and <branch>/<section>
// asked without the slash with a redirect to the listing, which stored
// would sit at a key that is the parent of every key below it, and the
// store could then hold none of them: one request for /alpine/v3.24 would
// leave the whole branch proxied and uncached. The rule costs the files
// named without an extension beside the repositories, Alpine's
// last-updated among them, which are proxied and not kept.
func classify(p string) location {
	l := location{path: p}
	if p == "" || strings.HasSuffix(p, "/") {
		l.class = classListing
		return l
	}
	l.name = p
	if i := strings.LastIndexByte(p, '/'); i >= 0 {
		l.dir, l.name = p[:i], p[i+1:]
	}
	switch {
	case l.name == indexName:
		l.class = classIndex
	case strings.HasSuffix(l.name, ".apk"):
		l.class = classPackage
	case dirName(l.name):
		l.class = classListing
	default:
		l.class = classOther
	}
	return l
}

// dirName reports whether a last segment names a directory rather than a
// file: it has no ".", or what follows its last "." is digits alone, a
// version rather than an extension. That covers the directories of both
// layouts (edge, latest-stable, main, x86_64 and the branches v3.24) and
// the releases' netboot-3.24.0; every file the upstreams keep beside their
// repositories has an extension (.rsa.pub, .yaml, .txt, .tar.gz, .iso,
// .sha256), last-updated aside.
func dirName(name string) bool {
	i := strings.LastIndexByte(name, '.')
	if i < 0 {
		return true
	}
	ext := name[i+1:]
	return ext != "" && strings.Trim(ext, "0123456789") == ""
}

// indexPath is the path of the index of a directory.
func indexPath(dir string) string {
	if dir == "" {
		return indexName
	}
	return dir + "/" + indexName
}

// escapePath is the escaped form of a decoded path: "/" stays a separator,
// and a space, a '#' or a '?' in a name is escaped, so that the upstream is
// asked for the one object the key names (raw's rule, spec §4).
func escapePath(p string) string { return (&url.URL{Path: p}).EscapedPath() }

// Content types, used when the upstream sends none.
const (
	gzipType    = "application/gzip"
	octetStream = "application/octet-stream"
)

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
		h.f.deps.Engine.ServePassthrough(w, r, h.otherRequest(l))
	case classIndex:
		h.serveIndex(w, r, l, start)
	case classPackage:
		h.servePackage(w, r, l, start)
	default:
		if cache.Denied(h.repo, l.name) {
			h.fail(w, r, http.StatusForbidden, cache.Refused, "blocked by the deny list", start)
			return
		}
		h.f.deps.Engine.ServeRevalidated(w, r, h.otherRequest(l))
	}
}

// otherRequest describes a revalidated object that is served as it is
// stored: an other-class file, and a listing. Pins match the path, as
// raw's do (§5.3), and so does the engine's deny check; the format checks
// the deny list against the file name before (§5.3: "the file name for
// every other path").
func (h *repoHandler) otherRequest(l location) cache.LookupRequest {
	return cache.LookupRequest{
		Repo: h.repo, Name: l.path, Key: l.path, Kind: store.KindRaw,
		URL: func(up *config.Upstream) string { return up.URL + escapePath(l.path) },
	}
}

// serveIndex answers an APKINDEX.tar.gz (§4.2): a page, revalidated every
// ttl, served stale while the upstream is down, from the store with
// sendfile. Once served, the generation the store holds is noted for the
// package lookups of its directory.
//
// The directory is marked served under each upstream that may answer for it
// before the serve, not after: the engine may write the last bytes of a fill
// straight to the socket, so the client can hold the whole index, and ask
// for its packages, before ServeRevalidated returns. Their lookups then find
// the directory known, and wait for the index's fill to commit (storedIndex).
// A mark this request made is taken back when the serve failed, or came from
// another upstream, unless a serve from that upstream confirmed it meanwhile
// (registry.unmark).
func (h *repoHandler) serveIndex(w http.ResponseWriter, r *http.Request, l location, start time.Time) {
	if cache.Denied(h.repo, l.name) {
		h.fail(w, r, http.StatusForbidden, cache.Refused, "blocked by the deny list", start)
		return
	}
	q := h.otherRequest(l)
	q.Kind, q.ContentType = store.KindPage, gzipType
	var marked []genKey
	for _, up := range cache.Candidates(h.repo, l.path) {
		if k := (genKey{repo: h.repo.Name, upstream: up.Name, dir: l.dir}); h.f.gens.mark(k) {
			marked = append(marked, k)
		}
	}
	iw := &indexWriter{ResponseWriter: w, maxAge: h.indexMaxAge(l.path)}
	out := h.f.deps.Engine.ServeRevalidated(iw, r, q)
	served := ""
	switch out.Status {
	case http.StatusOK, http.StatusPartialContent, http.StatusNotModified:
		served = out.Upstream
	}
	for _, k := range marked {
		if k.upstream != served {
			h.f.gens.unmark(k)
		}
	}
	if up := h.upstream(served); up != nil {
		h.noteServed(r.Context(), up, l)
	}
}

// noteServed notes an index served for an upstream (§4.2), and the
// generation the store holds now: the sha256 of the stored bytes, read from
// the sidecar without fetching anything. A copy the fill of this very
// request is still committing is waited for by storedIndex (via Settle),
// so noteServed has the committed bytes. An index answered but not stored
// (the store could not take it) leaves the copy before, or none: the lookup
// then finds fewer files and proxies the others.
func (h *repoHandler) noteServed(ctx context.Context, up *config.Upstream, l location) {
	k := genKey{repo: h.repo.Name, upstream: up.Name, dir: l.dir}
	// Marked before the serve (serveIndex), but a lookup that found no copy
	// meanwhile may have dropped it.
	h.f.gens.served(k)
	obj, m, err := h.storedIndex(ctx, up, l.dir)
	if err != nil {
		return
	}
	obj.Close()
	h.f.gens.note(k, m.SHA256)
}

// maxIndexAge caps the max-age of an index for a forever ttl.
const maxIndexAge = time.Hour

// indexMaxAge is the max-age an index goes out with (§4.2): the shortest
// ttl of the upstreams that may answer for it, capped at an hour. The
// upstream's own cache headers do not shorten it: Wolfi answers no-store,
// and the ttl rules.
func (h *repoHandler) indexMaxAge(p string) time.Duration {
	age := maxIndexAge
	for _, up := range cache.Candidates(h.repo, p) {
		if !up.TTL.Forever && up.TTL.D < age {
			age = max(up.TTL.D, 0)
		}
	}
	return age
}

// indexWriter sets the Cache-Control of an index on an answer that carries
// it (a 200, a 206 or a 304) and on no error: a 502 must not be kept by a
// cache in front of the mirror. It keeps the engine's sendfile path.
type indexWriter struct {
	http.ResponseWriter
	maxAge  time.Duration
	written bool
}

func (w *indexWriter) WriteHeader(status int) {
	if !w.written {
		w.written = true
		switch status {
		case http.StatusOK, http.StatusPartialContent, http.StatusNotModified:
			w.Header().Set("Cache-Control", "max-age="+strconv.FormatInt(int64(w.maxAge/time.Second), 10))
		}
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *indexWriter) Write(p []byte) (int, error) {
	if !w.written {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(p)
}

// ReadFrom hands the reader to the underlying writer, so that a file from
// the store still goes out through sendfile.
func (w *indexWriter) ReadFrom(src io.Reader) (int64, error) {
	if !w.written {
		w.WriteHeader(http.StatusOK)
	}
	if rf, ok := w.ResponseWriter.(io.ReaderFrom); ok {
		return rf.ReadFrom(src)
	}
	return io.Copy(w.ResponseWriter, src)
}

func (w *indexWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap lets http.ResponseController reach the connection.
func (w *indexWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// servePackage answers a package file (§4.4). A file held under one of the
// repo's upstreams is served from the store with no index read. On a miss
// the generations of the directory's index the mirror served say which
// upstream lists it, with which size and Q1, and the fill verifies it
// (§4.5); a file none of them lists is proxied from the first upstream, not
// stored (§4.4 step 5).
func (h *repoHandler) servePackage(w http.ResponseWriter, r *http.Request, l location, start time.Time) {
	pkg := h.f.packageName(l)
	if cache.Denied(h.repo, pkg, l.name) {
		h.fail(w, r, http.StatusForbidden, cache.Refused, "blocked by the deny list", start)
		return
	}
	for _, up := range h.repo.Upstreams {
		if h.held(r.Context(), up, l.path) {
			h.serveFile(w, r, l, pkg, up, func(ctx context.Context) (string, cache.Verifier, error) {
				// The copy went between the look and the serve: the lookup
				// decides, for this upstream only, since the fill stores
				// under it. A file the current index lists under another
				// upstream then answers 404 this once, and apk's retry finds
				// it through the lookup path.
				if m, ok := h.lookup(ctx, l); ok && m.up == up {
					return m.url, newVerifier(m.e.size, m.e.sum), nil
				}
				return "", nil, cache.ErrNotFound
			})
			return
		}
	}
	if m, ok := h.lookup(r.Context(), l); ok {
		// The index's P is the package's name, which the cut of the file
		// name gave before (§6): a name it differs from is checked too.
		if m.e.name != pkg && cache.Denied(h.repo, m.e.name) {
			h.fail(w, r, http.StatusForbidden, cache.Refused, "blocked by the deny list", start)
			return
		}
		h.serveFile(w, r, l, m.e.name, m.up, func(context.Context) (string, cache.Verifier, error) {
			return m.url, newVerifier(m.e.size, m.e.sum), nil
		})
		return
	}
	// No match (§4.4 step 5): a client whose index did not come through the
	// mirror, an index gone from the store, a start since the last apk
	// update, or an entry with no usable checksum. apk verifies the file
	// against its own index. One event per repo per start, naming the first
	// such file: a stream of unlisted paths (an image with a baked index, or
	// made-up names) must not flush the events ring, which is 50 entries
	// (internal/metrics/events.go), of everything else an operator wants to
	// see, hash mismatch warnings included.
	h.f.events.add("unlisted\x00"+h.repo.Name, "info", h.repo.Name, "",
		"%s is listed in no index the mirror served: proxied, not cached; so is every other such file of this repo, each in the request log (run apk update through the mirror)", l.path)
	q := h.otherRequest(l)
	q.Kind, q.Package, q.ContentType = store.KindFile, pkg, octetStream
	h.f.deps.Engine.ServePassthrough(w, r, q)
}

// serveFile serves a package file through the engine, which answers and
// counts the request, the deny list included.
func (h *repoHandler) serveFile(w http.ResponseWriter, r *http.Request, l location, pkg string, up *config.Upstream, resolve func(context.Context) (string, cache.Verifier, error)) {
	h.f.deps.Engine.ServeFile(w, r, cache.FileRequest{
		Repo: h.repo, Upstream: up, Key: l.path, Kind: store.KindFile, Package: h.pinName(up, pkg, l.path),
		ContentType: octetStream, ResolveVerifier: resolve,
	})
}

// pinName is the name the engine's pin check matches for a package file of
// an upstream (cache.Candidate). A package file follows the upstream whose
// index listed it (§5.3), and that index was asked for by its path, which
// the names of a pinned upstream match (v3.24/acme/*): the package's P is
// what the check is given when the upstream is a candidate for it, as every
// upstream without names is, and the file's path otherwise, which the same
// names match. The name is also what the store's sidecar records, so a
// package of a path-pinned upstream is listed under its path.
func (h *repoHandler) pinName(up *config.Upstream, pkg, path string) string {
	if cache.Candidate(h.repo, up.Name, pkg) != nil {
		return pkg
	}
	return path
}

// held reports whether the store holds an object under an upstream, without
// reading an index, fetching anything or recording an access stamp: the
// serve that follows records the hit's one stamp.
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

func (h *repoHandler) fail(w http.ResponseWriter, r *http.Request, status int, res cache.Result, msg string, start time.Time) {
	h.record(r, cache.Fail(w, status, res, "", msg), start)
}

func (h *repoHandler) record(r *http.Request, out cache.Outcome, start time.Time) {
	h.f.deps.Engine.Record(r, h.repo.Name, out, time.Since(start))
}
