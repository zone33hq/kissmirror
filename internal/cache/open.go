package cache

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/zone33hq/kissmirror/internal/store"
)

// ErrUnavailable is what OpenFile gives when the engine cannot keep the file
// now: a nearly full disk, a path found impossible to store, a store that
// failed. A download to memory is no answer for a file of any size, so the
// caller answers without the bytes instead; the apt format proxies the
// package file it was looking up (apt spec §4.4, "no match").
var ErrUnavailable = errors.New("cache: cannot hold the file now")

// OpenFile returns an immutable file's bytes for a format that parses the
// file before it answers (an apt index, apt spec §4.4): from the store, or
// through the same verified fill ServeFile runs, shared with concurrent
// requesters — a client of ServeFile and a lookup asking for one index at
// once cause one download. The caller closes the object.
//
// The errors are ErrNotFound (Resolve said so, or the upstream answered 404
// or 410), ErrDenied (the deny list or the pin check, as ServeFile checks
// them), ErrUnavailable (the file cannot be held now), the caller's context
// error, and any other error for an upstream or store failure: a hash
// mismatch is one of those, and it stores nothing, and so is a hash from
// Resolve that does not read as "<algo>:<hex>", which fetches nothing. A
// verifier from ResolveVerifier that refuses the bytes is a hash mismatch
// too, and wraps the verifier's error (apk spec §6).
//
// It answers no client, so nothing is counted as a request here; the
// object's access stamp is recorded, since an index that lookups read is an
// index in use (spec §6.7).
func (e *Engine) OpenFile(ctx context.Context, q FileRequest) (store.Object, *store.Meta, error) {
	// The checks of serveFile, for the same reason: an entry point that
	// trusts its caller to have checked is an entry point around them.
	names := []string{q.Package, lastSegment(q.Key)}
	if q.Kind == store.KindMetadata {
		names = append(names, strings.TrimSuffix(lastSegment(q.Key), ".metadata"))
	}
	if Denied(q.Repo, names...) {
		return nil, nil, ErrDenied
	}
	if Candidate(q.Repo, q.Upstream.Name, q.Package) == nil {
		return nil, nil, ErrDenied
	}
	id := store.ID{Repo: q.Repo.Name, Upstream: q.Upstream.Name, Key: q.Key}
	c := e.client(q.Repo.Name, q.Upstream)
	if c == nil {
		return nil, nil, fmt.Errorf("cache: unknown upstream %s of %s", q.Upstream.Name, q.Repo.Name)
	}
	if q.Resolve != nil && q.ResolveVerifier != nil {
		return nil, nil, errTwoResolves
	}
	var rawurl string
	var want expected
	var verifier Verifier
	resolved := false
	// A second round only happens when an object appeared, or vanished,
	// between two looks at the store, as in serveFile.
	for round := 0; round < 3; round++ {
		obj, m, err := e.store.Open(ctx, id)
		if err == nil {
			e.stamps.Record(id, e.now())
			return obj, m, nil
		}
		if !errors.Is(err, store.ErrNotFound) {
			return nil, nil, err
		}
		if !resolved {
			var hash string
			if rawurl, hash, verifier, err = q.resolve(ctx); err != nil {
				return nil, nil, err
			}
			// The hash is read as serveFile reads it (npm spec §4.4): one
			// that does not read fetches nothing, since nothing could check
			// the bytes.
			if want, err = parseHash(hash); err != nil {
				e.log.Warn("file not fetched", "id", id.String(), "err", err)
				return nil, nil, err
			}
			resolved = true
		}
		if e.lowDisk.Load() || e.cannotStore(id) {
			return nil, nil, fmt.Errorf("%w: %s", ErrUnavailable, id.Key)
		}
		src := source{
			client: c, url: rawurl, want: want, verifier: verifier,
			meta: store.Meta{Kind: q.Kind, Name: q.Package, ContentType: q.ContentType},
		}
		f, err := e.startFill(id, src)
		switch {
		case err != nil:
			return nil, nil, err
		case f == nil:
			continue // the object is there now
		}
		// The fill runs on the engine's context: a caller that leaves stops
		// waiting, and the download goes on for the others.
		err = f.waitDone(ctx)
		f.mu.Lock()
		status := f.status
		f.mu.Unlock()
		f.release()
		switch {
		case ctx.Err() != nil:
			return nil, nil, ctx.Err()
		case errors.Is(err, errLocal):
			return nil, nil, fmt.Errorf("%w: %w", ErrUnavailable, err)
		case err != nil:
			return nil, nil, err
		case status != http.StatusOK:
			return nil, nil, ErrNotFound // 404 or 410: download acts on no other answer
		}
		// The fill committed, or found the path impossible to store, or could
		// not keep bytes it verified (receive logs that and returns nil): only
		// the store says which. What it does not hold now cannot be held.
		obj, m, err = e.store.Open(ctx, id)
		switch {
		case err == nil:
			e.stamps.Record(id, e.now())
			return obj, m, nil
		case errors.Is(err, store.ErrNotFound):
			return nil, nil, fmt.Errorf("%w: %s was not stored", ErrUnavailable, id.Key)
		}
		return nil, nil, err
	}
	return nil, nil, fmt.Errorf("cache: %s could not be opened", id.Key)
}

// Held reports whether the store holds an object, and does nothing else: no
// Resolve, no upstream, no access stamp. The apt format asks it for each
// upstream of a repo before it reads an index (apt spec §4.4: a hit is
// served with no index read); the serve that follows records the hit's one
// stamp. A store that fails to answer holds nothing, for this question: the
// caller goes on as for a miss, and the serve meets the failure itself.
func (e *Engine) Held(ctx context.Context, id store.ID) bool {
	_, err := e.store.Stat(ctx, id)
	return err == nil
}
