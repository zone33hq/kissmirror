// Package admin is the administrative surface of spec §11.2: the JSON API on
// the loopback listener, and the client `kissmirror admin` speaks to it with.
//
// # Why there is no authentication
//
// There is none in step 1, which is exactly why the listener binds to
// loopback (spec §11.1): reaching it is the credential. Binding it elsewhere
// is warned about at start, by whoever starts the listener — this package
// answers whoever reaches it.
//
// # Why the index may refuse
//
// Purging and invalidating enumerate objects, and the index is the only cheap
// enumeration. While it is being rebuilt it does not describe the store, so a
// purge run against it would quietly delete a fraction of what was asked for
// and report success. Such a request is refused with 503 instead; ?walk=1
// asks for the honest, slow answer — a walk of the store itself — for an
// operator who cannot wait (ruling 2).
package admin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/glob"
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

// Deps are what the handler is built from. Everything may be nil: the
// endpoints that need a missing piece answer 503, which is what an operator
// reaching an instance that is still starting should see.
type Deps struct {
	Config *config.Config
	Store  store.Store
	Index  Index
	Engine Engine
	// Status is the dashboard's /_status handler, mounted at /status so that
	// the two documents can never drift apart (spec §11.2).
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
}

// PurgeRequest is the body of POST /purge. Exactly one of Glob and All says
// what to delete: "everything" is spelled out, so that a missing pattern
// cannot empty a repo by accident.
type PurgeRequest struct {
	Repo     string `json:"repo"`
	Glob     string `json:"glob,omitempty"`
	All      bool   `json:"all,omitempty"`
	Upstream string `json:"upstream,omitempty"`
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

// InvalidateRequest is the body of POST /invalidate. An empty glob is every
// object of the repo: invalidating keeps the bytes, so there is nothing to
// lose by asking for too much.
type InvalidateRequest struct {
	Repo     string `json:"repo"`
	Glob     string `json:"glob,omitempty"`
	Upstream string `json:"upstream,omitempty"`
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
type errorDoc struct {
	Error string `json:"error"`
}

// Paths of the six endpoints (spec §11.2). They are constants because the
// client and the tests name them too.
const (
	PathStatus     = "/status"
	PathObjects    = "/objects"
	PathSearch     = "/search"
	PathPurge      = "/purge"
	PathInvalidate = "/invalidate"
	PathCleanup    = "/cleanup"
)

// Handler is the whole admin API. Every answer is JSON, an unknown path and a
// wrong method included: `kissmirror admin` parses whatever comes back, and a
// plain-text 405 from the multiplexer would read as a broken connection.
//
// The methods are checked here rather than through the multiplexer's own
// method patterns for the same reason.
func Handler(d Deps) http.Handler {
	if d.Logger == nil {
		d.Logger = slog.New(slog.DiscardHandler)
	}
	mux := http.NewServeMux()
	route := func(path, method string, h func(http.ResponseWriter, *http.Request)) {
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			if r.Method != method && !(method == http.MethodGet && r.Method == http.MethodHead) {
				w.Header().Set("Allow", method)
				fail(w, http.StatusMethodNotAllowed, fmt.Sprintf("%s takes %s", path, method))
				return
			}
			if method == http.MethodPost && !fromATool(w, r) {
				return
			}
			h(w, r)
		})
	}
	route(PathStatus, http.MethodGet, func(w http.ResponseWriter, r *http.Request) {
		if d.Status == nil {
			fail(w, http.StatusServiceUnavailable, "this instance has no status document")
			return
		}
		d.Status.ServeHTTP(w, r)
	})
	route(PathObjects, http.MethodGet, d.objects)
	route(PathSearch, http.MethodGet, d.search)
	route(PathPurge, http.MethodPost, d.purge)
	route(PathInvalidate, http.MethodPost, d.invalidate)
	route(PathCleanup, http.MethodPost, d.cleanup)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		fail(w, http.StatusNotFound, fmt.Sprintf("no admin endpoint %s %s", r.Method, r.URL.Path))
	})
	return mux
}

// fromATool reports whether a POST came from a program rather than from a
// page in the operator's browser, and answers the caller itself when it did
// not.
//
// Loopback is the credential against the network (spec §11.1); it is no
// credential at all against a web page the operator has open, which can send
// a cross-origin POST to 127.0.0.1 without ever reading the answer. Two
// cheap checks close that:
//
//   - a body must be application/json. A form, a plain text body and a
//     multipart body are the three types a page can send without a preflight;
//     anything else forces an OPTIONS this multiplexer never answers with the
//     headers a browser needs, so the POST is never sent.
//   - Origin and Sec-Fetch-Site say a page sent it. `curl` and the admin
//     client send neither; a browser sends both, and "same-origin"/"none" is
//     the dashboard's own listener, not somebody else's tab.
func fromATool(w http.ResponseWriter, r *http.Request) bool {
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
	ct := r.Header.Get("Content-Type")
	if mediaType, _, err := mime.ParseMediaType(ct); err != nil || mediaType != "application/json" {
		fail(w, http.StatusUnsupportedMediaType,
			fmt.Sprintf("this endpoint takes application/json, not %q", ct))
		return false
	}
	return true
}

