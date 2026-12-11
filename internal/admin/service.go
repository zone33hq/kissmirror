package admin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/zone33hq/kissmirror/internal/glob"
	"github.com/zone33hq/kissmirror/internal/index"
	"github.com/zone33hq/kissmirror/internal/store"
)

// Service is the one implementation of the admin operations that both the
// loopback API and the admin web UI call (step-3 spec §7), so that a purge
// from a browser and a purge from the CLI are one code path. The API's
// handlers are wrappers over it; the UI calls it directly.
//
// Every method answers ErrIndexNotReady while the index is rebuilding unless
// the query asks for a walk of the store, and wraps ErrInvalid for a request
// the API would answer 400. Results are the API's own documents.
type Service interface {
	// Ready reports whether the index describes the store.
	Ready() bool
	Objects(ctx context.Context, q ObjectsQuery) (ObjectsResult, error)
	Search(ctx context.Context, text string, limit int, walk bool) (ObjectsResult, error)
	Blobs(ctx context.Context, afterHex string, limit int, walk bool) (BlobsResult, error)
	Purge(ctx context.Context, req PurgeRequest) (PurgeResult, error)
	Invalidate(ctx context.Context, req InvalidateRequest) (InvalidateResult, error)
	Cleanup(ctx context.Context, reason string) (CleanupResult, error)
}

// ErrInvalid is wrapped by every error the API answers with 400: a missing
// repo, a bad glob, a limit out of range, Keys together with Glob or All.
var ErrInvalid = errors.New("admin: invalid request")

// ErrIndexNotReady is the 503 of a question asked of the index while it is
// being rebuilt. It is exported because the pieces this package calls out to
// have their own "not ready" error (the workers' cleanup does), and the
// wiring maps theirs onto this one, so that every endpoint answers the same
// status and the same sentence.
//
// Its text carries no "admin: " prefix, alone among this package's errors, on
// purpose: it is not a message about a failure inside this package but the
// body an operator reads out of `kissmirror admin`, and the client prefixes
// it once when it turns the answer back into an error.
var ErrIndexNotReady = errors.New("the index is being rebuilt, so it does not describe the store yet; retry, or pass walk=1 to walk the store instead")

// ErrUnavailable is wrapped by the error of an operation this instance has no
// piece for: a cleanup with no cleanup worker. The API answers it 503, like
// the index that is not ready, because it is a state of the instance and not
// a mistake of the caller. It is exported so that the admin UI answers it
// with the same status (step-3 spec §7: one service, two fronts).
var ErrUnavailable = errors.New("admin: unavailable")

// RefuseHosted is the refusal of a purge or an invalidate of a hosted repo, op
// being "purge" or "invalidate": a hosted object is an original, deleted only
// by an audited DELETE that leaves a tombstone, or by retention (hosted spec
// §2, §9), and has no upstream to revalidate against. It wraps ErrInvalid, so
// the API, the admin UI, the CLI and MCP answer it 400 with its sentence. authz
// refuses it before it audits the operation; this package refuses it again for
// any other caller.
func RefuseHosted(op, repo string) error {
	if op == "invalidate" {
		return invalid("repo %s is hosted: its objects are originals with no upstream to revalidate against", repo)
	}
	return invalid("repo %s is hosted: delete with DELETE /%s/<path> (the delete level), which leaves a tombstone", repo, repo)
}

// RefuseTunnel is the refusal of a purge or an invalidate of a tunnel repo
// (tunnel spec §6.3): it relays connections and holds no object. It wraps
// ErrInvalid like RefuseHosted, and authz refuses it before it audits the
// operation.
func RefuseTunnel(op, repo string) error {
	return invalid("%s does not apply to tunnel repo %s: it holds no object", op, repo)
}

// tunnel reports whether a repo is configured as a tunnel repo.
func (o *Operations) tunnel(repo string) bool {
	if o.d.Engine == nil {
		return false
	}
	r := o.d.Engine.Repo(repo)
	return r != nil && r.Tunnel()
}

// hosted reports whether a repo is configured as a hosted one.
func (o *Operations) hosted(repo string) bool {
	if o.d.Engine == nil {
		return false
	}
	r := o.d.Engine.Repo(repo)
	return r != nil && r.Hosted()
}

// invalid is an ErrInvalid with the sentence the API sends after its prefix.
func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, args...))
}

// Operations is the Service of a running instance: its own store, index,
// engine and cleanup worker, as Deps gives them. It holds nothing between
// two calls, so one value serves the API and the UI at once, and a purge from
// either takes the same locks through the same engine.
type Operations struct {
	d Deps
}

var _ Service = (*Operations)(nil)

