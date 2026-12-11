package npm

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"

	"github.com/zone33hq/kissmirror/internal/audit"
	"github.com/zone33hq/kissmirror/internal/auth"
	"github.com/zone33hq/kissmirror/internal/authz"
	"github.com/zone33hq/kissmirror/internal/cache"
	"github.com/zone33hq/kissmirror/internal/hosted"
	"github.com/zone33hq/kissmirror/internal/store"
)

// A hosted npm repo's other writes (Plan R rulings R8 to R12): npm
// deprecate and undeprecate, unpublish of a version or a package, the
// tarball DELETE that follows an unpublish, and the dist-tags.

// packageState reads a package from the index for a write that compares
// what the client read with it: its versions, their deprecations and its
// _rev. It reads the rows without their summaries (Plan R ruling R34),
// which may be 64 KiB each and which none of the three needs: a metadata
// PUT or a DELETE never holds a package's summaries.
func (h *hostedHandler) packageState(ctx context.Context, name string) (*hostedPackage, error) {
	hs := h.f.deps.Hosted
	rows, err := hs.BareRows(ctx, h.repo.Name, name)
	if err != nil {
		return nil, err
	}
	ptrs, err := hs.Pointers(ctx, h.repo.Name, name)
	if err != nil {
		return nil, err
	}
	return packageOf(name, rows, ptrs, nil), nil
}

// staleRev is the refusal of a write built from a packument that is no more
// (Plan R ruling R8): never a 404, which npm takes for success.
const staleRev = "the package changed since it was read; run the command again"

// metaPut answers a metadata PUT (Plan R rulings R10, R11): the packument a
// client read, sent back with its changes. Without a _rev in the URL, npm
// deprecate and undeprecate, only deprecations change; with one, the rev
// must be the package's, and the body may leave out one version, which is
// unpublished, at the delete level.
func (h *hostedHandler) metaPut(w http.ResponseWriter, r *http.Request, c authz.Caller, name, rev string, unpublish bool, doc []byte) cache.Outcome {
	ctx := r.Context()
	hs := h.f.deps.Hosted
	action := audit.ActionDeprecate
	if unpublish {
		action = audit.ActionDelete
	}
	mp, err := ParseMetaPut(doc, name)
	if err != nil {
		return h.refused(ctx, w, c, action, name, err, nil)
	}
	p, err := h.packageState(ctx, name)
	if err != nil {
		if errors.Is(err, hosted.ErrIndexNotReady) {
			// Refused before the hosted package was asked for the change,
			// so audited here, as SetPointer audits its own (Plan R final
			// review M3).
			hs.RefuseRequest(ctx, c, h.repo.Name, metaPutAction(mp, unpublish), name, "index not ready")
		}
		return h.opFailed(w, r, err, name)
	}
	if len(p.versions) == 0 {
		// Nothing to deprecate or unpublish, and no tarball to publish: not
		// a refusal npm may take for success, since npm's unpublish never
		// gets here without a packument.
		msg := "the package " + name + " has no versions: a publish carries its tarball in _attachments"
		hs.RefuseRequest(ctx, c, h.repo.Name, action, name, msg)
		return jsonFail(w, http.StatusBadRequest, cache.Refused, msg)
	}
	if unpublish && rev != p.rev() {
		hs.RefuseRequest(ctx, c, h.repo.Name, action, name, "stale _rev "+clipText(rev, 64))
		return jsonFail(w, http.StatusConflict, cache.Refused, staleRev)
	}
	change, err := mp.Diff(p.deprecations(), unpublish)
	if err != nil {
		return h.refused(ctx, w, c, action, name, err, nil)
	}
	if len(change.Removed) == 1 {
		unit := hosted.NPMUnit(name, change.Removed[0])
		if err := hs.RequireLevel(ctx, c, h.repo, auth.Delete, audit.ActionDelete, unit); err != nil {
			return h.opFailed(w, r, err, unit)
		}
		switch _, err := hs.DeleteUnit(ctx, c, h.repo, unit); {
		case errors.Is(err, hosted.ErrNotFound):
			// Gone since the package was read: never a 404 (ruling R11).
			hs.RefuseRequest(ctx, c, h.repo.Name, audit.ActionDelete, unit, "not found")
			return jsonFail(w, http.StatusConflict, cache.Refused, staleRev)
		case err != nil:
			return h.opFailed(w, r, err, unit)
		}
		return answerOK(w, cache.Deleted)
	}
	for _, v := range slices.Sorted(maps.Keys(change.Deprecate)) {
		msg, state := change.Deprecate[v], store.StateDeprecated
		if msg == "" {
			state = ""
		}
		unit := hosted.NPMUnit(name, v)
		err := hs.SetState(ctx, c, h.repo, unit, state, msg)
		// Determine action based on whether we're deprecating or undeprecating.
		stateAction := audit.ActionDeprecate
		if state == "" {
			stateAction = audit.ActionUndeprecate
		}
		switch {
		case errors.Is(err, hosted.ErrInvalid):
			// What SetState refuses of the message itself (a message of
			// spaces) is the client's: audited here, as SetState does not.
			msg := invalidText(err)
			hs.RefuseRequest(ctx, c, h.repo.Name, audit.ActionDeprecate, unit, msg)
			return jsonFail(w, http.StatusBadRequest, cache.Refused, msg)
		case errors.Is(err, hosted.ErrNotFound):
			// Version is gone since the package was read: never a 404.
			hs.RefuseRequest(ctx, c, h.repo.Name, stateAction, unit, "not found")
			return jsonFail(w, http.StatusConflict, cache.Refused, staleRev)
		case errors.Is(err, hosted.ErrUnreadable):
			hs.RefuseRequest(ctx, c, h.repo.Name, stateAction, unit, "unreadable")
			return h.opFailed(w, r, err, unit)
		case errors.Is(err, hosted.ErrChanged):
			hs.RefuseRequest(ctx, c, h.repo.Name, stateAction, unit, "changed")
			return h.opFailed(w, r, err, unit)
		case errors.Is(err, hosted.ErrNotDeprecated):
			// Only undeprecate can return this error
			hs.RefuseRequest(ctx, c, h.repo.Name, audit.ActionUndeprecate, unit, "not deprecated")
			return h.opFailed(w, r, err, unit)
		case err != nil:
			return h.opFailed(w, r, err, unit)
		}
	}
	return answerOK(w, "")
}

