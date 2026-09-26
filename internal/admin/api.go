// Package admin is the administrative surface of spec §11.2: the service that
// lists, purges, invalidates and cleans up, the JSON API on the loopback
// listener that wraps it, and the client `kissmirror admin` speaks to that
// API with.
//
// # One service, two fronts
//
// The operations live in the Service (service.go), and the API's handlers
// only turn a request into its arguments and its answer into JSON. The admin
// web UI of step 3 calls the same Service, so that a purge from a browser and
// a purge from the CLI are one code path with one set of tests (step-3 spec
// §7).
//
// # Why there is no authentication
//
// The API has none, which is exactly why its listener binds to loopback
// (spec §11.1): reaching it is the credential. Binding it elsewhere is warned
// about at start, by whoever starts the listener; this package answers
// whoever reaches it. The web UI has a password of its own, and lives on the
// main listener (step-3 spec §2).
//
// # Why the index may refuse
//
// Purging and invalidating enumerate objects, and the index is the only cheap
// enumeration. While it is being rebuilt it does not describe the store, so a
// purge run against it would quietly delete a fraction of what was asked for
// and report success. Such a request is refused with 503 instead; ?walk=1
// asks for the honest, slow answer, a walk of the store itself, for an
// operator who cannot wait (ruling 2).
package admin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/store"
)

// Index is the index as this package reads and writes it. index.Late
// satisfies it, and answers empty rather than failing while no index is open,
// which is why Ready is part of the interface: an empty answer and an answer
// about an empty store must not look the same.
type Index interface {
	Ready() bool
	List(repo, upstream, pattern string, limit int) ([]index.Row, error)
	Search(text string, limit int) ([]index.Row, error)
	Blobs(afterHex string, limit int) ([]index.BlobRow, error)
	Delete(repo, upstream, key string) error
}

// Engine is the cache engine as this package uses it: deletions and
// invalidations go through it, under the object's lock, so that they never
// race a commit (spec §11.2).
type Engine interface {
	Repo(name string) *config.Repo
	Delete(ctx context.Context, id store.ID) error
	Invalidate(ctx context.Context, id store.ID) error
}

// CleanupFunc runs one cleanup pass now and returns what it deleted. The
// report is whatever the workers' RunCleanup returns: this package only
// marshals it, so that the admin API does not have to be changed every time
// a figure is added to it.
type CleanupFunc func(ctx context.Context, reason string) (any, error)

// Deps are what the service and the API are built from. Everything may be
// nil: the operations that need a missing piece fail, and the API answers
// 503 where an operator reaching an instance that is still starting should
// see it.
type Deps struct {
	Config *config.Config
	Store  store.Store
	Index  Index
	Engine Engine
	// Status is the dashboard's /_status handler, mounted at /status so that
	// the two documents can never drift apart (spec §11.2). It is the API's
	// alone: the service does not read it.
	Status  http.Handler
	Cleanup CleanupFunc
	Logger  *slog.Logger
}

// Object is one cached object as the API reports it. LastAccess and Hits are
// absent when the answer came from a walk of the store: the sidecars do not
// carry them, the index does.
type Object struct {
	Repo       string     `json:"repo"`
	Upstream   string     `json:"upstream"`
	Key        string     `json:"key"`
	Kind       string     `json:"kind"`
	Name       string     `json:"name,omitempty"`
	Size       int64      `json:"size"`
	SHA256     string     `json:"sha256"`
	FetchedAt  time.Time  `json:"fetched_at"`
	LastAccess *time.Time `json:"last_access,omitempty"`
	Hits       int64      `json:"hits"`
}

// ObjectsResult is the answer of /objects and /search. Source is "index" or
// "store": a walk knows nothing about accesses, and a script must be able to
// tell the two apart without guessing.
type ObjectsResult struct {
	Source  string   `json:"source"`
	Count   int      `json:"count"`
	Objects []Object `json:"objects"`
	// Truncated says that a search filtered by the caller's rights stopped
	// reading at its bound before its page was full: there may be more
	// objects the caller can read (authz, fix wave M5).
	Truncated bool `json:"truncated,omitempty"`
}