// NewService builds the service from the instance's pieces. Deps.Status is
// not read: the status document is the dashboard's handler, which the API
// mounts as it is (spec §11.2) and the UI renders from the dashboard itself.
// Any piece may be nil, as for Handler: an operation that needs it fails with
// the sentence the API has always answered.
func NewService(d Deps) *Operations {
	if d.Logger == nil {
		d.Logger = slog.New(slog.DiscardHandler)
	}
	return &Operations{d: d}
}

// Ready reports whether the index describes the store.
func (o *Operations) Ready() bool { return o.d.Index != nil && o.d.Index.Ready() }

// Objects lists the cached objects of one repo, from the index or, when the
// query asks for it, from a walk of the store.
func (o *Operations) Objects(ctx context.Context, q ObjectsQuery) (ObjectsResult, error) {
	if q.Repo == "" {
		return ObjectsResult{}, invalid("repo is required")
	}
	if err := checkLimit(q.Limit); err != nil {
		return ObjectsResult{}, err
	}
	rows, source, err := o.rows(ctx, q.Walk, selection{repo: q.Repo, upstream: q.Upstream, glob: q.Glob}, q.Limit)
	if err != nil {
		return ObjectsResult{}, err
	}
	return objectsResult(source, rows), nil
}

// Search finds the objects whose key or package name contains text, whatever
// the case.
func (o *Operations) Search(ctx context.Context, text string, limit int, walk bool) (ObjectsResult, error) {
	if text == "" {
		return ObjectsResult{}, invalid("q is required")
	}
	if err := checkLimit(limit); err != nil {
		return ObjectsResult{}, err
	}
	if walk {
		// The substring test runs inside the walk, so that limit stops it: a
		// filter applied afterwards would read the whole store however few
		// rows the caller asked for.
		needle := strings.ToLower(text)
		rows, err := o.walk(ctx, func(m *store.Meta) bool { return matches(m, needle) }, limit)
		if err != nil {
			return ObjectsResult{}, err
		}
		return objectsResult("store", rows), nil
	}
	if !o.Ready() {
		return ObjectsResult{}, ErrIndexNotReady
	}
	rows, err := o.d.Index.Search(text, limit)
	if err != nil {
		return ObjectsResult{}, err
	}
	return objectsResult("index", rows), nil
}

// Purge deletes objects, their sidecars and their rows. A repo that is no
// longer configured has no engine, since nothing serves it, so its objects
// are deleted through the store and the index directly (spec §11.2).
//
// A purge that stops half way returns what it had already deleted beside the
// error. Purging is idempotent (the store forgives a delete of what is not
// there), so the operator can simply run it again; they still have to be told
// how much is already gone rather than only that one object could not go.
func (o *Operations) Purge(ctx context.Context, req PurgeRequest) (PurgeResult, error) {
	switch {
	case req.Repo == "":
		return PurgeResult{}, invalid("repo is required")
	case len(req.Keys) > 0 && (req.Glob != "" || req.All):
		return PurgeResult{}, invalid("give keys, a glob or all, only one of them")
	case req.All && req.Glob != "":
		return PurgeResult{}, invalid("give a glob or all, not both")
	case !req.All && req.Glob == "" && len(req.Keys) == 0:
		return PurgeResult{}, invalid("give a glob, or all to purge the whole repo")
	case o.hosted(req.Repo):
		return PurgeResult{}, RefuseHosted("purge", req.Repo)
	case o.tunnel(req.Repo):
		return PurgeResult{}, RefuseTunnel("purge", req.Repo)
	}
	keys, err := keySet(req.Keys)
	if err != nil {
		return PurgeResult{}, err
	}
	sel := selection{repo: req.Repo, upstream: req.Upstream, glob: req.Glob, keys: keys}
	if req.All {
		sel.glob = ""
	}
	rows, source, err := o.rows(ctx, req.Walk, sel, 0)
	if err != nil {
		return PurgeResult{}, err
	}

	// A hosted row in a repo that is no longer configured as hosted (taken
	// out of the configuration, or turned into a proxy) is still an
	// original: the purge refuses the whole selection before deleting
	// anything, rather than delete around it (hosted spec §2).
	for _, row := range rows {
		if row.Upstream == store.HostedUpstream {
			return PurgeResult{Source: source}, invalid("repo %s holds hosted objects (%s), which a purge never deletes: "+
				"configure it as a hosted repo again and delete with DELETE /%s/<path>", req.Repo, row.Key, req.Repo)
		}
	}
	configured := o.d.Engine != nil && o.d.Engine.Repo(req.Repo) != nil
	result := PurgeResult{Source: source, Configured: configured}
	for _, row := range rows {
		// The admin listener closes first at a shutdown, and the store and the
		// index close behind it: a purge that kept deleting would remove files
		// after the data directory's lock was released and fail every row
		// delete. What is already gone is reported with the error.
		if err := ctx.Err(); err != nil {
			return result, fmt.Errorf("admin: purge: %w", err)
		}
		id := store.ID{Repo: row.Repo, Upstream: row.Upstream, Key: row.Key}
		if err := o.delete(ctx, id, configured); err != nil {
			o.d.Logger.Error("a purge could not delete an object", "object", id.String(), "err", err)
			return result, fmt.Errorf("admin: purge %s: %w", id, err)
		}
		result.Deleted++
		result.Bytes += row.Size
	}
	o.d.Logger.Info("purge", "repo", req.Repo, "glob", sel.glob, "all", req.All, "keys", len(keys),
		"upstream", req.Upstream, "deleted", result.Deleted, "bytes", result.Bytes, "source", source)
	return result, nil
}

