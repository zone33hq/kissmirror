package cache

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/store"
	"github.com/jonhicks/kissmirror/internal/upstream"
)

// LookupRequest names an object that follows the revalidate rule (spec
// §6.2): a pypi project page or a raw file.
type LookupRequest struct {
	Repo        *config.Repo
	Name        string // what pins and the deny list match: a project name, a raw path
	Key         string
	Kind        store.Kind
	Package     string                        // the package name, for the index; empty for raw
	URL         func(*config.Upstream) string // where an upstream keeps the object
	ContentType string                        // used when the upstream sends none

	// Negative is the name the negative cache remembers a "not found" under,
	// Name when empty: a revision of a repo that does not exist says nothing
	// about the repo's other revisions, whose deny and pin name is the same
	// (AI spec §6.1, survey U3). It is what FileRequest's private negative is
	// for a file.
	Negative string
	// The three fields below are honoured by Page and PageFrom, the lookups
	// of a document, and ignored by ServeRevalidated and ServePassthrough.
	//
	// Immutable says that a held copy never changes upstream: it is always
	// fresh, past the ttl and under a forced revalidation alike, and the
	// upstream is never asked about it again (the info of a commit, a tree
	// page under a commit; AI spec §6.1).
	Immutable bool
	// Status, when set, remaps the upstream's status before the lookup acts
	// on it, as imageStatus does for a registry (tag.go): the Hub answers an
	// anonymous request for a repo that does not exist with a 401 that
	// carries no error code, which the hf format reads as a 404 (survey U8).
	// A remap must never produce 200: the body of an error would be committed
	// as the page.
	Status func(status int, h http.Header) int
	// Transform, when set, rewrites a 200 before it is committed: what it
	// returns is what is stored and served, under the ETag, Last-Modified and
	// Content-Type of the header it returns (the upstream's, as a rule, so
	// that the copy is revalidated like any other). A tree page keeps the
	// next page's cursor, which the upstream sends only in Link, this way
	// (survey U11). An error, a nil page or a status other than 200 is an
	// upstream failure: nothing is stored and the last known answer wins.
	Transform func(*upstream.PageResponse) (*upstream.PageResponse, error)

	// fetch, when set, replaces the page request of a flight (flyPage): a tag
	// is revalidated by a HEAD, not by a conditional GET, and its fill
	// commits a manifest before the tag object (tag.go, OCI spec §6.3). What
	// it returns is acted on like a page: a 200 is stored as the object, a
	// 304 bumps checked_at, a 404 or a 410 is "not found", anything else is
	// an upstream failure. Formats never set it.
	fetch func(ctx context.Context, up *config.Upstream, held *store.Meta) (*upstream.PageResponse, error)
}

func (q LookupRequest) id(up *config.Upstream) store.ID {
	return store.ID{Repo: q.Repo.Name, Upstream: up.Name, Key: q.Key}
}

// negativeName is the name of the object in the negative cache.
func (q LookupRequest) negativeName() string {
	if q.Negative != "" {
		return q.Negative
	}
	return q.Name
}

// verdict is how the lookup of one candidate ended (spec §6.3).
type verdict int

const (
	served verdict = iota // the candidate answered: the lookup is over
	next                  // a clean "not found": the next candidate is asked
	stop                  // the upstream failed and nothing is known: 502
)

// negativeFresh reports whether the upstream said "not found" recently
// enough to be believed without asking again.
func (e *Engine) negativeFresh(q LookupRequest, up *config.Upstream) bool {
	at, ok := e.negative.Get(q.Repo.Name, up.Name, q.negativeName())
	if ok && e.now().Sub(at) < time.Duration(up.NotFoundTTL) {
		e.m.negativeHits.Inc(q.Repo.Name)
		return true
	}
	return false
}

// lastKnown is step 5 of spec §6.3 for a candidate that holds nothing: the
// last known answer wins. "Not found", even long ago, moves on; no answer
// at all stops the lookup.
func (e *Engine) lastKnown(q LookupRequest, up *config.Upstream) verdict {
	if _, ok := e.negative.Get(q.Repo.Name, up.Name, q.negativeName()); ok {
		return next
	}
	return stop
}

// ServeRevalidated answers a GET or a HEAD for an object that is served as
// it is stored and follows the revalidate rule: a raw file. It runs the
// lookup of spec §6.3 over the candidates of §6.1, with the conditional
// request made inside the fill (§6.6).
func (e *Engine) ServeRevalidated(w http.ResponseWriter, r *http.Request, q LookupRequest) (out Outcome) {
	defer e.finish(r, q.Repo.Name, &out, time.Now())
	if refused, ok := refuseMethod(w, r); !ok {
		return refused
	}
	if Denied(q.Repo, q.Name) {
		return Fail(w, http.StatusForbidden, Refused, "", "blocked by the deny list")
	}
	for _, up := range Candidates(q.Repo, q.Name) {
		out, v := e.revalidated(w, r, q, up)
		switch v {
		case served:
			return out
		case stop:
			return Fail(w, http.StatusBadGateway, Failed, up.Name, "the upstream failed and nothing is held")
		}
	}
	return Fail(w, http.StatusNotFound, NotFound, "", "not found")
}

