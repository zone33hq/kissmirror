package npm

import (
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/zone33hq/kissmirror/internal/cache"
	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/format"
	"github.com/zone33hq/kissmirror/internal/guides"
	"github.com/zone33hq/kissmirror/internal/hosted"
)

// readOnly is the one line every write endpoint answers (npm spec §4):
// publish, unpublish, login and dist-tag writes belong to a later, hosted
// step, and a client that tries one must be told, not sent a 404 it reads
// as "no such package".
const readOnly = "this mirror is read-only; publishing is not available"

// Handler serves one repo. The repo prefix is already stripped, so every
// path starts at the registry's root. A hosted repo is hostedHandler's
// (hosted.go).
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

// ServeHTTP routes the registry API of npm spec §4. The path is the decoded
// one, so the three spellings of a scoped name are one (§4.1). "-" as a
// first segment is the registry's own namespace, which no package name can
// be.
func (h *repoHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	segs := strings.Split(strings.TrimPrefix(r.URL.Path, "/"), "/")
	if segs[0] == "-" {
		h.serveRegistry(w, r, segs[1:], start)
		return
	}
	if !h.readMethod(w, r, start) {
		return
	}
	name, rest, ok := splitName(segs)
	if !ok {
		h.fail(w, r, http.StatusNotFound, cache.NotFound, "not found", start)
		return
	}
	if !validName(name) {
		h.badRequest(w, r, "not an npm package name", start)
		return
	}
	switch {
	case len(rest) == 0:
		h.document(w, r, name, start)
	case len(rest) == 1 && rest[0] != "" && rest[0] != "-":
		h.version(w, r, name, rest[0], start)
	case len(rest) == 2 && rest[0] == "-":
		h.tarball(w, r, name, rest[1], start)
	case len(rest) > 2 && rest[0] == "-":
		// A <file> with a slash in it, encoded or not (§4.3).
		h.badRequest(w, r, "not a tarball file name", start)
	default:
		h.fail(w, r, http.StatusNotFound, cache.NotFound, "not found", start)
	}
}

// serveRegistry routes the paths under /-/: the services of §4.5 and the
// dist-tags of §4.2. Everything else there is a 404, or the read-only 405
// for a write.
func (h *repoHandler) serveRegistry(w http.ResponseWriter, r *http.Request, segs []string, start time.Time) {
	path := strings.Join(segs, "/")
	switch path {
	case "npm/v1/security/advisories/bulk", "npm/v1/security/audits/quick", "npm/v1/security/audits":
		if r.Method != http.MethodPost {
			h.methodNotAllowed(w, r, "POST", start)
			return
		}
		h.forward(w, r, "-/"+path, false, start)
		return
	}
	if !h.readMethod(w, r, start) {
		return
	}
	switch {
	case path == "ping":
		h.writeJSON(w, r, http.StatusOK, "{}", start)
	case path == "whoami":
		h.writeJSON(w, r, http.StatusUnauthorized, `{"error":"this mirror is anonymous"}`, start)
	case path == "v1/search":
		if r.Method != http.MethodGet {
			h.methodNotAllowed(w, r, "GET", start)
			return
		}
		h.forward(w, r, "-/"+path, true, start)
	case len(segs) > 1 && segs[0] == "package":
		name, rest, ok := splitName(segs[1:])
		switch {
		case !ok || len(rest) != 1 || rest[0] != "dist-tags":
			h.fail(w, r, http.StatusNotFound, cache.NotFound, "not found", start)
		case !validName(name):
			h.badRequest(w, r, "not an npm package name", start)
		default:
			h.distTags(w, r, name, start)
		}
	default:
		h.fail(w, r, http.StatusNotFound, cache.NotFound, "not found", start)
	}
}

// readMethod answers anything but a GET or a HEAD: a write gets the
// read-only line of §4, any other method a plain 405. It reports whether
// the request goes on.
func (h *repoHandler) readMethod(w http.ResponseWriter, r *http.Request, start time.Time) bool {
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		return true
	case http.MethodPut, http.MethodPost, http.MethodDelete, http.MethodPatch:
		// JSON with an error field, like whoami's answer: npm parses the
		// body of a failed request and prints that field after the status,
		// and nothing of a plain-text body (review 1 I2). A refused method
		// has no result: it touches neither the hit ratio nor the error
		// rate (spec §6.8).
		w.Header().Set("Allow", "GET, HEAD")
		h.writeJSON(w, r, http.StatusMethodNotAllowed, `{"error":"`+readOnly+`"}`, start)
		return false
	}
	h.methodNotAllowed(w, r, "GET, HEAD", start)
	return false
}

func (h *repoHandler) methodNotAllowed(w http.ResponseWriter, r *http.Request, allow string, start time.Time) {
	w.Header().Set("Allow", allow)
	http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	h.record(r, cache.Outcome{Status: http.StatusMethodNotAllowed}, start)
}