// metaPutAction is the audit action of a metadata PUT refused before the
// package is read (Plan R final review M3): delete for an unpublish, else
// undeprecate when the body clears a deprecation, as npm undeprecate's
// does, and deprecate otherwise. npm's clients send one or the other, never
// both in one PUT.
func metaPutAction(mp *MetaPut, unpublish bool) string {
	if unpublish {
		return audit.ActionDelete
	}
	for _, msg := range mp.Deprecated {
		if msg == "" {
			return audit.ActionUndeprecate
		}
	}
	return audit.ActionDeprecate
}

// clipText is s cut to n bytes, for a reason that quotes the client.
func clipText(s string, n int) string {
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}

// opFailed answers an error of a hosted operation other than a publish: the
// refusals are audited by the hosted package, which returns them.
func (h *hostedHandler) opFailed(w http.ResponseWriter, r *http.Request, err error, what string) cache.Outcome {
	switch {
	case errors.Is(err, hosted.ErrIndexNotReady):
		return notReady(w)
	case errors.Is(err, hosted.ErrReadOnly):
		return readOnlyRepo(w)
	case errors.Is(err, hosted.ErrForbidden):
		return jsonFail(w, http.StatusForbidden, cache.Refused, "unpublishing "+what+" needs the delete right on the repo "+h.repo.Name)
	case errors.Is(err, hosted.ErrUnaudited):
		var partial *hosted.PartialError
		if errors.As(err, &partial) {
			return jsonFail(w, http.StatusServiceUnavailable, cache.Failed, "the audit log cannot be written: "+partialText(partial))
		}
		return jsonFail(w, http.StatusServiceUnavailable, cache.Failed, "the audit log cannot be written, so nothing was changed")
	case errors.Is(err, hosted.ErrHeld):
		return jsonFail(w, http.StatusConflict, cache.Refused, heldText(err, what))
	case errors.Is(err, hosted.ErrUnreadable):
		return jsonFail(w, http.StatusConflict, cache.Refused,
			what+": a sidecar is unreadable: restore it from a backup, or ask an admin (kissmirror admin reconcile)")
	case errors.Is(err, hosted.ErrTombstoneConflict):
		return jsonFail(w, http.StatusConflict, cache.Refused, what+": a tombstone would have the name of another file's: ask an admin")
	case errors.Is(err, hosted.ErrChanged):
		return jsonFail(w, http.StatusConflict, cache.Refused, what+" changed while it was changed: "+staleRev)
	case errors.Is(err, hosted.ErrLatest):
		return jsonFail(w, http.StatusBadRequest, cache.Refused, "the latest dist-tag cannot be removed, only moved to another version")
	case errors.Is(err, hosted.ErrNotDeprecated):
		return jsonFail(w, http.StatusBadRequest, cache.Refused, what+" is not deprecated")
	case errors.Is(err, hosted.ErrTooManyFiles):
		return jsonFail(w, http.StatusInternalServerError, cache.Failed, "the package has more than 10,000 versions: an admin's retention is the remedy")
	case errors.Is(err, hosted.ErrInvalid):
		return jsonFail(w, http.StatusBadRequest, cache.Refused, invalidText(err))
	case r.Context().Err() != nil:
		return cache.Outcome{Status: 499}
	}
	h.f.deps.Logger.Warn("npm: a hosted change failed", "repo", h.repo.Name, "what", what, "err", err)
	var partial *hosted.PartialError
	if errors.As(err, &partial) {
		return jsonFail(w, http.StatusInternalServerError, cache.Failed, "the change could not be finished: "+partialText(partial))
	}
	return jsonFail(w, http.StatusInternalServerError, cache.Failed, "the change could not be made")
}

