package rpm

import (
	"context"
	"encoding/hex"
	"fmt"
	"hash"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/zone33hq/kissmirror/internal/cache"
	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/store"
)

// class is what the format does with a path (rpm spec §4.1).
type class int

const (
	// classListing is a path that ends in "/", the repo root among them,
	// or whose last segment names a directory (dirName): proxied, never
	// stored.
	classListing class = iota
	// classAnchor is <root>repodata/repomd.xml and its signature files: a
	// revalidated object; each repomd.xml served is noted for the lookups
	// (§4.2).
	classAnchor
	// classIndex is any other file under <root>repodata/: an immutable file
	// resolved through a served repomd.xml (§4.3).
	classIndex
	// classPackage is a file whose name ends in .rpm: an immutable file
	// verified through a served primary index (§4.4).
	classPackage
	// classOther is anything else: a signing key, a .repo file, Amazon's
	// mirror.list, .treeinfo (a revalidated object, as raw, §4.5).
	classOther
)

func (c class) String() string {
	switch c {
	case classListing:
		return "listing"
	case classAnchor:
		return "anchor"
	case classIndex:
		return "index"
	case classPackage:
		return "package"
	}
	return "other"
}

// The anchor's files, relative to a root (§4.1).
const (
	repomdRel    = "repodata/repomd.xml"
	repomdAscRel = "repodata/repomd.xml.asc"
	repomdKeyRel = "repodata/repomd.xml.key"
	repodataDir  = "repodata/"
)

// location is a path of the repo split the way the classes need it. Every
// field is a decoded path: the upstream URL is built from them, never from
// the request's spelling (spec §4, raw's rule).
type location struct {
	path  string // the whole path below the repo prefix, without the leading "/"
	class class
	// root is everything before the repodata/ segment of an anchor or an
	// index path: "" or a path ending in "/". rel is the rest, from
	// repodata/ on.
	root, rel string
	name      string // the last segment
}

// classify sorts a path into its class, in the order of §4.1: listing,
// anchor, index, package, other. <root> is everything before the last
// repodata/ segment, under any prefix, so every preset's layout is sorted
// by the same rules.
//
// A listing is not only a path that ends in "/": a path whose last segment
// names a directory (dirName) is one too, as apk's rule has it (apk spec
// §4.1, §12). A directory stored as an object would sit at the key that is
// the parent of every key below it, and the store could then hold none of
// them. The signing keys the upstreams keep beside their repositories are
// the exception the spec names as other-class files (§4.1, §4.5): Rocky's
// RPM-GPG-KEY-Rocky-9, PGDG's PGDG-RPM-GPG-KEY-RHEL and Docker's and
// HashiCorp's gpg have no extension, and a CI job with no internet access
// fetches them through the mirror, so they are kept (keyName).
func classify(p string) location {
	l := location{path: p}
	if p == "" || strings.HasSuffix(p, "/") {
		l.class = classListing
		return l
	}
	l.name = lastSegment(p)
	if dirName(l.name) && !keyName(l.name) {
		l.class = classListing
		return l
	}
	if i := strings.LastIndex("/"+p, "/"+repodataDir); i >= 0 {
		l.root, l.rel = p[:i], p[i:]
		switch l.rel {
		case repomdRel, repomdAscRel, repomdKeyRel:
			l.class = classAnchor
		default:
			l.class = classIndex
		}
		return l
	}
	if strings.HasSuffix(l.name, ".rpm") {
		l.class = classPackage
		return l
	}
	l.class = classOther
	return l
}

// dirName reports whether a last segment names a directory rather than a
// file: it has no ".", or what follows its last "." is digits alone, a
// version rather than an extension (apk spec §4.1). That covers the
// directories of every preset's layout: 9.8, BaseOS, x86_64, os, Packages,
// 10-stream, OL9, al2023, the guids and the blobstore's sha256s.
func dirName(name string) bool {
	i := strings.LastIndexByte(name, '.')
	if i < 0 {
		return true
	}
	ext := name[i+1:]
	return ext != "" && strings.Trim(ext, "0123456789") == ""
}

