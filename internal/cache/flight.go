package cache

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"syscall"
	"time"

	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/store"
	"github.com/zone33hq/kissmirror/internal/upstream"
)

// pageTimeout bounds one page request with its retries, and the HEAD of a
// blob confirmation (confirmBlob). It belongs to the flight, not to a
// client: a client that leaves does not fail the others.
const pageTimeout = 2 * time.Minute

// maxPageFlights bounds the page requests in flight across the engine (step-1
// spec §17). A page is read whole into memory, up to upstream.MaxPage, and
// flights only coalesce requests for one key: without a bound, a burst of
// distinct pages (a lockfile's thousand packages, or a client asking for
// made-up names) could hold that much per request. A flight past the bound
// waits for a slot, as a fill waits for its upstream's max_downloads; its
// callers keep their own contexts, so one that gives up is not held.
const maxPageFlights = 64

// fetchPage asks the upstream for a page, conditionally when a copy is
// held, or joins the request already in progress for it. It returns
// errLookAgain when the store changed under the caller, and the caller's
// error when ctx ends first.
func (e *Engine) fetchPage(ctx context.Context, q LookupRequest, up *config.Upstream, header http.Header, held *store.Meta) (*flight, error) {
	id := q.id(up)
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return nil, ErrClosed
	}
	fl := e.flights[id]
	leader := fl == nil
	if leader {
		// Nobody is asking: what the caller saw can be one version old,
		// because the flight that replaced it has just left the table.
		if m, err := e.store.Stat(e.ctx, id); (err == nil) != (held != nil) || (err == nil && held != nil && !sameCopy(m, held)) {
			e.mu.Unlock()
			return nil, errLookAgain
		}
		fl = &flight{done: make(chan struct{})}
		e.flights[id] = fl
		e.wg.Add(1)
	} else {
		e.m.coalesced.Inc(id.Repo)
	}
	e.mu.Unlock()

	if leader {
		go func() {
			defer e.wg.Done()
			e.flyPage(fl, q, up, header, held)
			e.mu.Lock()
			delete(e.flights, id)
			e.mu.Unlock()
			close(fl.done)
		}()
	}
	select {
	case <-fl.done:
		return fl, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// flyPage performs the request of a flight and acts on the answer.
func (e *Engine) flyPage(fl *flight, q LookupRequest, up *config.Upstream, header http.Header, held *store.Meta) {
	// The slot is taken before the timeout starts: pageTimeout is for the
	// upstream, not for the queue.
	select {
	case e.pageSlots <- struct{}{}:
		defer func() { <-e.pageSlots }()
	case <-e.ctx.Done():
		fl.err = ErrClosed
		return
	}
	ctx, cancel := context.WithTimeout(e.ctx, pageTimeout)
	defer cancel()
	id := q.id(up)
	var resp *upstream.PageResponse
	var err error
	if q.fetch != nil {
		resp, err = q.fetch(ctx, up, held)
	} else {
		h := header.Clone()
		if h == nil {
			h = http.Header{}
		}
		if held != nil {
			if held.ETag != "" {
				h.Set("If-None-Match", held.ETag)
			}
			if held.LastModified != "" {
				h.Set("If-Modified-Since", held.LastModified)
			}
		}
		resp, err = e.client(q.Repo.Name, up).Page(ctx, q.URL(up), h)
	}
	if err == nil && q.Status != nil {
		resp.Status = q.Status(resp.Status, resp.Header)
	}
	if err == nil && resp.Status == http.StatusOK && q.Transform != nil {
		resp, err = transform(q, resp)
	}
	if err != nil {
		fl.err = err
		return
	}
	fl.status, fl.header = resp.Status, resp.Header
	switch resp.Status {
	case http.StatusOK:
		now := e.now()
		sum := sha256.Sum256(resp.Body)
		// Repo, Upstream and Key are what Commit would fill in; they are set
		// here so that a page served without being stored — under low disk, or
		// after a storage failure — still names its object, exactly like the
		// Meta a Stat of the same page gives.
		m := &store.Meta{
			Repo: id.Repo, Upstream: id.Upstream, Key: id.Key,
			Kind: q.Kind, Name: q.Package, URL: q.URL(up), Size: int64(len(resp.Body)), SHA256: hex.EncodeToString(sum[:]),
			ContentType: contentType(firstNonEmpty(resp.Header.Get("Content-Type"), q.ContentType)),
			ETag:        resp.Header.Get("ETag"), LastModified: resp.Header.Get("Last-Modified"),
			FetchedAt: now, CheckedAt: now,
		}
		e.negative.Forget(q.Repo.Name, up.Name, q.negativeName())
		e.keepPage(ctx, id, resp.Body, m)
		// The body is shared by every follower of this flight: read-only.
		fl.page = &Page{Meta: m, Upstream: up, Result: Miss, Asked: true, body: resp.Body}
	case http.StatusNotModified:
		if held != nil {
			e.confirm(ctx, id, held)
		}
	case http.StatusNotFound, http.StatusGone:
		// Drawn once, by the flight, before it leaves the table.
		e.notFound(id, q.negativeName(), held != nil)
	}
}

// transform applies LookupRequest.Transform to a 200. What it gives back
// must be a 200 with a body: the flight commits nothing else.
func transform(q LookupRequest, resp *upstream.PageResponse) (*upstream.PageResponse, error) {
	out, err := q.Transform(resp)
	switch {
	case err != nil:
		return nil, fmt.Errorf("cache: %s refused by the format: %w", q.Key, err)
	case out == nil:
		return nil, fmt.Errorf("cache: %s: the format's transform gave no page", q.Key)
	case out.Status != http.StatusOK:
		return nil, fmt.Errorf("cache: %s: the format's transform turned a 200 into a %d", q.Key, out.Status)
	}
	if out.Header == nil {
		out.Header = http.Header{}
	}
	return out, nil
}

// keepPage stores a page. A page that cannot be stored is still served, and
// the failure has the same consequences as a download's (receive, fill.go):
// a path that is both a file and a directory is remembered, so that the next
// lookups do not try to store it again, and a disk with no room left switches
// the engine to pass-through straight away.
func (e *Engine) keepPage(ctx context.Context, id store.ID, body []byte, m *store.Meta) {
	if e.lowDisk.Load() || e.cannotStore(id) {
		return
	}
	tmp, err := e.store.TempFile()
	if err != nil {
		e.notStored(id, err)
		return
	}
	if _, err := tmp.Write(body); err != nil {
		store.Discard(tmp)
		e.notStored(id, err)
		return
	}
	if err := e.commit(ctx, id, tmp, m); err != nil {
		e.notStored(id, err)
	}
}

// notStored draws the consequences of a page that could not be stored, the
// way receive draws them for a download (fill.go).
func (e *Engine) notStored(id store.ID, err error) {
	switch {
	case errors.Is(err, store.ErrConflict):
		// The path cannot be stored (spec §4.3): it is remembered, so that the
		// next lookups serve the page without writing for nothing. The warning
		// is raised once per key, not once per request.
		if e.unstorable.Put(id.Repo, id.Upstream, id.Key, e.now()) {
			e.event("warn", id.Repo, id.Upstream, "%s cannot be stored (a path that is both a file and a directory), served without caching", id.Key)
		}
	case errors.Is(err, syscall.ENOSPC):
		e.SetLowDisk(true)
	}
	e.log.Warn("page not stored", "id", id.String(), "err", err)
}