// ServePassthrough answers a GET or a HEAD that is never cached, over the
// same candidates as a lookup: a raw path that ends in "/", which is a
// directory listing and not an object (spec §8.5). A fresh negative entry or
// a "not found" moves to the next candidate; an upstream that cannot be
// reached applies the last known answer.
func (e *Engine) ServePassthrough(w http.ResponseWriter, r *http.Request, q LookupRequest) (out Outcome) {
	defer e.finish(r, q.Repo.Name, &out, time.Now())
	if refused, ok := refuseMethod(w, r); !ok {
		return refused
	}
	if Denied(q.Repo, q.Name) {
		return Fail(w, http.StatusForbidden, Refused, "", "blocked by the deny list")
	}
	for _, up := range Candidates(q.Repo, q.Name) {
		if e.negativeFresh(q, up) {
			continue
		}
		c := e.client(q.Repo.Name, up)
		if c == nil {
			return Fail(w, http.StatusInternalServerError, Failed, up.Name, "unknown upstream")
		}
		out, v := e.proxied(w, r, q, up, c, nil)
		switch v {
		case served:
			return out
		case stop:
			return Fail(w, http.StatusBadGateway, Failed, up.Name, "the upstream failed and nothing is known")
		}
	}
	return Fail(w, http.StatusNotFound, NotFound, "", "not found")
}

// revalidated is the lookup of one candidate for a served object.
func (e *Engine) revalidated(w http.ResponseWriter, r *http.Request, q LookupRequest, up *config.Upstream) (Outcome, verdict) {
	ctx, id := r.Context(), q.id(up)
	c := e.client(q.Repo.Name, up)
	if c == nil {
		return Fail(w, http.StatusInternalServerError, Failed, up.Name, "unknown upstream"), served
	}
	for round := 0; round < 3; round++ {
		// One Open, not a Stat and then an Open: a fresh copy is the common
		// case, and it costs one look at the store instead of two.
		obj, held, err := e.store.Open(ctx, id)
		switch {
		case err == nil && up.TTL.Fresh(held.CheckedAt, e.now()):
			return e.serveObject(w, r, id, obj, held, Hit, ownURL), served
		case err == nil:
			obj.Close() // the copy is stale: the upstream is asked before it is served
		case !errors.Is(err, store.ErrNotFound):
			e.log.Error("store", "id", id.String(), "err", err)
			return Fail(w, http.StatusInternalServerError, Failed, up.Name, "the store failed"), served
		default:
			held = nil
		}
		if held == nil && e.negativeFresh(q, up) {
			return Outcome{}, next
		}
		// Proxied instead of downloaded: nothing held and a HEAD, a Range or
		// no room on disk; a path that cannot be stored; or a stale copy
		// while the disk is nearly full (spec §6.6, §10).
		if (held == nil && (e.mustPassThrough(r) || e.cannotStore(id))) || (held != nil && e.lowDisk.Load()) {
			return e.proxied(w, r, q, up, c, held)
		}

		src := source{
			client: c, url: q.URL(up), name: q.negativeName(), held: held,
			meta: store.Meta{Kind: q.Kind, Name: q.Package, ContentType: q.ContentType},
		}
		f, err := e.startFill(id, src)
		switch {
		case err != nil:
			return Fail(w, http.StatusServiceUnavailable, Failed, up.Name, "shutting down"), served
		case f == nil:
			continue // the store changed under us: look again
		}
		defer f.release()
		status, err := f.waitStarted(ctx)
		switch {
		case ctx.Err() != nil:
			return Outcome{Status: clientClosedRequest, Upstream: up.Name}, served
		case err != nil: // step 5: the last known answer wins
			if held != nil {
				if out, ok := e.serveHeld(w, r, id, Stale, ownURL); ok {
					return out, served
				}
			}
			return Outcome{}, e.lastKnown(q, up)
		case status == http.StatusNotModified:
			if out, ok := e.serveHeld(w, r, id, Hit, ownURL); ok {
				return out, served
			}
			continue
		case status != http.StatusOK: // 404 or 410, already acted on by the fill
			return Outcome{}, next
		}
		if r.Method == http.MethodHead || r.Header.Get("Range") != "" {
			// A held copy was stale and the upstream has a new one. This
			// request is answered by the upstream itself, right away; the
			// fill goes on for everybody else.
			return e.proxied(w, r, q, up, c, held)
		}
		return e.streamFill(w, r, f, Miss, ownURL), served
	}
	return Fail(w, http.StatusBadGateway, Failed, up.Name, "the object could not be fetched"), served
}

// proxied answers one request from the upstream without caching it, and
// falls back to what is known when the upstream gives nothing to relay.
func (e *Engine) proxied(w http.ResponseWriter, r *http.Request, q LookupRequest, up *config.Upstream, c *upstream.Client, held *store.Meta) (Outcome, verdict) {
	id := q.id(up)
	out, status := e.passthrough(w, r, c, q.URL(up))
	switch {
	case out.Result != "":
		if status < 400 {
			e.negative.Forget(q.Repo.Name, up.Name, q.negativeName())
		}
		return out, served
	case status == http.StatusNotFound || status == http.StatusGone:
		e.notFound(id, q.negativeName(), held != nil)
		return Outcome{}, next
	}
	if held != nil {
		if out, ok := e.serveHeld(w, r, id, Stale, ownURL); ok {
			return out, served
		}
	}
	return Outcome{}, e.lastKnown(q, up)
}