// partialText says what a whole-package unpublish that stopped part way did,
// and how to finish it (Plan R ruling R36, as Plan Q final review M7): npm
// prints the error as it is.
func partialText(e *hosted.PartialError) string {
	was := "were"
	if e.Deleted == 1 {
		was = "was"
	}
	tags := ""
	if e.Tags > 0 {
		tags = ", and its dist-tags removed,"
	}
	return fmt.Sprintf("%d of the %d versions of %s %s unpublished%s before it stopped: run npm unpublish %s --force again to finish it",
		e.Deleted, e.Total, e.Package, was, tags, e.Package)
}

// deleteTarball answers DELETE /<name>/-/<file>, and npm's DELETE
// /<name>/-/<file>/-rev/<rev> after its unpublish PUT (Plan R ruling R11):
// at the delete level, which admission checked. A tarball whose tombstone
// stands was deleted, by that PUT: 200, never a 404, which npm would print
// as success whatever happened. A live one is deleted with its version,
// when the rev, if any, is the package's.
func (h *hostedHandler) deleteTarball(w http.ResponseWriter, r *http.Request, name, file, rev string, withRev bool) cache.Outcome {
	c, denied := writer(w, r)
	if denied != nil {
		return *denied
	}
	ctx := r.Context()
	hs := h.f.deps.Hosted
	key := tarballKey(name, file)
	if !validFile(file) || !validKey(key) {
		hs.RefuseRequest(ctx, c, h.repo.Name, audit.ActionDelete, key, "invalid file")
		return jsonFail(w, http.StatusBadRequest, "", "not a tarball file name")
	}
	// A version that is another's under ASCII case folding was never
	// published, read from the index before the store, whose
	// case-insensitive filesystem would find the other's tombstone or files
	// (Plan R final review M4). While the index cannot answer, the
	// tombstone still says what it said before, so that the DELETE after an
	// unpublish PUT is 200 as it was; a live key's delete waits for the
	// index in Delete.
	switch folded, err := hs.FoldedVersion(ctx, h.repo, key); {
	case errors.Is(err, hosted.ErrIndexNotReady):
	case err != nil:
		return h.opFailed(w, r, err, key)
	case folded:
		return jsonFail(w, http.StatusNotFound, cache.NotFound, "not found")
	}
	switch tomb, err := hs.Tombstoned(ctx, h.repo.Name, key); {
	case err != nil:
		return h.opFailed(w, r, err, key)
	case tomb:
		return answerOK(w, "")
	}
	if withRev {
		p, err := h.packageState(ctx, name)
		if err != nil {
			return h.opFailed(w, r, err, key)
		}
		if rev != p.rev() {
			hs.RefuseRequest(ctx, c, h.repo.Name, audit.ActionDelete, key, "stale _rev "+clipText(rev, 64))
			return jsonFail(w, http.StatusConflict, cache.Refused, staleRev)
		}
	}
	switch err := hs.Delete(ctx, c, h.repo, key, store.TombstoneDelete); {
	case err == nil:
		return answerOK(w, cache.Deleted)
	case errors.Is(err, hosted.ErrNotFound):
		return jsonFail(w, http.StatusNotFound, cache.NotFound, "not found")
	default:
		return h.opFailed(w, r, err, key)
	}
}