// keyName reports whether a name without an extension is a signing key the
// upstreams publish beside their repositories: RPM-GPG-KEY-*, and the gpg
// of Docker's and HashiCorp's repositories.
func keyName(name string) bool {
	return name == "gpg" || strings.Contains(name, "GPG-KEY")
}

// escapePath is the escaped form of a decoded path: "/" stays a separator,
// and a space, a '#' or a '?' in a name is escaped, so that the upstream is
// asked for the one object the key names (raw's rule, spec §4).
func escapePath(p string) string { return (&url.URL{Path: p}).EscapedPath() }

// Content types, used when the upstream sends none.
const (
	xmlType     = "application/xml"
	rpmType     = "application/x-rpm"
	octetStream = "application/octet-stream"
)

// contentType is what a file is labelled with when the upstream says
// nothing, from its name.
func contentType(name string) string {
	switch {
	case strings.HasSuffix(name, ".rpm"):
		return rpmType
	case strings.HasSuffix(name, ".xml"):
		return xmlType
	case strings.HasSuffix(name, ".gz"):
		return "application/gzip"
	case strings.HasSuffix(name, ".xz"):
		return "application/x-xz"
	case strings.HasSuffix(name, ".zst"):
		return "application/zstd"
	case strings.HasSuffix(name, ".bz2"):
		return "application/x-bzip2"
	case strings.HasSuffix(name, ".asc"):
		return "application/pgp-signature"
	case strings.HasSuffix(name, ".key"):
		return "application/pgp-keys"
	}
	return octetStream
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
	case classAnchor:
		h.serveAnchor(w, r, l, start)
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
		URL:         func(up *config.Upstream) string { return up.URL + escapePath(l.path) },
		ContentType: contentType(l.name),
	}
}

// serveAnchor answers repomd.xml, repomd.xml.asc and repomd.xml.key (§4.2):
// pages, each revalidated every ttl on its own, served stale while the
// upstream is down, from the store with sendfile. Once served, the
// generation of repomd.xml the store holds is noted for the lookups of its
// root.
//
// The root is marked served under each upstream that may answer for it
// before the serve, not after, as apk's index is (apk spec §12): the engine
// may write the last bytes of a fill straight to the socket, so dnf can hold
// the whole repomd.xml, and ask for its primary index and its packages,
// before ServeRevalidated returns. Their lookups then find the root known,
// and wait for the fill to commit (storedRepomd). A mark this request made
// is taken back when the serve failed, or came from another upstream,
// unless a serve from that upstream confirmed it meanwhile.
func (h *repoHandler) serveAnchor(w http.ResponseWriter, r *http.Request, l location, start time.Time) {
	if cache.Denied(h.repo, l.name) {
		h.fail(w, r, http.StatusForbidden, cache.Refused, "blocked by the deny list", start)
		return
	}
	q := h.otherRequest(l)
	q.Kind = store.KindPage
	aw := &anchorWriter{ResponseWriter: w, maxAge: h.anchorMaxAge(l.path)}
	if l.rel != repomdRel {
		h.f.deps.Engine.ServeRevalidated(aw, r, q)
		return
	}
	var marked []genKey
	for _, up := range cache.Candidates(h.repo, l.path) {
		if k := (genKey{repo: h.repo.Name, upstream: up.Name, root: l.root}); h.f.gens.mark(k) {
			marked = append(marked, k)
		}
	}
	out := h.f.deps.Engine.ServeRevalidated(aw, r, q)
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
		h.noteServed(r.Context(), up, l.root)
	}
}

