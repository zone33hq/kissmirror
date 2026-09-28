package npm

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jonhicks/kissmirror/internal/audit"
	"github.com/jonhicks/kissmirror/internal/auth"
	"github.com/jonhicks/kissmirror/internal/authz"
	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/hosted"
	"github.com/jonhicks/kissmirror/internal/store"
)

// A hosted npm repo (hosted spec §8.3, Plan R rulings R1 to R17, R26): the
// registry API that npm, pnpm and yarn publish and install through, served
// from the store and the index. GET /<name> is the packument, full or
// abbreviated, rendered from the index rows (hosted_render.go); GET
// /<name>/<version|tag> a version of it; /<name>/-/<file> a tarball. PUT
// /<name> is a publish (a body with _attachments) or a deprecation (one
// without); PUT /<name>/-rev/<rev> an unpublish of one version; DELETE
// /<name>/-/<file>[/-rev/<rev>] the delete of one tarball and DELETE
// /<name>/-rev/<rev> of a whole package; /-/package/<name>/dist-tags[/<tag>]
// the dist-tags; /-/whoami, /-/ping. Who may do what is the server's
// admission (read, write, delete, and write for a dist-tag's DELETE,
// authz.RequestLevel); an unpublish PUT, which admission lets through at
// write, needs delete, which is checked here. Every answer that is not a
// document is JSON, {"error": ...} for a refusal: npm, pnpm and yarn print
// that field (survey §3.1).

// hostedFileCSP is what every hosted answer carries that holds what a writer
// published (Plan P's hosted raw rule, hosted spec §14): it is served from
// the mirror's own origin, where the admin UI lives, so it must never run as
// that origin, nor be sniffed into something it was not declared as.
const hostedFileCSP = "default-src 'none'; sandbox"

func setHostedSecurity(h http.Header) {
	h.Set("Content-Security-Policy", hostedFileCSP)
	h.Set("X-Content-Type-Options", "nosniff")
}

// tarballType is what a hosted tarball is served as, as the public registry
// serves it.
const tarballType = "application/octet-stream"

// hostedHandler serves one hosted npm repo.
type hostedHandler struct {
	f    *Format
	repo *config.Repo
	// idle is a request body's rolling read deadline (hosted.UploadIdle);
	// the tests shorten it.
	idle time.Duration
}

func (h *hostedHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	out := h.serve(w, r)
	h.f.deps.Engine.Record(r, h.repo.Name, out, time.Since(start))
	if out.Aborted() {
		panic(http.ErrAbortHandler)
	}
}

// docs is the repoHandler whose answers the hosted documents share: base,
// send.
func (h *hostedHandler) docs() *repoHandler { return &repoHandler{f: h.f, repo: h.repo} }

