package pypi

import (
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/format"
	"github.com/jonhicks/kissmirror/internal/guides"
	"github.com/jonhicks/kissmirror/internal/hosted"
	"github.com/jonhicks/kissmirror/internal/store"
)

// Key prefixes of spec §4.2. The page key ends in a segment of its own so
// that the page of a project and the files of that project can live in the
// same tree without a name ever being both a file and a directory.
const (
	pagePrefix = "simple/"
	pageSuffix = "/page"
	filePrefix = "files/"
	// metadataSuffix is what a PEP 658 metadata document adds to the name of
	// the distribution file it describes.
	metadataSuffix = ".metadata"
)

// Format is the pypi repository format (spec §8.2–8.4).
type Format struct {
	deps   format.Deps
	events Reporter   // deduplicated: one line per misconfiguration, not per request
	pages  *pageCache // rendered pages (spec §8.3)
	roots  *rootCache // the /simple/ listing of each repo (30 s, decision 6)
	// renders are the hosted page renders in progress (Plan Q ruling Q35).
	renders flights
	now     func() time.Time
}

// New builds the format. Deps.Index may be nil, and may become readable
// later: the listing is the only thing that needs it, and it says so rather
// than failing (plan decision 1).
func New(d format.Deps) *Format {
	now := d.Now
	if now == nil {
		now = time.Now
	}
	if d.Logger == nil {
		d.Logger = slog.New(slog.DiscardHandler)
	}
	// A typed nil in an interface is not nil: the ring is left out entirely
	// rather than wrapped, so that Add is never called on nothing.
	var events Reporter
	if d.Events != nil {
		events = newOnceEvents(d.Events)
	}
	return &Format{deps: d, events: events, pages: newPageCache(renderedPages), roots: newRootCache(), now: now}
}

func (f *Format) Name() string { return config.FormatPyPI }

// PackageName is the project a key belongs to, for the index (spec §12).
func (f *Format) PackageName(key string) string {
	switch {
	case strings.HasPrefix(key, pagePrefix) && strings.HasSuffix(key, pageSuffix):
		return strings.TrimSuffix(strings.TrimPrefix(key, pagePrefix), pageSuffix)
	case strings.HasPrefix(key, filePrefix):
		project, _, ok := strings.Cut(strings.TrimPrefix(key, filePrefix), "/")
		if ok {
			return project
		}
	}
	return ""
}

// Handler serves one repo. The repo prefix is already stripped, so every path
// starts at "/simple/" or "/files/". A hosted repo is served by the hosted
// handler (hosted.go).
func (f *Format) Handler(repo *config.Repo) http.Handler {
	if repo.Hosted() {
		return &hostedHandler{f: f, repo: repo, idle: hosted.UploadIdle}
	}
	return &repoHandler{f: f, repo: repo}
}

type repoHandler struct {
	f    *Format
	repo *config.Repo
}

func (h *repoHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		// A refused method has no result: it touches neither the hit ratio nor
		// the error rate (spec §6.8).
		h.record(r, cache.Outcome{Status: http.StatusMethodNotAllowed}, start)
		return
	}
	path := r.URL.Path
	switch {
	case path == "/simple/":
		h.serveRoot(w, r, start)
	case path == "/simple":
		h.redirect(w, r, "simple/", start)
	case strings.HasPrefix(path, pageURLPrefix):
		h.servePage(w, r, strings.TrimPrefix(path, pageURLPrefix), start)
	case strings.HasPrefix(path, fileURLPrefix):
		h.serveFile(w, r, strings.TrimPrefix(path, fileURLPrefix), start)
	default:
		h.fail(w, r, http.StatusNotFound, cache.NotFound, "not found", start)
	}
}

const (
	pageURLPrefix = "/simple/"
	fileURLPrefix = "/files/"
)

// servePage routes the project page: rest is what follows /simple/.
func (h *repoHandler) servePage(w http.ResponseWriter, r *http.Request, rest string, start time.Time) {
	name, slash := strings.CutSuffix(rest, "/")
	if name == "" || strings.Contains(name, "/") {
		h.fail(w, r, http.StatusNotFound, cache.NotFound, "not found", start)
		return
	}
	// A name that is not normalised, or a missing trailing slash, is a 301 to
	// the canonical URL (spec §8.2). The target is relative, like the links of
	// a page: the instance does not know what prefix a reverse proxy gave it.
	if !slash || !IsNormalized(name) {
		to := url.PathEscape(Normalize(name)) + "/"
		if slash {
			to = "../" + to
		}
		h.redirect(w, r, to, start)
		return
	}
	h.page(w, r, name, start)
}