// noteServed notes a repomd.xml served for an upstream (§4.2), and the
// generation the store holds now: the sha256 of the stored bytes, read from
// the sidecar without fetching anything. The fill of this very request may
// still be committing, over the copy before or where there was none: it is
// waited for first (cache.Settle), so that the generation noted is the one
// the client was served. The generation's table is read at once: a
// repomd.xml is small, and an older generation is a lookup source only
// while its table is held, so a client that fetched this one keeps its
// index files resolved after the next push.
func (h *repoHandler) noteServed(ctx context.Context, up *config.Upstream, root string) {
	k := genKey{repo: h.repo.Name, upstream: up.Name, root: root}
	// Marked before the serve (serveAnchor), but a lookup that found no copy
	// meanwhile may have dropped it.
	h.f.gens.served(k)
	if _, err := h.f.deps.Engine.Settle(ctx, store.ID{Repo: h.repo.Name, Upstream: up.Name, Key: repomdPath(root)}); err != nil {
		return
	}
	obj, m, err := h.storedRepomd(ctx, up, root)
	if err != nil {
		return
	}
	obj.Close()
	h.f.gens.note(k, m.SHA256)
	_, _ = h.repomdTable(ctx, up, root, m.SHA256) // a table it cannot read is the next lookup's to report
}

// maxAnchorAge caps the max-age of a repomd.xml for a long ttl.
const maxAnchorAge = time.Hour

// anchorMaxAge is the max-age the anchor's files go out with (§4.2): the
// shortest ttl of the upstreams that may answer for them, capped at an
// hour. The upstream's own cache headers do not lengthen it.
func (h *repoHandler) anchorMaxAge(p string) time.Duration {
	age := maxAnchorAge
	for _, up := range cache.Candidates(h.repo, p) {
		if !up.TTL.Forever && up.TTL.D < age {
			age = max(up.TTL.D, 0)
		}
	}
	return age
}

// anchorWriter sets the Cache-Control of an anchor's file on an answer that
// carries it (a 200, a 206 or a 304) and on no error: a 502 must not be
// kept by a cache in front of the mirror. It keeps the engine's sendfile
// path. It is apk's indexWriter (apk spec §4.2).
type anchorWriter struct {
	http.ResponseWriter
	maxAge  time.Duration
	written bool
}