// deletePackage answers DELETE /<name>/-rev/<rev> (Plan R ruling R11): npm
// unpublish of a package, or of its last version, at the delete level,
// which admission checked. The rev must be the package's. It is compared
// here, outside the package lock, on purpose (Plan R Task 10 review,
// minor): `npm unpublish --force` removes the whole package, whatever is
// there when DeletePackage takes the lock, so a version published between
// the check and the lock goes with the rest, as it would a moment later.
func (h *hostedHandler) deletePackage(w http.ResponseWriter, r *http.Request, name, rev string) cache.Outcome {
	c, denied := writer(w, r)
	if denied != nil {
		return *denied
	}
	ctx := r.Context()
	hs := h.f.deps.Hosted
	p, err := h.packageState(ctx, name)
	switch {
	case err != nil:
		return h.opFailed(w, r, err, name)
	case len(p.versions) == 0:
		// Nothing is left of the package: what npm wants.
		return jsonFail(w, http.StatusNotFound, cache.NotFound, "not found")
	case rev != p.rev():
		hs.RefuseRequest(ctx, c, h.repo.Name, audit.ActionDelete, name, "stale _rev "+clipText(rev, 64))
		return jsonFail(w, http.StatusConflict, cache.Refused, staleRev)
	}
	switch _, err := hs.DeletePackage(ctx, c, h.repo, name); {
	case err == nil:
		return answerOK(w, cache.Deleted)
	case errors.Is(err, hosted.ErrNotFound):
		return jsonFail(w, http.StatusNotFound, cache.NotFound, "not found")
	default:
		return h.opFailed(w, r, err, name)
	}
}

// setTag answers PUT /-/package/<name>/dist-tags/<tag> (Plan R ruling R9):
// npm dist-tag add, at the write level. The tag's name and the body are the
// client's, checked here and audited when refused; the version must be a
// live one of the package, which SetPointer checks under the lock.
func (h *hostedHandler) setTag(w http.ResponseWriter, r *http.Request, name, tag string) cache.Outcome {
	c, denied := writer(w, r)
	if denied != nil {
		return *denied
	}
	early := func() { w.Header().Set("Connection", "close") }
	if err := CheckTagName(tag); err != nil {
		return h.refused(r.Context(), w, c, audit.ActionTagSet, name, err, early)
	}
	version, err := ReadDistTagBody(hosted.IdleBody(w, r.Body, h.idle))
	switch {
	case errors.Is(err, ErrRefused):
		return h.refused(r.Context(), w, c, audit.ActionTagSet, name, err, early)
	case err != nil:
		return bodyFailed(w, r)
	}
	switch err := h.f.deps.Hosted.SetPointer(r.Context(), c, h.repo, name, tag, version); {
	case err == nil:
		return answerOK(w, "")
	case errors.Is(err, hosted.ErrNotFound):
		return jsonFail(w, http.StatusNotFound, cache.NotFound, "version "+version+" of "+name+" is not published here")
	default:
		return h.opFailed(w, r, err, name+" "+tag)
	}
}

// deleteTag answers DELETE /-/package/<name>/dist-tags/<tag> (Plan R ruling
// R9): npm dist-tag rm, at the write level (authz.RequestLevel). latest is
// only ever moved.
func (h *hostedHandler) deleteTag(w http.ResponseWriter, r *http.Request, name, tag string) cache.Outcome {
	c, denied := writer(w, r)
	if denied != nil {
		return *denied
	}
	switch err := h.f.deps.Hosted.DeletePointer(r.Context(), c, h.repo, name, tag); {
	case err == nil:
		return answerOK(w, "")
	case errors.Is(err, hosted.ErrNotFound):
		return jsonFail(w, http.StatusNotFound, cache.NotFound, "the package "+name+" has no dist-tag "+clipText(tag, 214))
	default:
		return h.opFailed(w, r, err, name+" "+tag)
	}
}
