package cache

import (
	"context"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/store"
	"github.com/jonhicks/kissmirror/internal/upstream"
)

// revalidateFloor is how recently a page must have been checked for a forced
// revalidation to be skipped: an anonymous request for a file name that is
// not on the page must not become a way to hammer an upstream (spec §8.4).
const revalidateFloor = 10 * time.Second

// Page runs the lookup of spec §6.3 for a small document. The errors are
// ErrDenied, ErrNotFound, ErrUpstream, ErrClosed and the caller's own.
func (e *Engine) Page(ctx context.Context, q LookupRequest, header http.Header) (*Page, error) {
	if Denied(q.Repo, q.Name) {
		return nil, ErrDenied
	}
	for _, up := range Candidates(q.Repo, q.Name) {
		page, v, err := e.page(ctx, q, up, header, false)
		if err != nil {
			return nil, err
		}
		switch v {
		case served:
			return page, nil
		case stop:
			return nil, ErrUpstream
		}
	}
	return nil, ErrNotFound
}

// PageFrom is the lookup of one given upstream: a fresh copy, else a
// revalidation, else the stale copy (spec §8.4 step 3). With revalidate the
// upstream is asked even about a fresh copy, unless it was checked less than
// revalidateFloor ago.
func (e *Engine) PageFrom(ctx context.Context, q LookupRequest, up *config.Upstream, header http.Header, revalidate bool) (*Page, error) {
	// A format reaches this entry point by its own path, so the deny list and
	// the pin rule are checked here too: an entry point that trusts its caller
	// to have checked is an entry point around them both.
	if Denied(q.Repo, q.Name) {
		return nil, ErrDenied
	}
	if Candidate(q.Repo, up.Name, q.Name) == nil {
		return nil, ErrDenied
	}
	page, v, err := e.page(ctx, q, up, header, revalidate)
	if err != nil {
		return nil, err
	}
	switch v {
	case served:
		return page, nil
	case next:
		return nil, ErrNotFound
	}
	return nil, ErrUpstream
}

// page is the lookup of one candidate for a document.
func (e *Engine) page(ctx context.Context, q LookupRequest, up *config.Upstream, header http.Header, revalidate bool) (*Page, verdict, error) {
	id := q.id(up)
	if e.client(q.Repo.Name, up) == nil {
		// A caller built a request for an upstream the engine does not have:
		// a bug of the caller, which must not read as an outage.
		e.log.Error("unknown upstream", "repo", q.Repo.Name, "upstream", up.Name)
		return nil, stop, ErrUpstream
	}
	for round := 0; round < 3; round++ {
		held := e.heldMeta(ctx, id)
		if held != nil && e.pageFresh(up, held, revalidate) {
			return e.heldPage(id, up, held, Hit, false), served, nil
		}
		if held == nil && e.negativeFresh(q, up) {
			return nil, next, nil
		}

		fl, err := e.fetchPage(ctx, q, up, header, held)
		switch {
		case errors.Is(err, errLookAgain):
			continue // the store changed under us
		case err != nil:
			return nil, stop, err
		}
		switch {
		case fl.err != nil || fl.status >= 500 || (fl.status != http.StatusOK && fl.status != http.StatusNotModified && fl.status != http.StatusNotFound && fl.status != http.StatusGone):
			// Step 5: the last known answer wins.
			if held != nil {
				return e.heldPage(id, up, held, Stale, true), served, nil
			}
			return nil, e.lastKnown(q, up), nil
		case fl.status == http.StatusOK:
			return fl.page.copy(), served, nil
		case fl.status == http.StatusNotModified:
			// The sidecar is read again, for the leader as much as for a
			// follower: the flight's confirm moved CheckedAt, so the Meta this
			// caller came in with — the leader's included — no longer describes
			// what the store holds, and heldPage's reader compares the two. One
			// Stat, since the copy is held; and when the rewrite failed, or the
			// copy went in between, what the store says is still the truth.
			held = e.heldMeta(ctx, id)
			if held == nil {
				return nil, e.lastKnown(q, up), nil
			}
			return e.heldPage(id, up, held, Hit, true), served, nil
		}
		return nil, next, nil // 404 or 410, acted on by the flight
	}
	return nil, stop, ErrUpstream
}

// pageFresh reports whether the copy can answer without asking the upstream.
func (e *Engine) pageFresh(up *config.Upstream, m *store.Meta, revalidate bool) bool {
	if !up.TTL.Fresh(m.CheckedAt, e.now()) {
		return false
	}
	return !revalidate || e.now().Sub(m.CheckedAt) < revalidateFloor
}

// heldMeta returns the sidecar of the copy the store holds, or nil.
func (e *Engine) heldMeta(ctx context.Context, id store.ID) *store.Meta {
	m, err := e.store.Stat(ctx, id)
	if err != nil {
		return nil
	}
	return m
}

// heldPage describes the copy the store holds. Its bytes are read only if
// the caller asks for them, on the engine's context: a format that keeps
// rendered pages usually needs no more than Meta.FetchedAt.
func (e *Engine) heldPage(id store.ID, up *config.Upstream, m *store.Meta, res Result, asked bool) *Page {
	e.stamps.Record(id, e.now()) // a served object, whichever way it is served (spec §6.7)
	p := &Page{Meta: m, Upstream: up, Result: res, Asked: asked, read: func() ([]byte, error) {
		obj, cur, err := e.store.Open(e.ctx, id)
		if err != nil {
			return nil, err
		}
		// Open checks the file against the sidecar of the moment, not against
		// the one this page carries, so the sidecar it returns is what says
		// whether the bytes are still the ones Meta describes. Two routes lead
		// here: any lookup that got a 200 in between replaced the copy, and a
		// follower of a flight is never re-checked after it, so its Meta can
		// already be a version behind. Either way the caller gets ErrReplaced
		// and looks the page up again, rather than bytes under the wrong Meta.
		if !sameCopy(cur, m) {
			obj.Close()
			return nil, ErrReplaced
		}
		defer obj.Close()
		return io.ReadAll(io.LimitReader(obj, upstream.MaxPage))
	}}
	// Open streams the same copy, with the same check, and no bound: the
	// caller reads what the store holds as a client of the object would.
	p.open = func() (io.ReadCloser, error) {
		obj, cur, err := e.store.Open(e.ctx, id)
		if err != nil {
			return nil, err
		}
		if !sameCopy(cur, m) {
			obj.Close()
			return nil, ErrReplaced
		}
		return obj, nil
	}
	return p
}