// PurgeRequest is the body of POST /purge. Exactly one of Glob, All and Keys
// says what to delete: "everything" is spelled out, so that a missing pattern
// cannot empty a repo by accident.
type PurgeRequest struct {
	Repo     string `json:"repo"`
	Glob     string `json:"glob,omitempty"`
	All      bool   `json:"all,omitempty"`
	Upstream string `json:"upstream,omitempty"`
	// Keys selects exact keys instead of a glob (the admin UI's checkboxes,
	// step-3 spec §5); with Keys set, Glob and All must be empty. Without an
	// upstream, every upstream's copy of a key is selected.
	Keys []string `json:"keys,omitempty"`
	// Walk asks for a walk of the store in place of the index (ruling 2).
	// The API takes it from the query, as it always has, never from the
	// body: the field is the service's argument, not part of the document.
	Walk bool `json:"-"`
}

// PurgeResult is what a purge deleted.
type PurgeResult struct {
	Source  string `json:"source"`
	Deleted int    `json:"deleted"`
	Bytes   int64  `json:"bytes"`
	// Configured is false for a repo that is no longer in the configuration:
	// it was deleted through the store and the index directly, because there
	// is no engine for it (spec §11.2).
	Configured bool `json:"configured"`
}

// InvalidateRequest is the body of POST /invalidate. An empty glob with no
// keys is every object of the repo: invalidating keeps the bytes, so there is
// nothing to lose by asking for too much.
type InvalidateRequest struct {
	Repo     string `json:"repo"`
	Glob     string `json:"glob,omitempty"`
	Upstream string `json:"upstream,omitempty"`
	// Keys selects exact keys instead of a glob, as for a purge.
	Keys []string `json:"keys,omitempty"`
	// Walk is the query's walk=1, as for a purge.
	Walk bool `json:"-"`
}

// InvalidateResult is what a revalidation pass touched.
type InvalidateResult struct {
	Source      string `json:"source"`
	Invalidated int    `json:"invalidated"`
}

// CleanupResult wraps the workers' own report, so that the envelope of the
// answer stays this package's and the report stays theirs.
type CleanupResult struct {
	Cleanup json.RawMessage `json:"cleanup"`
}

// errorDoc is every failure of this API. The message is for a person reading
// `kissmirror admin`, so it says what to do next, and it never carries a
// secret or an upstream query string (spec §11.5).
//
// Deleted and Bytes are what a purge had already removed when it stopped
// (Operations.Purge says why the operator is told).
type errorDoc struct {
	Error   string `json:"error"`
	Deleted int    `json:"deleted,omitempty"`
	Bytes   int64  `json:"bytes,omitempty"`
}

// Paths of the endpoints: the six of spec §11.2 and the blobs listing of OCI
// spec §9. They are constants because the client and the tests name them too.
const (
	PathStatus     = "/status"
	PathObjects    = "/objects"
	PathSearch     = "/search"
	PathPurge      = "/purge"
	PathInvalidate = "/invalidate"
	PathCleanup    = "/cleanup"
	PathBlobs      = "/blobs"
)

// Handler is the whole admin API over a service built from d: what an
// instance that has no other front mounts, and what the tests build.
func Handler(d Deps) http.Handler { return APIHandler(NewService(d), d.Config, d.Status) }

// APIHandler is the whole admin API over a service built elsewhere: `serve`
// builds one service and hands it to the API and to the admin UI (step-3 spec
// §7). cfg names the listener for the Host check and status is the
// dashboard's /_status handler; either may be nil.
//
// Every answer is JSON, an unknown path and a wrong method included:
// `kissmirror admin` parses whatever comes back, and a plain-text 405 from
// the multiplexer would read as a broken connection. The methods are checked
// here rather than through the multiplexer's own method patterns for the same
// reason.
func APIHandler(s Service, cfg *config.Config, status http.Handler) http.Handler {
	a := api{svc: s, cfg: cfg}
	mux := http.NewServeMux()
	route := func(path, method string, h func(http.ResponseWriter, *http.Request)) {
		mux.Handle(path, Guard(cfg, path, method, h))
	}
	route(PathStatus, http.MethodGet, func(w http.ResponseWriter, r *http.Request) {
		if status == nil {
			fail(w, http.StatusServiceUnavailable, "this instance has no status document")
			return
		}
		status.ServeHTTP(w, r)
	})
	route(PathObjects, http.MethodGet, a.objects)
	route(PathSearch, http.MethodGet, a.search)
	route(PathPurge, http.MethodPost, a.purge)
	route(PathInvalidate, http.MethodPost, a.invalidate)
	route(PathCleanup, http.MethodPost, a.cleanup)
	route(PathBlobs, http.MethodGet, a.blobs)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		fail(w, http.StatusNotFound, fmt.Sprintf("no admin endpoint %s %s", r.Method, r.URL.Path))
	})
	return mux
}