// delete removes one object. Through the engine when the repo is configured,
// so that the deletion takes the object's lock and never races a commit; and
// through the store and the index for a repo nothing serves any more, where
// there is no lock to take because there is no traffic.
func (o *Operations) delete(ctx context.Context, id store.ID, configured bool) error {
	if configured {
		return o.d.Engine.Delete(ctx, id)
	}
	if o.d.Store == nil {
		return errors.New("admin: this instance has no store")
	}
	if err := o.d.Store.Delete(ctx, id); err != nil {
		return err
	}
	if o.d.Index != nil {
		// A row that outlives its object is what reconcile removes anyway;
		// failing the purge over it would leave the operator unsure whether
		// the bytes went.
		if err := o.d.Index.Delete(id.Repo, id.Upstream, id.Key); err != nil {
			o.d.Logger.Warn("the object was deleted but its index row was not", "object", id.String(), "err", err)
		}
	}
	return nil
}

// Invalidate zeroes checked_at in the matching sidecars, so that the next
// request revalidates; the copy is kept for outages (spec §11.2). An empty
// glob with no keys is every object of the repo: invalidating keeps the
// bytes, so there is nothing to lose by asking for too much.
func (o *Operations) Invalidate(ctx context.Context, req InvalidateRequest) (InvalidateResult, error) {
	switch {
	case req.Repo == "":
		return InvalidateResult{}, invalid("repo is required")
	case len(req.Keys) > 0 && req.Glob != "":
		return InvalidateResult{}, invalid("give keys or a glob, not both")
	case o.hosted(req.Repo):
		return InvalidateResult{}, RefuseHosted("invalidate", req.Repo)
	case o.tunnel(req.Repo):
		return InvalidateResult{}, RefuseTunnel("invalidate", req.Repo)
	}
	keys, err := keySet(req.Keys)
	if err != nil {
		return InvalidateResult{}, err
	}
	if o.d.Engine == nil || o.d.Engine.Repo(req.Repo) == nil {
		// Only the engine can invalidate, and it only knows configured repos.
		// A repo nobody serves has nothing to revalidate against: purge it.
		return InvalidateResult{}, invalid("repo %q is not configured; there is nothing to revalidate against (purge it instead)", req.Repo)
	}
	sel := selection{repo: req.Repo, upstream: req.Upstream, glob: req.Glob, keys: keys}
	rows, source, err := o.rows(ctx, req.Walk, sel, 0)
	if err != nil {
		return InvalidateResult{}, err
	}
	result := InvalidateResult{Source: source}
	for _, row := range rows {
		// As in Purge: the socket closes before the index and the store do.
		// Nothing is lost by stopping, since an object that was not
		// invalidated is simply not revalidated yet, so the API sends no
		// partial count; the result returned beside the error is the count so
		// far.
		if err := ctx.Err(); err != nil {
			return result, fmt.Errorf("admin: invalidate: %w", err)
		}
		id := store.ID{Repo: row.Repo, Upstream: row.Upstream, Key: row.Key}
		if err := o.d.Engine.Invalidate(ctx, id); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				// The object went between the listing and the rewrite: the
				// next request fetches it, which is what was asked for.
				continue
			}
			return result, fmt.Errorf("admin: invalidate %s: %w", id, err)
		}
		result.Invalidated++
	}
	o.d.Logger.Info("invalidate", "repo", req.Repo, "glob", req.Glob, "keys", len(keys), "upstream", req.Upstream,
		"invalidated", result.Invalidated, "source", source)
	return result, nil
}

// Cleanup runs one pass now and reports what it deleted. reason is what the
// workers record for the pass: the API passes "admin".
//
// The index is asked first, and with the same sentence as everywhere else: a
// pass run against an index that does not describe the store would evict by
// what it happens to hold, and the operator must see the 503 that says "retry"
// rather than a 500 that says nothing. The wiring maps the workers' own
// sentinel onto ErrIndexNotReady too, for the pass that becomes unready
// between this check and the call.
func (o *Operations) Cleanup(ctx context.Context, reason string) (CleanupResult, error) {
	if o.d.Cleanup == nil {
		return CleanupResult{}, fmt.Errorf("%w: this instance runs no cleanup", ErrUnavailable)
	}
	if !o.Ready() {
		return CleanupResult{}, ErrIndexNotReady
	}
	report, err := o.d.Cleanup(ctx, reason)
	if err != nil {
		return CleanupResult{}, err
	}
	b, err := json.Marshal(report)
	if err != nil {
		return CleanupResult{}, fmt.Errorf("admin: the cleanup report could not be rendered: %w", err)
	}
	return CleanupResult{Cleanup: b}, nil
}