// writeJSON is an answer the mirror gives itself: the ping and whoami of
// §4.5, the read-only refusal of §4. It says nothing about the cache, so it
// has no result.
func (h *repoHandler) writeJSON(w http.ResponseWriter, r *http.Request, status int, body string, start time.Time) {
	head := w.Header()
	head.Set("Content-Type", "application/json")
	head.Set("Cache-Control", "no-store")
	head.Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(status)
	if r.Method != http.MethodHead {
		_, _ = w.Write([]byte(body))
	}
	h.record(r, cache.Outcome{Status: status}, start)
}

// fail answers with a status and counts it once.
func (h *repoHandler) fail(w http.ResponseWriter, r *http.Request, status int, res cache.Result, msg string, start time.Time) {
	h.record(r, cache.Fail(w, status, res, "", msg), start)
}

// failUp is fail for an answer that names the upstream it came from.
func (h *repoHandler) failUp(w http.ResponseWriter, r *http.Request, status int, res cache.Result, upstream, msg string, start time.Time) {
	h.record(r, cache.Fail(w, status, res, upstream, msg), start)
}

// badRequest answers a path that cannot name anything a registry holds:
// a 400 about the request, with no result, before any upstream is asked
// (npm spec §4.1, §4.3).
func (h *repoHandler) badRequest(w http.ResponseWriter, r *http.Request, msg string, start time.Time) {
	h.record(r, cache.Fail(w, http.StatusBadRequest, cache.Result(""), "", msg), start)
}

func (h *repoHandler) record(r *http.Request, out cache.Outcome, start time.Time) {
	h.f.deps.Engine.Record(r, h.repo.Name, out, time.Since(start))
}

// base is what every tarball URL of an answer starts with (npm spec §4.3):
// the scheme and host the client used, as the guides compute them, and the
// prefix it came through, the repo's own or an alias. ok is false for a
// request that names no host, which only an HTTP/1.0 client can send: its
// URLs would start with "http:///" (review 1 M4).
func (h *repoHandler) base(r *http.Request) (base string, ok bool) {
	host := guides.HostFrom(r, h.f.deps.Trusted)
	if strings.HasSuffix(host, "://") {
		return "", false
	}
	return host + format.Prefix(r, "/"+h.repo.Name), true
}

// etagMatches reports whether an If-None-Match header covers etag. Weak
// validators compare equal to strong ones: the ETag is derived from the
// body, so a weak match is a match.
func etagMatches(header, etag string) bool {
	for _, part := range strings.Split(header, ",") {
		v := strings.TrimSpace(part)
		if v == "*" || strings.EqualFold(strings.TrimPrefix(v, "W/"), etag) {
			return true
		}
	}
	return false
}

// send writes a rendered answer, honouring If-None-Match and HEAD: the one
// place a document leaves the process, so that each carries the same
// headers. The client's base goes in place of the sentinel as the answer is
// written, and its length and validator are computed without writing it
// anywhere else (review 1 C1).
func (h *repoHandler) send(w http.ResponseWriter, r *http.Request, a reply, base, cacheControl string, vary bool, res cache.Result, upstream string) cache.Outcome {
	head := w.Header()
	head.Set("Content-Type", "application/json")
	if vary {
		// The variant depends on Accept (§4.2): a cache in front of the
		// mirror must not give an installer the full document.
		head.Set("Vary", "Accept")
	}
	tag := etag(a.sum, base)
	head.Set("Cache-Control", cacheControl)
	head.Set(cache.CacheHeader, string(res))
	head.Set("ETag", tag)
	if etagMatches(r.Header.Get("If-None-Match"), tag) {
		// A 304 is still a hit, a miss or a stale answer: what the client
		// was spared is the body, not the lookup (spec §6.8).
		w.WriteHeader(http.StatusNotModified)
		return cache.Outcome{Result: res, Status: http.StatusNotModified, Upstream: upstream}
	}
	text := baseText(base)
	head.Set("Content-Length", strconv.Itoa(expandedLen(len(a.body), a.bases, text)))
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodHead {
		return cache.Outcome{Result: res, Status: http.StatusOK, Upstream: upstream}
	}
	n, err := writeExpanded(w, a.body, text)
	if err != nil {
		h.logCut(r, n, expandedLen(len(a.body), a.bases, text), err)
	}
	return cache.Outcome{Result: res, Status: http.StatusOK, Upstream: upstream, Bytes: int64(n)}
}

// logCut says that a document's transfer broke partway. The status and the
// Content-Length went out before the break, so the client's cut body leaves
// no other trace. A client that went away (EPIPE, ECONNRESET) is routine,
// every run with a deadline has some, and is logged at debug; anything else
// is the host failing its clients, such as a kernel refusing to buffer the
// write (ENOBUFS, found with the package bench on macOS), and is a warning.
func (h *repoHandler) logCut(r *http.Request, sent, length int, err error) {
	level := slog.LevelWarn
	if errors.Is(err, syscall.EPIPE) || errors.Is(err, syscall.ECONNRESET) {
		level = slog.LevelDebug
	}
	h.f.deps.Logger.Log(r.Context(), level, "npm: document cut", "repo", h.repo.Name, "path", r.URL.Path,
		"sent", sent, "length", length, "err", err)
}