func (h *hostedHandler) serve(w http.ResponseWriter, r *http.Request) cache.Outcome {
	if h.f.deps.Hosted == nil {
		return jsonFail(w, http.StatusServiceUnavailable, cache.Failed, "hosted repos are not served here")
	}
	segs := strings.Split(strings.TrimPrefix(r.URL.Path, "/"), "/")
	if segs[0] == "-" {
		return h.serveRegistry(w, r, segs[1:])
	}
	name, rest, ok := splitName(segs)
	if !ok {
		return jsonFail(w, http.StatusNotFound, cache.NotFound, "not found")
	}
	if !validName(name) {
		if r.Method == http.MethodPut || r.Method == http.MethodDelete {
			c, ok := authz.CallerFrom(r.Context())
			if !ok || c.Principal.Kind == auth.KindAnonymous || c.Principal.Name == "" {
				// Anonymous write: 401, no audit (left to auth audit).
				w.Header().Set("Connection", "close")
				return jsonFail(w, http.StatusUnauthorized, cache.Refused, "a write needs credentials: put a KissMirror token in .npmrc as _authToken")
			}
			// Admitted caller: audit the refusal.
			if r.Method == http.MethodPut && len(rest) == 0 {
				// Publish PUT: use RefuseUpload to also count refused uploads.
				h.f.deps.Hosted.RefuseUpload(r.Context(), c, h.repo.Name, name, "invalid name")
			} else {
				// Other writes: use RefuseRequest with appropriate action.
				action := audit.ActionDelete
				if r.Method == http.MethodPut {
					action = audit.ActionDelete // metadata PUT with -rev
				}
				h.f.deps.Hosted.RefuseRequest(r.Context(), c, h.repo.Name, action, name, "invalid name")
			}
		}
		return jsonFail(w, http.StatusBadRequest, "", "not an npm package name")
	}
	switch {
	case len(rest) == 0:
		switch r.Method {
		case http.MethodGet, http.MethodHead:
			return h.document(w, r, name, "")
		case http.MethodPut:
			return h.put(w, r, name, "", false)
		}
		return refuseMethod(w, "GET, HEAD, PUT")
	case len(rest) == 2 && rest[0] == "-rev":
		switch r.Method {
		case http.MethodPut:
			return h.put(w, r, name, rest[1], true)
		case http.MethodDelete:
			return h.deletePackage(w, r, name, rest[1])
		}
		return refuseMethod(w, "PUT, DELETE")
	case len(rest) == 1 && rest[0] != "" && rest[0] != "-":
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			return refuseMethod(w, "GET, HEAD")
		}
		return h.document(w, r, name, "v:"+rest[0])
	case len(rest) == 2 && rest[0] == "-":
		switch r.Method {
		case http.MethodGet, http.MethodHead:
			return h.tarball(w, r, name, rest[1])
		case http.MethodDelete:
			return h.deleteTarball(w, r, name, rest[1], "", false)
		}
		return refuseMethod(w, "GET, HEAD, DELETE")
	case len(rest) == 4 && rest[0] == "-" && rest[2] == "-rev":
		if r.Method != http.MethodDelete {
			return refuseMethod(w, "DELETE")
		}
		return h.deleteTarball(w, r, name, rest[1], rest[3], true)
	case len(rest) > 2 && rest[0] == "-":
		// A <file> with a slash in it, encoded or not (npm spec §4.3).
		return jsonFail(w, http.StatusBadRequest, "", "not a tarball file name")
	}
	return jsonFail(w, http.StatusNotFound, cache.NotFound, "not found")
}

// serveRegistry routes the paths under /-/ of a hosted repo: the dist-tags,
// whoami and ping (Plan R rulings R9, R14). A hosted repo has no upstream
// to relay audit and search to: they are 404, which npm install takes
// quietly (survey D14); npm login is not how a KissMirror token is made.
func (h *hostedHandler) serveRegistry(w http.ResponseWriter, r *http.Request, segs []string) cache.Outcome {
	path := strings.Join(segs, "/")
	switch {
	case path == "ping":
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			return refuseMethod(w, "GET, HEAD")
		}
		return jsonAnswer(w, r, http.StatusOK, []byte("{}"))
	case path == "whoami":
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			return refuseMethod(w, "GET, HEAD")
		}
		return h.whoami(w, r)
	case strings.HasPrefix(path, "user/org.couchdb.user:"), path == "v1/login":
		return jsonFail(w, http.StatusNotImplemented, "", "npm login is not supported: put a KissMirror token in .npmrc as _authToken")
	case len(segs) > 1 && segs[0] == "package":
		name, rest, ok := splitName(segs[1:])
		switch {
		case !ok || len(rest) == 0 || rest[0] != "dist-tags" || len(rest) > 2:
			return jsonFail(w, http.StatusNotFound, cache.NotFound, "not found")
		case !validName(name):
			if r.Method == http.MethodPut || r.Method == http.MethodDelete {
				c, ok := authz.CallerFrom(r.Context())
				if !ok || c.Principal.Kind == auth.KindAnonymous || c.Principal.Name == "" {
					// Anonymous write: 401, no audit (left to auth audit).
					w.Header().Set("Connection", "close")
					return jsonFail(w, http.StatusUnauthorized, cache.Refused, "a write needs credentials: put a KissMirror token in .npmrc as _authToken")
				}
				// Admitted caller: audit the refusal.
				action := audit.ActionTagSet
				if r.Method == http.MethodDelete {
					action = audit.ActionTagDelete
				}
				h.f.deps.Hosted.RefuseRequest(r.Context(), c, h.repo.Name, action, name, "invalid name")
			}
			return jsonFail(w, http.StatusBadRequest, "", "not an npm package name")
		case len(rest) == 1:
			if r.Method != http.MethodGet && r.Method != http.MethodHead {
				return refuseMethod(w, "GET, HEAD")
			}
			return h.document(w, r, name, "dist-tags")
		}
		// /-/package/<name>/dist-tags/<tag>: exactly the shape whose DELETE
		// admission lets through at write (authz.RequestLevel), served as
		// the tag's removal and nothing else.
		switch r.Method {
		case http.MethodPut:
			return h.setTag(w, r, name, rest[1])
		case http.MethodDelete:
			return h.deleteTag(w, r, name, rest[1])
		}
		return refuseMethod(w, "PUT, DELETE")
	}
	return jsonFail(w, http.StatusNotFound, cache.NotFound, "not found")
}