// checkLimit refuses a negative limit; 0 means no limit, as in the API.
func checkLimit(n int) error {
	if n < 0 {
		return invalid("limit %d is not a number of rows (0 means no limit)", n)
	}
	return nil
}

// selection is what a listing, a purge or an invalidation is about: a repo,
// an upstream (empty for every one), a glob (empty for every key) and, for
// the UI's checkboxes, a set of exact keys (nil for none).
type selection struct {
	repo, upstream, glob string
	keys                 map[string]bool
}

// keySet turns Keys into the set a selection holds, nil when there are none.
// An empty key is refused: it names no object, and a set that silently held
// one would purge less than the operator ticked without a word.
func keySet(keys []string) (map[string]bool, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	set := make(map[string]bool, len(keys))
	for _, k := range keys {
		if k == "" {
			return nil, invalid("keys: an empty key names no object")
		}
		set[k] = true
	}
	return set, nil
}

// holds is the walk's form of what Index.List selects in SQL, plus the exact
// keys.
func (s selection) holds(m *store.Meta) bool {
	switch {
	case s.repo != "" && m.Repo != s.repo,
		s.upstream != "" && m.Upstream != s.upstream,
		s.glob != "" && !glob.Match(s.glob, m.Key),
		s.keys != nil && !s.keys[m.Key]:
		return false
	}
	return true
}

// rows enumerates the objects a request is about: from the index, or from a
// walk of the store when the index cannot be believed and the caller accepted
// the cost.
//
// Exact keys are looked for among the rows of a glob that covers them all and
// then tested one by one: a key is never read as a pattern (the one wildcard,
// '*', may be part of a key), and with no upstream given every upstream's
// copy is found, which a lookup by (repo, upstream, key) could only do for
// the upstreams the configuration still names.
func (o *Operations) rows(ctx context.Context, walk bool, sel selection, limit int) ([]index.Row, string, error) {
	if walk {
		rows, err := o.walk(ctx, sel.holds, limit)
		return rows, "store", err
	}
	if !o.Ready() {
		return nil, "", ErrIndexNotReady
	}
	if sel.keys == nil {
		rows, err := o.d.Index.List(sel.repo, sel.upstream, sel.glob, limit)
		return rows, "index", err
	}
	rows, err := o.d.Index.List(sel.repo, sel.upstream, keysPattern(sel.keys), 0)
	if err != nil {
		return nil, "", err
	}
	rows = slices.DeleteFunc(rows, func(r index.Row) bool { return !sel.keys[r.Key] })
	if limit > 0 && len(rows) > limit {
		rows = rows[:limit]
	}
	return rows, "index", nil
}

// keysPattern is a glob that matches every key of the set: their longest
// common prefix followed by '*'. Index.List reads the repo's rows whatever
// the pattern and keeps the ones that match, so the pattern bounds what a
// purge by keys holds in memory rather than what it reads: three keys ticked
// in a listing of dist/ keep the rows under dist/, not the whole repo. The
// prefix stops before a '*', so that the pattern never matches less than the
// keys; the exact test comes after.
func keysPattern(keys map[string]bool) string {
	prefix, first := "", true
	for k := range keys {
		if first {
			prefix, first = k, false
			continue
		}
		n := 0
		for n < len(prefix) && n < len(k) && prefix[n] == k[n] {
			n++
		}
		prefix = prefix[:n]
	}
	if i := strings.IndexByte(prefix, '*'); i >= 0 {
		prefix = prefix[:i]
	}
	return prefix + "*"
}

// walk enumerates the store itself: every complete, described object that
// keep accepts, which is the truth the index is a cache of (spec §2). The
// test is applied inside the callback and the walk stops at limit, so that a
// caller's limit bounds the work and the memory and not only the answer.
func (o *Operations) walk(ctx context.Context, keep func(*store.Meta) bool, limit int) ([]index.Row, error) {
	if o.d.Store == nil {
		return nil, errors.New("admin: this instance has no store")
	}
	var out []index.Row
	err := o.d.Store.Walk(ctx, func(m *store.Meta) error {
		if !keep(m) {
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

// matches is the walk's substring search: what Index.Search does in SQL. The
// needle is already lower case.
func matches(m *store.Meta, needle string) bool {
	return strings.Contains(strings.ToLower(m.Key), needle) ||
		strings.Contains(strings.ToLower(m.Name), needle)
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