func (w *anchorWriter) WriteHeader(status int) {
	if !w.written {
		w.written = true
		switch status {
		case http.StatusOK, http.StatusPartialContent, http.StatusNotModified:
			w.Header().Set("Cache-Control", "max-age="+strconv.FormatInt(int64(w.maxAge/time.Second), 10))
		}
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *anchorWriter) Write(p []byte) (int, error) {
	if !w.written {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(p)
}

// ReadFrom hands the reader to the underlying writer, so that a file from
// the store still goes out through sendfile.
func (w *anchorWriter) ReadFrom(src io.Reader) (int64, error) {
	if !w.written {
		w.WriteHeader(http.StatusOK)
	}
	if rf, ok := w.ResponseWriter.(io.ReaderFrom); ok {
		return rf.ReadFrom(src)
	}
	return io.Copy(w.ResponseWriter, src)
}

func (w *anchorWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap lets http.ResponseController reach the connection.
func (w *anchorWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// serveIndex answers an index file (§4.3): the path, relative to its root,
// is looked up in the tables of the root's noted generations of
// repomd.xml, newest first, per upstream in order, and served as the
// immutable file of the checksum the first one that lists it gives. A
// client therefore gets the exact bytes its repomd.xml named. A path no
// noted generation lists is proxied uncached: the client verifies it
// against its own repomd.xml.
//
// A copy held under the path whose sha256 is not the one the table gives
// is another generation's, which an upstream that reuses an index file's
// name leaves (§11): the file is proxied rather than served from it.
func (h *repoHandler) serveIndex(w http.ResponseWriter, r *http.Request, l location, start time.Time) {
	if cache.Denied(h.repo, l.name) {
		h.fail(w, r, http.StatusForbidden, cache.Refused, "blocked by the deny list", start)
		return
	}
	up, e, ok := h.indexEntry(r.Context(), l)
	if !ok {
		q := h.otherRequest(l)
		q.Kind = store.KindFile
		h.f.deps.Engine.ServePassthrough(w, r, q)
		return
	}
	q := cache.FileRequest{
		Repo: h.repo, Upstream: up, Key: l.path, Kind: store.KindFile, Package: l.path,
		ContentType: contentType(l.name),
		Resolve: func(context.Context) (string, string, error) {
			return up.URL + escapePath(l.path), e.sum.String(), nil
		},
	}
	held := h.held(r.Context(), up, l.path)
	if !held && r.Method == http.MethodGet && r.Header.Get("Range") != "" {
		h.fillWhole(r.Context(), q, up, l, e)
	}
	if held {
		held := q
		held.Resolve = func(context.Context) (string, string, error) { return "", "", cache.ErrNotFound }
		if obj, m, err := h.f.deps.Engine.OpenFile(r.Context(), held); err == nil {
			same, err := h.f.holdsSum(obj, m, e.sum)
			obj.Close()
			if err == nil && !same {
				h.f.events.add("reused\x00"+h.repo.Name, "info", h.repo.Name, up.Name,
					"%s is held with other bytes than the repomd.xml the mirror served names (the upstream reuses index file names): proxied, not cached; so is every other such file of this repo", l.path)
				p := h.otherRequest(l)
				p.Kind = store.KindFile
				h.f.deps.Engine.ServePassthrough(w, r, p)
				return
			}
		}
	}
	h.f.deps.Engine.ServeFile(w, r, q)
}

// fillWhole fetches a zchunk index whole in the background. A range of a
// file not held is proxied (step-1 spec §6.6), and dnf reads the zchunk form
// of an index (primary.xml.zck, Fedora's) by ranges only, so none of its
// requests would ever store it: the file is fetched whole, verified, shared
// with any other fill of it, while the range is proxied, and the next
// client's ranges are hits.
//
// A client names the path, not what is fetched, so that a range costs no
// more than the file it names: only a .zck file that a served repomd.xml
// lists with a <size> is fetched so (indexEntry found it), once per repo,
// upstream, path and checksum while the memory of maxWholeFills of them
// holds it (fillSet), and the fill reads at most that size (sizeVerifier).
// A fill that failed is tried again at the first range fetchRetry after.
// Any other range of a file not held is proxied only.
func (h *repoHandler) fillWhole(ctx context.Context, q cache.FileRequest, up *config.Upstream, l location, e dataEntry) {
	if !strings.HasSuffix(l.name, ".zck") || e.size <= 0 {
		return
	}
	end, ok := h.f.whole.start(h.repo.Name + "\x00" + up.Name + "\x00" + l.path + "\x00" + e.sum.String())
	if !ok {
		return
	}
	u := up.URL + escapePath(l.path)
	q.Resolve = nil
	q.ResolveVerifier = func(context.Context) (string, cache.Verifier, error) { return u, newSizeVerifier(e), nil }
	go func(ctx context.Context) {
		obj, _, err := h.f.deps.Engine.OpenFile(ctx, q)
		if err == nil {
			obj.Close()
		}
		end(err)
	}(context.WithoutCancel(ctx))
}

// servePackage answers a package file (§4.4). A file held under one of the
// repo's upstreams is served from the store with no index read. On a miss
// the primary indexes of the repomd.xml generations the mirror served say
// which upstream lists it, with which checksum; a file none of them lists
// is proxied from the first upstream, not stored (§4.4 step 6).
func (h *repoHandler) servePackage(w http.ResponseWriter, r *http.Request, l location, start time.Time) {
	pkg := h.f.packageName(l.path)
	if cache.Denied(h.repo, pkg, l.name) {
		h.fail(w, r, http.StatusForbidden, cache.Refused, "blocked by the deny list", start)
		return
	}
	for _, up := range h.repo.Upstreams {
		if h.held(r.Context(), up, l.path) {
			h.serveFile(w, r, l, pkg, up, func(ctx context.Context) (string, string, error) {
				// The copy went between the look and the serve: the lookup
				// decides, for this upstream only, since the fill stores
				// under it.
				if m, ok := h.lookup(ctx, l); ok && m.up == up {
					return m.url, m.e.sum.String(), nil
				}
				return "", "", cache.ErrNotFound
			})
			return
		}
	}
	if m, ok := h.lookup(r.Context(), l); ok {
		// The table's name is the package's, which the cut of the file name
		// gave before when no table was held (§6): a name it differs from
		// is checked too.
		if m.e.name != "" && m.e.name != pkg && cache.Denied(h.repo, m.e.name) {
			h.fail(w, r, http.StatusForbidden, cache.Refused, "blocked by the deny list", start)
			return
		}
		name := m.e.name
		if name == "" {
			name = pkg
		}
		h.serveFile(w, r, l, name, m.up, func(context.Context) (string, string, error) {
			return m.url, m.e.sum.String(), nil
		})
		return
	}
	// No match (§4.4 step 6): a client whose metadata did not come through
	// the mirror, an index no longer held upstream, a start since the last
	// dnf makecache, or an entry the table left out. dnf verifies the file
	// with gpgcheck. One event per repo per start, naming the first such
	// file: a stream of unlisted paths must not flush the events ring,
	// which is 50 entries (internal/metrics/events.go), of everything else
	// an operator wants to see.
	h.f.events.add("unlisted\x00"+h.repo.Name, "info", h.repo.Name, "",
		"%s is listed in no primary index the mirror served: proxied, not cached; so is every other such file of this repo, each in the request log (run dnf makecache through the mirror)", l.path)
	q := h.otherRequest(l)
	q.Kind, q.Package = store.KindFile, pkg
	h.f.deps.Engine.ServePassthrough(w, r, q)
}

// serveFile serves a package file through the engine, which answers and
// counts the request, the deny list included.
func (h *repoHandler) serveFile(w http.ResponseWriter, r *http.Request, l location, pkg string, up *config.Upstream, resolve func(context.Context) (string, string, error)) {
	h.f.deps.Engine.ServeFile(w, r, cache.FileRequest{
		Repo: h.repo, Upstream: up, Key: l.path, Kind: store.KindFile, Package: h.pinName(up, pkg, l.path),
		ContentType: rpmType, Resolve: resolve,
	})
}

// pinName is the name the engine's pin check matches for a package file of
// an upstream (cache.Candidate): the package's name when the upstream is a
// candidate for it, as every upstream without names is, and the file's
// path otherwise, which the names of a path-pinned upstream (9/acme/*)
// match (§5.3, apk spec §12). The name is also what the store's sidecar
// records.
func (h *repoHandler) pinName(up *config.Upstream, pkg, path string) string {
	if pkg != "" && cache.Candidate(h.repo, up.Name, pkg) != nil {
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

// maxWholeFills bounds the memory of the zchunk indexes fillWhole fetched:
// past this many, the oldest is forgotten, and is fetched again at most
// once more should a range ask for it.
const maxWholeFills = 4096

// fillSet remembers the fills fillWhole started: one running, or done, is
// not started again; one that failed is started again fetchRetry after it
// failed. It holds at most max keys, the oldest forgotten first.
type fillSet struct {
	mu    sync.Mutex
	fills map[string]*fillState
	order []string // a ring of the keys, oldest at next once full
	next  int
	max   int
	now   func() time.Time
}

// fillState is one fill: failed is when it failed, zero while it runs and
// once it succeeded.
type fillState struct{ failed time.Time }

func newFillSet(max int, now func() time.Time) *fillSet {
	return &fillSet{fills: map[string]*fillState{}, max: max, now: now}
}

// start reports whether a fill of key starts now, and remembers it as
// running; end records how it ended.
func (s *fillSet) start(key string) (end func(error), ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f := s.fills[key]
	switch {
	case f == nil:
		if len(s.order) < s.max {
			s.order = append(s.order, key)
		} else {
			delete(s.fills, s.order[s.next])
			s.order[s.next] = key
			s.next = (s.next + 1) % s.max
		}
		f = &fillState{}
		s.fills[key] = f
	case f.failed.IsZero() || s.now().Sub(f.failed) < fetchRetry:
		return nil, false
	default:
		f.failed = time.Time{}
	}
	return func(err error) {
		if err != nil {
			s.mu.Lock()
			f.failed = s.now()
			s.mu.Unlock()
		}
	}, true
}

// holdsSum reports whether a held object's bytes are those a checksum
// names (rpm spec §11): for a sha256, the digest the sidecar records; for a
// sha512 or a sha1, the bytes hashed with that algorithm, the object then
// read again from its start. What a hash found is remembered by the stored
// sha256 and the checksum (sumMemo), so that a hit is hashed once. Until
// the memo holds it, requests that ask at once each hash the whole file:
// the one preset whose upstream gives sha512 index checksums, NVIDIA's
// container toolkit (AI spec §4), has index files of a few tens of
// kilobytes, so the work is not shared.
func (f *Format) holdsSum(obj store.Object, m *store.Meta, c checksum) (bool, error) {
	if c.algo == algoSHA256 {
		return m.SHA256 == c.hex, nil
	}
	k := m.SHA256 + "\x00" + c.String()
	if same, ok := f.sums.get(k); ok {
		return same, nil
	}
	hs := newHash(c.algo)
	if _, err := io.Copy(hs, obj); err != nil {
		return false, err
	}
	if _, err := obj.Seek(0, io.SeekStart); err != nil {
		return false, err
	}
	same := hex.EncodeToString(hs.Sum(nil)) == c.hex
	f.sums.put(k, same)
	return same, nil
}

// maxSums bounds sumMemo: past it, it is cleared at once.
const maxSums = 4096

// sumMemo remembers whether stored bytes, by their sha256, are those a
// sha512 or sha1 checksum names (holdsSum).
type sumMemo struct {
	mu   sync.Mutex
	same map[string]bool
}

func (s *sumMemo) get(k string) (same, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	same, ok = s.same[k]
	return same, ok
}

func (s *sumMemo) put(k string, same bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.same == nil || len(s.same) >= maxSums {
		s.same = map[string]bool{}
	}
	s.same[k] = same
}

// sizeVerifier checks a zchunk index filled whole (fillWhole) against its
// repomd.xml entry: the checksum, and the size, past which it refuses the
// file at once, so that the fill reads no more than the entry gives (rpm
// spec §4.3).
type sizeVerifier struct {
	want checksum
	size int64
	n    int64
	h    hash.Hash
}

func newSizeVerifier(e dataEntry) *sizeVerifier {
	return &sizeVerifier{want: e.sum, size: e.size, h: newHash(e.sum.algo)}
}

func (v *sizeVerifier) Write(p []byte) (int, error) {
	if v.n += int64(len(p)); v.n > v.size {
		return 0, fmt.Errorf("rpm: the upstream sent more than the %d bytes repomd.xml gives", v.size)
	}
	return v.h.Write(p)
}

func (v *sizeVerifier) Verify() error {
	if v.n != v.size {
		return fmt.Errorf("rpm: the upstream sent %d bytes, repomd.xml gives %d", v.n, v.size)
	}
	if got := hex.EncodeToString(v.h.Sum(nil)); got != v.want.hex {
		return fmt.Errorf("rpm: got %s %s, repomd.xml gives %s", v.want.algo, got, v.want.hex)
	}
	return nil
}

// Name is what the sidecar's Verified records: the checksum's type, as for
// a file the engine checks against a hash.
func (v *sizeVerifier) Name() string { return v.want.algo }