// Guard is what every endpoint of the admin API goes through before its
// handler: the one method it takes (a GET also answers HEAD), the checks of
// fromATool, and a JSON body on a POST. It is exported for the endpoints of
// the auth step (package authapi), which live outside this package because
// they call authz, which imports it; one set of guards is written once.
func Guard(cfg *config.Config, path, method string, h http.HandlerFunc) http.Handler {
	a := api{cfg: cfg}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != method && !(method == http.MethodGet && r.Method == http.MethodHead) {
			w.Header().Set("Allow", method)
			fail(w, http.StatusMethodNotAllowed, fmt.Sprintf("%s takes %s", path, method))
			return
		}
		if !a.fromATool(w, r) {
			return
		}
		if method == http.MethodPost && !jsonBody(w, r) {
			return
		}
		h(w, r)
	})
}

// api is the JSON front of the service.
type api struct {
	svc Service
	cfg *config.Config
}

// fromATool reports whether a request came from a program rather than from a
// page in the operator's browser, and answers the caller itself when it did
// not.
//
// Loopback is the credential against the network (spec §11.1); it is no
// credential at all against a web page the operator has open, which can send
// a request to 127.0.0.1 without ever reading the answer. It guards every
// request, the GETs included: /objects?walk=1 and /search?walk=1 change
// nothing, but they read every sidecar in the store, and a page that cannot
// read the answer does not have to in order to cost an instance that. Two
// cheap checks close the door:
//
//   - Origin and Sec-Fetch-Site say a page sent it. `curl` and the admin
//     client send neither; a browser sends both, and "same-origin"/"none" is
//     this listener itself, not somebody else's tab.
//   - Host must name this listener. A page at http://evil.example:8081/ whose
//     name has been re-resolved to 127.0.0.1 (DNS rebinding) is same-origin to
//     the browser: it sends "same-origin", no Origin, and application/json
//     needs no preflight there, so the two checks above all pass. Its Host
//     header still says evil.example, and `curl` and the client send
//     127.0.0.1 or localhost.
//
// The body's content type is checked separately, for POSTs only (jsonBody).
func (a api) fromATool(w http.ResponseWriter, r *http.Request) bool {
	switch site := r.Header.Get("Sec-Fetch-Site"); site {
	case "", "none", "same-origin":
	default:
		fail(w, http.StatusForbidden, fmt.Sprintf("a %s request may not use the admin API", site))
		return false
	}
	if origin := r.Header.Get("Origin"); origin != "" {
		fail(w, http.StatusForbidden, "a request that carries an Origin may not use the admin API")
		return false
	}
	if !a.thisListener(r.Host) {
		fail(w, http.StatusForbidden,
			fmt.Sprintf("the admin API answers on loopback; %q is not one of its names", r.Host))
		return false
	}
	return true
}

// thisListener reports whether a Host header names this listener: a loopback
// address, "localhost", or the host `admin_listen` was configured with, since
// an operator who binds the listener to a name reaches it by that name.
func (a api) thisListener(host string) bool {
	name := hostOf(host)
	if name == "" {
		return false
	}
	if strings.EqualFold(name, "localhost") {
		return true
	}
	if ip := net.ParseIP(name); ip != nil {
		return ip.IsLoopback()
	}
	if a.cfg == nil {
		return false
	}
	configured := hostOf(a.cfg.AdminListen)
	return configured != "" && strings.EqualFold(name, configured)
}

// hostOf is the host part of an authority, without its port and without the
// brackets of an IPv6 literal.
func hostOf(authority string) string {
	if h, _, err := net.SplitHostPort(authority); err == nil {
		authority = h
	}
	return strings.Trim(authority, "[]")
}

// jsonBody reports whether a POST carries the one content type this API
// accepts. A form, a plain text body and a multipart body are the three types
// a page can send without a preflight; anything else forces an OPTIONS this
// multiplexer never answers with the headers a browser needs, so the POST is
// never sent at all.
func jsonBody(w http.ResponseWriter, r *http.Request) bool {
	ct := r.Header.Get("Content-Type")
	if mediaType, _, err := mime.ParseMediaType(ct); err != nil || mediaType != "application/json" {
		fail(w, http.StatusUnsupportedMediaType,
			fmt.Sprintf("this endpoint takes application/json, not %q", ct))
		return false
	}
	return true
}