// jsonAnswer writes a JSON answer the mirror gives itself: no result, as
// the proxy's ping.
func jsonAnswer(w http.ResponseWriter, r *http.Request, status int, body []byte) cache.Outcome {
	head := w.Header()
	head.Set("Content-Type", "application/json")
	head.Set("Cache-Control", "no-store")
	head.Set("X-Content-Type-Options", "nosniff")
	head.Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(status)
	if r.Method != http.MethodHead {
		_, _ = w.Write(body)
	}
	return cache.Outcome{Status: status}
}

// answerOK is a write's answer: npm, pnpm and yarn read only its status.
func answerOK(w http.ResponseWriter, res cache.Result) cache.Outcome {
	body := []byte(`{"ok":true}`)
	head := w.Header()
	head.Set("Content-Type", "application/json")
	head.Set("Cache-Control", "no-store")
	head.Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
	return cache.Outcome{Result: res, Status: http.StatusOK}
}

// jsonFail answers a refusal or a failure as npm's clients print it,
// {"error": msg}, and counts it with its result ("" for none).
func jsonFail(w http.ResponseWriter, status int, res cache.Result, msg string) cache.Outcome {
	head := w.Header()
	if res != "" {
		head.Set(cache.CacheHeader, string(res))
	}
	body, err := encode(map[string]string{"error": msg})
	if err != nil {
		body = []byte(`{"error":"the answer could not be written"}`)
	}
	head.Set("Content-Type", "application/json")
	head.Set("Cache-Control", "no-store")
	head.Set("X-Content-Type-Options", "nosniff")
	head.Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(status)
	_, _ = w.Write(body)
	return cache.Outcome{Result: res, Status: status}
}

// refuseMethod answers a method a path does not take: 405, with no result
// (spec §6.8).
func refuseMethod(w http.ResponseWriter, allow string) cache.Outcome {
	w.Header().Set("Allow", allow)
	out := jsonFail(w, http.StatusMethodNotAllowed, "", "method not allowed: "+allow)
	return cache.Outcome{Status: out.Status}
}

// readOnlyRepo answers a write to a read_only repo: frozen (hosted spec §4).
func readOnlyRepo(w http.ResponseWriter) cache.Outcome {
	w.Header().Set("Allow", "GET, HEAD")
	return jsonFail(w, http.StatusMethodNotAllowed, cache.Refused, "the repo is read-only: nothing is published or changed in it")
}

// notReady is the answer while the hosted part of the index is built or
// stale: every read of a package's versions waits for it.
func notReady(w http.ResponseWriter) cache.Outcome {
	w.Header().Set("Retry-After", "30")
	return jsonFail(w, http.StatusServiceUnavailable, cache.Failed, "the index is being built: the registry is back in a moment")
}

// writer is the request's caller, who must be someone: the anonymous group
// never writes to a hosted repo (hosted spec §6.1 step 1), whatever the
// admission let through.
func writer(w http.ResponseWriter, r *http.Request) (authz.Caller, *cache.Outcome) {
	c, ok := authz.CallerFrom(r.Context())
	if !ok || c.Principal.Kind == auth.KindAnonymous || c.Principal.Name == "" {
		w.Header().Set("Connection", "close")
		out := jsonFail(w, http.StatusUnauthorized, cache.Refused, "a write needs credentials: put a KissMirror token in .npmrc as _authToken")
		return authz.Caller{}, &out
	}
	return c, nil
}