// objects is GET /objects: the index's List, or a walk of the store.
func (d Deps) objects(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	repo := q.Get("repo")
	if repo == "" {
		fail(w, http.StatusBadRequest, "repo is required")
		return
	}
	limit, err := limitOf(q.Get("limit"))
	if err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	rows, source, err := d.rows(r.Context(), walkAsked(r), repo, q.Get("upstream"), q.Get("glob"), limit)
	if err != nil {
		failErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, objectsResult(source, rows))
}

// search is GET /search: a substring of a key or a package name.
func (d Deps) search(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	text := q.Get("q")
	if text == "" {
		fail(w, http.StatusBadRequest, "q is required")
		return
	}
	limit, err := limitOf(q.Get("limit"))
	if err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	if walkAsked(r) || !d.indexReady() {
		if !walkAsked(r) {
			failErr(w, ErrIndexNotReady)
			return
		}
		rows, err := d.walk(r.Context(), "", "", "", 0)
		if err != nil {
			failErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, objectsResult("store", matching(rows, text, limit)))
		return
	}
	rows, err := d.Index.Search(text, limit)
	if err != nil {
		failErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, objectsResult("index", rows))
}

// purge deletes objects, their sidecars and their rows. A repo that is no
// longer configured has no engine — nothing serves it — so its objects are
// deleted through the store and the index directly (spec §11.2).
func (d Deps) purge(w http.ResponseWriter, r *http.Request) {
	var req PurgeRequest
	if !decode(w, r, &req) {
		return
	}
	switch {
	case req.Repo == "":
		fail(w, http.StatusBadRequest, "repo is required")
		return
	case req.All && req.Glob != "":
		fail(w, http.StatusBadRequest, "give a glob or all, not both")
		return
	case !req.All && req.Glob == "":
		fail(w, http.StatusBadRequest, "give a glob, or all to purge the whole repo")
		return
	}
	pattern := req.Glob
	if req.All {
		pattern = ""
	}
	rows, source, err := d.rows(r.Context(), walkAsked(r), req.Repo, req.Upstream, pattern, 0)
	if err != nil {
		failErr(w, err)
		return
	}

	configured := d.Engine != nil && d.Engine.Repo(req.Repo) != nil
	result := PurgeResult{Source: source, Configured: configured}
	for _, row := range rows {
		id := store.ID{Repo: row.Repo, Upstream: row.Upstream, Key: row.Key}
		if err := d.delete(r.Context(), id, configured); err != nil {
			d.Logger.Error("a purge could not delete an object", "object", id.String(), "err", err)
			failErr(w, fmt.Errorf("admin: purge %s: %w", id, err))
			return
		}
		result.Deleted++
		result.Bytes += row.Size
	}
	d.Logger.Info("purge", "repo", req.Repo, "glob", pattern, "all", req.All,
		"upstream", req.Upstream, "deleted", result.Deleted, "bytes", result.Bytes, "source", source)
	writeJSON(w, http.StatusOK, result)
}

// delete removes one object. Through the engine when the repo is configured,
// so that the deletion takes the object's lock and never races a commit; and
// through the store and the index for a repo nothing serves any more, where
// there is no lock to take because there is no traffic.
func (d Deps) delete(ctx context.Context, id store.ID, configured bool) error {
	if configured {
		return d.Engine.Delete(ctx, id)
	}
	if d.Store == nil {
		return errors.New("admin: this instance has no store")
	}
	if err := d.Store.Delete(ctx, id); err != nil {
		return err
	}
	if d.Index != nil {
		// A row that outlives its object is what reconcile removes anyway;
		// failing the purge over it would leave the operator unsure whether
		// the bytes went.
		if err := d.Index.Delete(id.Repo, id.Upstream, id.Key); err != nil {
			d.Logger.Warn("the object was deleted but its index row was not", "object", id.String(), "err", err)
		}
	}
	return nil
}

// invalidate zeroes checked_at in the matching sidecars, so that the next
// request revalidates; the copy is kept for outages (spec §11.2).
func (d Deps) invalidate(w http.ResponseWriter, r *http.Request) {
	var req InvalidateRequest
	if !decode(w, r, &req) {
		return
	}
	if req.Repo == "" {
		fail(w, http.StatusBadRequest, "repo is required")
		return
	}
	if d.Engine == nil || d.Engine.Repo(req.Repo) == nil {
		// Only the engine can invalidate, and it only knows configured repos.
		// A repo nobody serves has nothing to revalidate against: purge it.
		fail(w, http.StatusBadRequest, fmt.Sprintf("repo %q is not configured; there is nothing to revalidate against (purge it instead)", req.Repo))
		return
	}
	rows, source, err := d.rows(r.Context(), walkAsked(r), req.Repo, req.Upstream, req.Glob, 0)
	if err != nil {
		failErr(w, err)
		return
	}
	result := InvalidateResult{Source: source}
	for _, row := range rows {
		id := store.ID{Repo: row.Repo, Upstream: row.Upstream, Key: row.Key}
		if err := d.Engine.Invalidate(r.Context(), id); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				// The object went between the listing and the rewrite: the
				// next request fetches it, which is what was asked for.
				continue
			}
			failErr(w, fmt.Errorf("admin: invalidate %s: %w", id, err))
			return
		}
		result.Invalidated++
	}
	d.Logger.Info("invalidate", "repo", req.Repo, "glob", req.Glob, "upstream", req.Upstream,
		"invalidated", result.Invalidated, "source", source)
	writeJSON(w, http.StatusOK, result)
}