// serveFile routes a distribution file: rest is <upstream>/<project>/<file>.
func (h *repoHandler) serveFile(w http.ResponseWriter, r *http.Request, rest string, start time.Time) {
	parts := strings.Split(rest, "/")
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		h.fail(w, r, http.StatusNotFound, cache.NotFound, "not found", start)
		return
	}
	upstreamName, project, filename := parts[0], parts[1], parts[2]
	// Only the links this format renders are supported, and they carry the
	// normalised name: another spelling would be a second key for one file.
	if !IsNormalized(project) {
		h.fail(w, r, http.StatusNotFound, cache.NotFound, "not found", start)
		return
	}
	h.file(w, r, upstreamName, project, filename, start)
}

// redirect answers a 301 to a relative target. A redirect is an answer the
// format gives without asking the cache anything: it is counted as a request
// with no result, like a refused method.
func (h *repoHandler) redirect(w http.ResponseWriter, r *http.Request, to string, start time.Time) {
	w.Header().Set("Location", to)
	w.Header().Set("Cache-Control", "max-age=600")
	w.WriteHeader(http.StatusMovedPermanently)
	if r.Method != http.MethodHead {
		_, _ = w.Write([]byte("moved permanently\n"))
	}
	h.record(r, cache.Outcome{Status: http.StatusMovedPermanently}, start)
}

// fail answers with a status and counts it once.
func (h *repoHandler) fail(w http.ResponseWriter, r *http.Request, status int, res cache.Result, msg string, start time.Time) {
	out := cache.Fail(w, status, res, "", msg)
	h.record(r, out, start)
}

// badRequest answers a path that cannot name anything this repo could hold: a
// project or a filename with a segment the store refuses. Spec §4.3 calls that
// a malformed request, which is a 400 — not a 404, which would claim an
// upstream was asked and had nothing. Like a 405, it has no result: it is an
// answer about the request, and it never touches the cache.
func (h *repoHandler) badRequest(w http.ResponseWriter, r *http.Request, start time.Time) {
	h.record(r, cache.Fail(w, http.StatusBadRequest, cache.Result(""), "", "that path cannot name an object here"), start)
}

func (h *repoHandler) record(r *http.Request, out cache.Outcome, start time.Time) {
	h.f.deps.Engine.Record(r, h.repo.Name, out, time.Since(start))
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

// pageKeyFor is the store key of a project page (spec §4.2).
func pageKeyFor(project string) string { return pagePrefix + project + pageSuffix }

// fileKeyFor is the store key of a distribution file or of its metadata.
func fileKeyFor(project, filename string) string { return filePrefix + project + "/" + filename }

// validKey reports whether a key can be stored at all. An invalid key never
// reaches the store (spec §4.3).
func validKey(key string) bool { return store.ValidateKey(key) == nil }

// etagMatches reports whether an If-None-Match header covers etag. Weak
// validators compare equal to strong ones here (the weak comparison of RFC
// 9110 §8.8.3.2, which If-None-Match uses): the format's ETag is derived
// from the body, or a hosted page's from the generation it was rendered at
// (Plan Q ruling Q21), so a weak match is a match.
func etagMatches(header, etag string) bool {
	etag = strings.TrimPrefix(etag, "W/")
	for _, part := range strings.Split(header, ",") {
		v := strings.TrimSpace(part)
		if v == "*" {
			return true
		}
		if strings.EqualFold(strings.TrimPrefix(v, "W/"), etag) {
			return true
		}
	}
	return false
}

// send writes a rendered document, honouring If-None-Match and HEAD. It is
// the one place a page or a listing leaves the process, so that every one of
// them carries the same headers.
func (h *repoHandler) send(w http.ResponseWriter, r *http.Request, body []byte, etag, contentType, cacheControl string, res cache.Result, upstream string) cache.Outcome {
	head := w.Header()
	head.Set("Content-Type", contentType)
	head.Set("Vary", "Accept")
	head.Set("Cache-Control", cacheControl)
	if res != "" {
		// An answer with no result (the listing) says nothing about the
		// cache, so it carries no cache header rather than an empty one: the
		// guides tell users the header reads hit|miss|stale|passthrough.
		// cache.Fail follows the same rule.
		head.Set(cache.CacheHeader, string(res))
	}
	if etag != "" {
		head.Set("ETag", etag)
	}
	if etag != "" && etagMatches(r.Header.Get("If-None-Match"), etag) {
		// A 304 is still a hit, a miss or a stale answer: what the client was
		// spared is the body, not the lookup (spec §6.8).
		w.WriteHeader(http.StatusNotModified)
		return cache.Outcome{Result: res, Status: http.StatusNotModified, Upstream: upstream}
	}
	head.Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodHead {
		return cache.Outcome{Result: res, Status: http.StatusOK, Upstream: upstream}
	}
	n, _ := w.Write(body)
	return cache.Outcome{Result: res, Status: http.StatusOK, Upstream: upstream, Bytes: int64(n)}
}

// Guides are the seven pypi environments of spec §11.7.
func (f *Format) Guides() []guides.Template { return Guides() }