// whoami answers GET /-/whoami (Plan R ruling R14): the caller's name, which
// npm, pnpm and yarn print, or 401 for the anonymous group, whom admission
// let read.
func (h *hostedHandler) whoami(w http.ResponseWriter, r *http.Request) cache.Outcome {
	c, ok := authz.CallerFrom(r.Context())
	if !ok || c.Principal.Kind == auth.KindAnonymous || c.Principal.Name == "" {
		return jsonFail(w, http.StatusUnauthorized, "", "you are not logged in: put a KissMirror token in .npmrc as _authToken")
	}
	body, err := encode(map[string]string{"username": c.Principal.Name})
	if err != nil {
		return jsonFail(w, http.StatusInternalServerError, cache.Failed, "the answer could not be written")
	}
	return jsonAnswer(w, r, http.StatusOK, body)
}

// document answers a packument, a version of it (sub "v:<version|tag>") or
// its dist-tags (sub "dist-tags") (Plan R ruling R6): from the copy rendered
// under the package's generation, which the index must be ready to give,
// with the headers of a hosted page (a writer wrote what it shows).
func (h *hostedHandler) document(w http.ResponseWriter, r *http.Request, name, sub string) cache.Outcome {
	if !validKey(tarballKey(name, "x.tgz")) {
		return jsonFail(w, http.StatusBadRequest, "", "not an npm package name")
	}
	base, ok := h.docs().base(r)
	if !ok {
		return jsonFail(w, http.StatusBadRequest, "", "the request names no host")
	}
	// A copy cached from rows that a failed write has since made wrong is
	// not served, like one that would be rendered from them (Plan Q final
	// review I2).
	if !h.f.deps.Hosted.IndexReady() {
		return notReady(w)
	}
	abbrev := sub == "" && wantsAbbrev(r.Header.Get("Accept"))
	d, err := h.packument(r.Context(), name, abbrev)
	var rp *hostedRenderPanic
	switch {
	case errors.Is(err, hosted.ErrIndexNotReady):
		return notReady(w)
	case errors.As(err, &rp):
		rp.log(h.f.deps.Logger, "repo", h.repo.Name, "package", name)
		return jsonFail(w, http.StatusInternalServerError, cache.Failed, "the packument could not be read")
	case r.Context().Err() != nil:
		return cache.Outcome{Status: 499}
	case err != nil:
		return jsonFail(w, http.StatusInternalServerError, cache.Failed, "the packument could not be read")
	case d == nil:
		return jsonFail(w, http.StatusNotFound, cache.NotFound, "not found")
	case d.status != 0:
		out := jsonAnswer(w, r, d.status, d.body)
		out.Result = cache.Failed
		return out
	}
	a, err := derive(d, sub)
	switch {
	case errors.Is(err, errNoVersion):
		return jsonFail(w, http.StatusNotFound, cache.NotFound, "no such version")
	case err != nil:
		return jsonFail(w, http.StatusInternalServerError, cache.Failed, "the packument could not be read")
	}
	setHostedSecurity(w.Header())
	return h.docs().send(w, r, a, base, "no-cache", sub == "", cache.Hit, "")
}

// tarball answers GET and HEAD /<name>/-/<file>, from the store.
func (h *hostedHandler) tarball(w http.ResponseWriter, r *http.Request, name, file string) cache.Outcome {
	key := tarballKey(name, file)
	if !validFile(file) || !validKey(key) {
		return jsonFail(w, http.StatusBadRequest, "", "not a tarball file name")
	}
	setHostedSecurity(w.Header())
	if out, ok := h.f.deps.Engine.ServeStored(w, r, store.ID{Repo: h.repo.Name, Upstream: store.HostedUpstream, Key: key}); ok {
		return out
	}
	return jsonFail(w, http.StatusNotFound, cache.NotFound, "not found")
}

// bodyFailed answers a request whose body could not be read: the client
// went away, or stalled past the idle deadline, which cancels the request's
// context too. It is not a refusal, and is not audited (Plan P, Plan Q). The
// answer is written even when the context is done: a stalled client may
// still be there to read it. The request is recorded as 499 then, the
// client's own end.
func bodyFailed(w http.ResponseWriter, r *http.Request) cache.Outcome {
	w.Header().Set("Connection", "close")
	out := jsonFail(w, http.StatusBadRequest, "", "the request's body could not be read whole")
	if r.Context().Err() != nil {
		return cache.Outcome{Status: 499}
	}
	return out
}