// cleanup runs one pass now and reports what it deleted.
//
// The index is asked first, and with the same sentence as everywhere else: a
// pass run against an index that does not describe the store would evict by
// what it happens to hold, and the operator must see the 503 that says "retry"
// rather than a 500 that says nothing. The wiring maps the workers' own
// sentinel onto ErrIndexNotReady too, for the pass that becomes unready
// between this check and the call.
func (d Deps) cleanup(w http.ResponseWriter, r *http.Request) {
	if d.Cleanup == nil {
		fail(w, http.StatusServiceUnavailable, "this instance runs no cleanup")
		return
	}
	if !d.indexReady() {
		failErr(w, ErrIndexNotReady)
		return
	}
	report, err := d.Cleanup(r.Context(), "admin")
	if err != nil {
		failErr(w, err)
		return
	}
	b, err := json.Marshal(report)
	if err != nil {
		failErr(w, fmt.Errorf("admin: the cleanup report could not be rendered: %w", err))
		return
	}
	writeJSON(w, http.StatusOK, CleanupResult{Cleanup: b})
}

// ErrIndexNotReady is the 503 of ruling 2. It is exported because the pieces
// this package calls out to have their own "not ready" error — the workers'
// cleanup does — and the wiring maps theirs onto this one, so that every
// endpoint answers the same status and the same sentence.
var ErrIndexNotReady = errors.New("the index is being rebuilt, so it does not describe the store yet; retry, or pass walk=1 to walk the store instead")

func (d Deps) indexReady() bool { return d.Index != nil && d.Index.Ready() }

// rows enumerates the objects a request is about, from the index or — when
// the index cannot be believed and the caller accepted the cost — from a walk
// of the store.
func (d Deps) rows(ctx context.Context, walk bool, repo, upstream, pattern string, limit int) ([]index.Row, string, error) {
	if walk {
		rows, err := d.walk(ctx, repo, upstream, pattern, limit)
		return rows, "store", err
	}
	if !d.indexReady() {
		return nil, "", ErrIndexNotReady
	}
	rows, err := d.Index.List(repo, upstream, pattern, limit)
	return rows, "index", err
}

// walk enumerates the store itself: every complete, described object, which
// is the truth the index is a cache of (spec §2).
func (d Deps) walk(ctx context.Context, repo, upstream, pattern string, limit int) ([]index.Row, error) {
	if d.Store == nil {
		return nil, errors.New("admin: this instance has no store")
	}
	var out []index.Row
	err := d.Store.Walk(ctx, func(m *store.Meta) error {
		switch {
		case repo != "" && m.Repo != repo,
			upstream != "" && m.Upstream != upstream,
			pattern != "" && !glob.Match(pattern, m.Key):
			return nil
		}
		out = append(out, index.RowFromMeta(m, time.Time{}))
		if limit > 0 && len(out) >= limit {
			return errEnough
		}
		return nil
	})
	if err != nil && !errors.Is(err, errEnough) {
		return nil, err
	}
	return out, nil
}

// errEnough stops a walk that has found what it was asked for.
var errEnough = errors.New("admin: enough")

// matching is the walk's substring search: what Index.Search does in SQL.
func matching(rows []index.Row, text string, limit int) []index.Row {
	needle := strings.ToLower(text)
	var out []index.Row
	for _, r := range rows {
		if !strings.Contains(strings.ToLower(r.Key), needle) && !strings.Contains(strings.ToLower(r.Name), needle) {
			continue
		}
		out = append(out, r)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out
}

func objectsResult(source string, rows []index.Row) ObjectsResult {
	res := ObjectsResult{Source: source, Count: len(rows), Objects: make([]Object, 0, len(rows))}
	for _, r := range rows {
		o := Object{
			Repo: r.Repo, Upstream: r.Upstream, Key: r.Key, Kind: r.Kind, Name: r.Name,
			Size: r.Size, SHA256: r.SHA256, FetchedAt: r.FetchedAt.UTC(), Hits: r.Hits,
		}
		if !r.LastAccess.IsZero() {
			at := r.LastAccess.UTC()
			o.LastAccess = &at
		}
		res.Objects = append(res.Objects, o)
	}
	return res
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

// failErr maps an error onto a status: "the index is not ready" is the one
// condition a caller can do something about, so it keeps its own code.
func failErr(w http.ResponseWriter, err error) {
	if errors.Is(err, ErrIndexNotReady) {
		fail(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	fail(w, http.StatusInternalServerError, err.Error())
}