// objects is GET /objects: Service.Objects.
func (a api) objects(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, err := limitOf(q.Get("limit"))
	if err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	res, err := a.svc.Objects(r.Context(), ObjectsQuery{
		Repo: q.Get("repo"), Upstream: q.Get("upstream"), Glob: q.Get("glob"), Limit: limit, Walk: walkAsked(r),
	})
	if err != nil {
		failErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// search is GET /search: Service.Search, a substring of a key or a package
// name.
func (a api) search(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, err := limitOf(q.Get("limit"))
	if err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	res, err := a.svc.Search(r.Context(), q.Get("q"), limit, walkAsked(r))
	if err != nil {
		failErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// purge is POST /purge: Service.Purge. A purge that stopped half way answers
// with what it had already deleted.
func (a api) purge(w http.ResponseWriter, r *http.Request) {
	var req PurgeRequest
	if !decode(w, r, &req) {
		return
	}
	req.Walk = walkAsked(r)
	res, err := a.svc.Purge(r.Context(), req)
	if err != nil {
		failPurge(w, res, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// invalidate is POST /invalidate: Service.Invalidate.
func (a api) invalidate(w http.ResponseWriter, r *http.Request) {
	var req InvalidateRequest
	if !decode(w, r, &req) {
		return
	}
	req.Walk = walkAsked(r)
	res, err := a.svc.Invalidate(r.Context(), req)
	if err != nil {
		failErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// cleanup is POST /cleanup: Service.Cleanup, recorded as the admin's.
func (a api) cleanup(w http.ResponseWriter, r *http.Request) {
	res, err := a.svc.Cleanup(r.Context(), "admin")
	if err != nil {
		failErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// walkAsked reports whether the caller accepted a walk of the store in place
// of the index.
func walkAsked(r *http.Request) bool {
	switch r.URL.Query().Get("walk") {
	case "1", "true", "yes":
		return true
	}
	return false
}

func limitOf(s string) (int, error) {
	if s == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("limit %q is not a number of rows (0 means no limit)", s)
	}
	return n, nil
}

// Decode, WriteJSON and Fail are decode, writeJSON and fail for the
// endpoints outside this package (see Guard), so that every answer of the
// admin API has one shape.
func Decode(w http.ResponseWriter, r *http.Request, v any) bool { return decode(w, r, v) }
func WriteJSON(w http.ResponseWriter, status int, v any)        { writeJSON(w, status, v) }
func Fail(w http.ResponseWriter, status int, msg string)        { fail(w, status, msg) }

// decode reads a JSON body. A body that is not JSON is the caller's mistake,
// and unknown fields are refused: a purge whose "glob" was spelled "pattern"
// must fail, not delete a whole repo.
func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		fail(w, http.StatusBadRequest, "the request body is not the expected JSON: "+err.Error())
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		// Nothing honest is left to send; the client sees a 500 with a body
		// it can still parse.
		b, status = []byte(`{"error":"the answer could not be rendered"}`), http.StatusInternalServerError
	}
	b = append(b, '\n')
	h := w.Header()
	h.Set("Content-Type", "application/json; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	w.Write(b)
}

func fail(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, errorDoc{Error: msg})
}

// failErr answers a service error with the status and the sentence of
// answerOf.
func failErr(w http.ResponseWriter, err error) {
	status, msg := answerOf(err)
	writeJSON(w, status, errorDoc{Error: msg})
}

// failPurge is failErr with what the purge had already deleted, so that an
// operator whose purge stopped half way knows how much is gone.
func failPurge(w http.ResponseWriter, res PurgeResult, err error) {
	status, msg := answerOf(err)
	writeJSON(w, status, errorDoc{Error: msg, Deleted: res.Deleted, Bytes: res.Bytes})
}

// answerOf maps a service error onto the status and the message the API has
// always answered with. A mistake in the request is 400 with the sentence
// alone, since the client adds "admin: " once of its own; "the index is not
// ready" and a piece the instance lacks are 503, the conditions a caller can
// do something about (retry, or walk); anything else is 500 with the whole
// error.
func answerOf(err error) (int, string) {
	switch {
	case errors.Is(err, ErrInvalid):
		return http.StatusBadRequest, strings.TrimPrefix(err.Error(), ErrInvalid.Error()+": ")
	case errors.Is(err, ErrUnavailable):
		return http.StatusServiceUnavailable, strings.TrimPrefix(err.Error(), ErrUnavailable.Error()+": ")
	case errors.Is(err, ErrIndexNotReady):
		return http.StatusServiceUnavailable, err.Error()
	}
	return http.StatusInternalServerError, err.Error()
}
