package hosted

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jonhicks/kissmirror/internal/audit"
	"github.com/jonhicks/kissmirror/internal/authz"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/store"
)

// Reconcile's hosted rules (hosted spec §11). A hosted object is an
// original: its sidecar without its bytes, or a tag or a dist-tag that
// points to nothing, is data loss, which the weekly reconcile reports and
// never removes. `kissmirror admin reconcile --accept-missing <repo>` is the
// operator saying that the loss is known: AcceptMissing removes what is left
// of it, audited.

// PointerTarget reports whether the target of a pointer of a hosted repo
// exists: an OCI tag's manifest, an npm dist-tag's version. Each format with
// pointers has one; a format without, raw among them, has none, and its
// pointers (it has none either) are never judged.
type PointerTarget func(ctx context.Context, repo *config.Repo, p index.Pointer) (bool, error)

// pointerKinds are the kinds of records/ that are pointers.
var pointerKinds = []string{store.RecordTags, store.RecordDistTags}

// maxListedKeys bounds the keys an accept-missing record and its report
// name; the counts are always whole.
const maxListedKeys = 100

// DanglingPointers returns the pointers of a hosted repo whose target is
// gone, for reconcile's report (hosted spec §11). A format with no
// PointerTarget has none.
func (s *Service) DanglingPointers(ctx context.Context, repo *config.Repo) ([]index.Pointer, error) {
	if err := s.hostedRepo(repo); err != nil {
		return nil, err
	}
	exists, ok := s.targets[repo.Format]
	if !ok {
		return nil, nil
	}
	var out []index.Pointer
	for _, kind := range pointerKinds {
		ps, err := s.d.Index.Pointers(repo.Name, kind, "")
		if err != nil {
			return nil, fmt.Errorf("hosted: %w", err)
		}
		for _, p := range ps {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			there, err := exists(ctx, repo, p)
			if err != nil {
				return nil, err
			}
			if !there {
				out = append(out, p)
			}
		}
	}
	return out, nil
}

// FinishDeleted finishes a delete that stopped half way (review M2): a
// hosted key whose bytes are gone, whose tombstone stands and names the same
// sha256 as its sidecar (or, the sidecar gone too, as its index row: rowSHA
// and rowPublishedAt, "" and zero when there is none), was deleted, audited,
// and cut short by a crash inside the store's delete or a failed index
// write. Reconcile calls it before it counts a loss: under the key's package
// lock, then its object lock, what is left of it (the sidecar, the row) goes,
// and it reports true. Anything else, no tombstone, another sha256, the
// object back, a sidecar it cannot read, is left alone and reported false.
//
// A key of a hosted oci repo has no tombstone: finishOCIDelete judges it.
//
// Reconcile also calls it for a hosted object whose bytes are there and
// whose sidecar is not, with a row (Plan P Task 9 review I1): a delete
// removes the sidecar first, so a crash can leave the bytes and the row
// behind the tombstone. With the tombstone naming the row's sha256, and no
// older than its publish, the bytes and the row go too
// (Engine.DeleteHostedWithoutSidecar); without, nothing goes, since present
// bytes are never removed whatever their sidecar says (hosted spec §14).
//
// The tombstone must also be as late as the publish (Plan P re-review N3): in
// a repo that allows overwriting, the same bytes published again after a
// delete leave a stale tombstone behind when its removal fails, and the loss
// of that later publish is data loss, not a delete to finish. The tombstone
// is read under the package lock, which a publish over it and its removal
// take too.
func (s *Service) FinishDeleted(ctx context.Context, id store.ID, rowSHA string, rowPublishedAt time.Time) (done bool, err error) {
	if !id.Hosted() {
		return false, nil
	}
	pkg := s.packageOfKey(id)
	defer s.d.Engine.PackageLock(id.Repo, pkg)()
	defer s.bumpIf(&done, id.Repo, pkg)
	if s.noTombstones(id.Repo) {
		return s.finishOCIDelete(ctx, id)
	}
	doc, err := s.d.Store.GetRecord(ctx, store.TombstoneKey(id.Repo, id.Key))
	switch {
	case errors.Is(err, store.ErrNotFound):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("hosted: tombstone of %s: %w", id, err)
	}
	t, err := store.DecodeTombstone(doc)
	if err != nil {
		return false, nil // not a tombstone this version can vouch for
	}
	sha, published := rowSHA, rowPublishedAt
	sidecarGone := false
	switch m, err := s.d.Store.Sidecar(ctx, id); {
	case err == nil:
		sha, published = m.SHA256, publishedAt(m)
	case errors.Is(err, store.ErrUnreadable):
		return false, nil // a sidecar nobody can read vouches for nothing
	case errors.Is(err, store.ErrNotFound):
		sidecarGone = true
	default:
		return false, fmt.Errorf("hosted: %w", err)
	}
	if sha == "" || sha != t.SHA256 || t.DeletedAt.Before(published) {
		return false, nil
	}
	if sidecarGone {
		// The delete removed the sidecar and stopped before the bytes
		// (Plan P Task 9 review I1): the row and the tombstone agree on
		// what was deleted, so the bytes still there are its.
		there, err := s.d.Store.HasObject(ctx, id)
		if err != nil {
			return false, fmt.Errorf("hosted: %w", err)
		}
		if there {
			gone, err := s.d.Engine.DeleteHostedWithoutSidecar(ctx, id)
			if err != nil || !gone {
				return false, err
			}
			s.log.Info("reconcile finished a delete a crash cut short after the sidecar went: the tombstone names the row's bytes",
				"repo", id.Repo, "key", id.Key, "sha256", sha)
			return true, nil
		}
	}
	gone, err := s.d.Engine.DeleteHostedIfGone(ctx, id)
	if err != nil || !gone {
		return false, err
	}
	s.log.Info("reconcile finished a delete a crash cut short: the tombstone names these bytes",
		"repo", id.Repo, "key", id.Key, "sha256", sha)
	return true, nil
}

// finishOCIDelete is FinishDeleted for a key of a hosted oci repo, which
// leaves no tombstone to vouch for a delete (Plan S ruling S2), the key's
// package lock held (Plan S ruling S88, review 1 m2): a delete removes the
// sidecar, then the bytes, then the row, so a row whose sidecar and bytes
// are both gone is a delete cut short, and the row goes. A sidecar that
// stands, readable or not, over bytes that are gone is a loss, kept and
// reported; bytes that are there are never removed here. A layer's bytes
// are looked for in the shared blobs/ tree too, whether or not its
// reference sidecar is there (Store.HasObject, Plan S ruling S105): a
// layer that lost only its sidecar is reported, and an unreferenced one
// whose bytes stand is the blob collection's to judge.
func (s *Service) finishOCIDelete(ctx context.Context, id store.ID) (bool, error) {
	switch _, err := s.d.Store.Sidecar(ctx, id); {
	case errors.Is(err, store.ErrNotFound):
	case err == nil, errors.Is(err, store.ErrUnreadable):
		return false, nil
	default:
		return false, fmt.Errorf("hosted: %w", err)
	}
	gone, err := s.d.Engine.DeleteHostedIfGone(ctx, id)
	if err != nil || !gone {
		return false, err
	}
	s.log.Info("reconcile finished an oci delete a crash cut short: its sidecar and its bytes were gone", "repo", id.Repo, "key", id.Key)
	return true, nil
}

// RemoveUnanswered removes a hosted object without a sidecar that reconcile
// judged an upload never answered (hosted spec §11), and reports whether it
// did. It takes the key's package lock, then, inside
// Engine.RemoveHostedOrphan, the object's lock, the order of every write
// (Plan P final review I2): a publish of the key holds the package lock
// from its checks to its commit, so the bytes cannot be replaced and
// described between the look and the removal. Under both locks the sidecar
// must still be absent and the file's time still o's; a file written again
// since is store.ErrOrphanChanged, and is left alone.
func (s *Service) RemoveUnanswered(ctx context.Context, o store.Orphan) (done bool, err error) {
	if !o.Hosted || !o.ID.Hosted() {
		return false, nil
	}
	pkg := s.packageOfKey(o.ID)
	defer s.d.Engine.PackageLock(o.ID.Repo, pkg)()
	defer s.bumpIf(&done, o.ID.Repo, pkg)
	return s.d.Engine.RemoveHostedOrphan(ctx, o)
}

// FinishDeletedWithoutRow finishes a delete a crash cut short after the
// sidecar went, when the index has no row to say what the bytes were (Plan P
// final review I1): an index rebuilt since writes no row for an object
// without a sidecar. Under the key's package lock the tombstone is read,
// the sidecar must still be absent, and the bytes are hashed: only when the
// tombstone names that sha256, and is no older than the file's time (the
// publish's stamp), do they go, under the object's lock
// (Engine.RemoveHostedOrphan), and it reports true. Anything else keeps
// them, since present bytes are never removed whatever their sidecar says
// (hosted spec §14): no tombstone, another sha256, a tombstone older than
// the bytes (the same bytes published again), or a file written again
// since o was reported.
func (s *Service) FinishDeletedWithoutRow(ctx context.Context, o store.Orphan) (done bool, err error) {
	if !o.Hosted || !o.ID.Hosted() || o.Reason != store.ReasonNoSidecar {
		return false, nil
	}
	id := o.ID
	pkg := s.packageOfKey(id)
	defer s.d.Engine.PackageLock(id.Repo, pkg)()
	defer s.bumpIf(&done, id.Repo, pkg)
	if s.noTombstones(id.Repo) {
		return s.finishOCIDelete(ctx, id)
	}
	doc, err := s.d.Store.GetRecord(ctx, store.TombstoneKey(id.Repo, id.Key))
	switch {
	case errors.Is(err, store.ErrNotFound):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("hosted: tombstone of %s: %w", id, err)
	}
	t, err := store.DecodeTombstone(doc)
	if err != nil {
		return false, nil // not a tombstone this version can vouch for
	}
	switch _, err := s.d.Store.Sidecar(ctx, id); {
	case errors.Is(err, store.ErrNotFound):
	case err == nil, errors.Is(err, store.ErrUnreadable):
		return false, nil // described again: no longer this pass's to judge
	default:
		return false, fmt.Errorf("hosted: %w", err)
	}
	sha, mod, err := s.d.Store.HashObject(ctx, id)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("hosted: %w", err)
	}
	if !mod.Equal(o.ModTime) || sha != t.SHA256 || t.DeletedAt.Before(mod) {
		return false, nil
	}
	gone, err := s.d.Engine.RemoveHostedOrphan(ctx, o)
	if errors.Is(err, store.ErrOrphanChanged) {
		return false, nil
	}
	if err != nil || !gone {
		return false, err
	}
	s.log.Info("reconcile finished a delete a crash cut short after the sidecar went: the tombstone names the bytes",
		"repo", id.Repo, "key", id.Key, "sha256", sha)
	return true, nil
}

// packageOfKey is the package lock's name of a hosted key: PackageOf for a
// configured repo, the key itself for a repo that has left the
// configuration, as for raw (FinishDeleted does the same).
func (s *Service) packageOfKey(id store.ID) string {
	if repo := s.d.Config.Repo(id.Repo); repo != nil {
		return PackageOf(repo, id.Key)
	}
	return id.Key
}

// AcceptReport is what AcceptMissing removed.
type AcceptReport struct {
	Repo string `json:"repo"`
	// Objects is the lost objects whose sidecar and row went; Pointers the
	// tags and dist-tags that pointed to nothing. Keys names up to 100 of the
	// objects; Truncated says there were more.
	Objects   int      `json:"objects"`
	Pointers  int      `json:"pointers"`
	Keys      []string `json:"keys,omitempty"`
	Truncated bool     `json:"truncated,omitempty"`
}

// AcceptMissing removes what reconcile reported as lost in a hosted repo
// (hosted spec §11): the sidecars and rows of objects whose bytes are gone,
// and the pointers whose target is gone. It finds them first, then writes
// reconcile.accept_missing with the counts and the candidate keys, the held
// ones named apart (stage "planned"), fail closed: when the record cannot be written nothing is
// removed (ErrUnaudited). Each object is looked at again under its lock
// before it goes (Engine.DeleteHostedIfGone), so that an object restored in
// the meantime, or a commit in progress, stays. A second record then names
// what was removed (stage "done", or failed with the error), since a
// candidate restored in between is kept and the first record alone would
// name it as accepted (review M8). No tombstone is written: the key was not
// deleted by anybody.
func (s *Service) AcceptMissing(ctx context.Context, c authz.Caller, repo *config.Repo) (AcceptReport, error) {
	rep := AcceptReport{Repo: repo.Name}
	if err := s.hostedRepo(repo); err != nil {
		return rep, err
	}
	if !s.IndexReady() {
		return rep, ErrIndexNotReady
	}
	lost, held, err := s.lostObjects(ctx, repo.Name)
	if err != nil {
		return rep, err
	}
	dangling, err := s.DanglingPointers(ctx, repo)
	if err != nil {
		return rep, err
	}
	listed := lost
	if len(listed) > maxListedKeys {
		listed, rep.Truncated = listed[:maxListedKeys], true
	}
	detail := map[string]any{"stage": "planned", "objects": len(lost), "pointers": len(dangling), "keys": listed}
	if rep.Truncated {
		detail["truncated"] = true
	}
	// A held object's loss is accepted like any other, and its hold goes
	// with its sidecar: the record names those keys, so that clearing a
	// hold is never silent (Plan P final review F5).
	if len(held) > 0 {
		if len(held) > maxListedKeys {
			held, detail["held_truncated"] = held[:maxListedKeys], true
		}
		detail["held"] = held
	}
	rep.Truncated = false
	if err := s.d.Audit.Audit(ctx, c, audit.ActionReconcileAcceptMissing, repo.Name, "", audit.ResultOK, detail); err != nil {
		return rep, fmt.Errorf("%w: %w", ErrUnaudited, err)
	}
	cctx := context.WithoutCancel(ctx)
	var failures []error
	for _, key := range lost {
		gone, err := s.d.Engine.DeleteHostedIfGone(cctx, store.ID{Repo: repo.Name, Upstream: store.HostedUpstream, Key: key})
		switch {
		case err != nil:
			failures = append(failures, fmt.Errorf("%s: %w", key, err))
		case gone:
			s.gens.bump(repo.Name, PackageOf(repo, key))
			rep.Objects++
			if len(rep.Keys) < maxListedKeys {
				rep.Keys = append(rep.Keys, key)
			}
		}
	}
	rep.Truncated = rep.Objects > len(rep.Keys)
	exists := s.targets[repo.Format]
	for _, p := range dangling {
		switch removed, err := s.removeDangling(cctx, repo, p, exists); {
		case err != nil:
			failures = append(failures, fmt.Errorf("%s/%s/%s: %w", p.Kind, p.Scope, p.Name, err))
		case removed:
			rep.Pointers++
		}
	}
	// Best effort: the removals are made, and the first record said that
	// they would be.
	done := map[string]any{"stage": "done", "objects": rep.Objects, "pointers": rep.Pointers, "keys": rep.Keys}
	if rep.Truncated {
		done["truncated"] = true
	}
	result := audit.ResultOK
	err = errors.Join(failures...)
	if err != nil {
		result, done["error"] = audit.ResultFailed, err.Error()
	}
	if aerr := s.d.Audit.Audit(cctx, c, audit.ActionReconcileAcceptMissing, repo.Name, "", result, done); aerr != nil {
		s.log.Warn("what accept-missing removed could not be audited", "repo", repo.Name, "err", aerr)
	}
	if err != nil {
		return rep, fmt.Errorf("hosted: accept missing: %w", err)
	}
	return rep, nil
}

// lostObjects lists the keys of a hosted repo whose bytes are not there
// (Store.HasObject, whatever the sidecar says): the rows the index has for
// them, and the sidecars it has none for (a rebuild indexes complete objects
// only). held is those of them under a hold, by their row or their
// sidecar.
func (s *Service) lostObjects(ctx context.Context, repo string) (out, held []string, err error) {
	seen := map[string]bool{}
	after := ""
	for {
		rows, err := s.d.Index.HostedRows(repo, after, unitPage)
		if err != nil {
			return nil, nil, fmt.Errorf("hosted: %w", err)
		}
		for _, row := range rows {
			if err := ctx.Err(); err != nil {
				return nil, nil, err
			}
			// Only bytes that are not there are lost: an object whose
			// sidecar cannot be read, or that does not carry its stamp, is
			// there, and accepting its loss would destroy it (Plan P
			// re-review N2).
			there, err := s.d.Store.HasObject(ctx, store.ID{Repo: repo, Upstream: store.HostedUpstream, Key: row.Key})
			if err != nil {
				return nil, nil, fmt.Errorf("hosted: %w", err)
			}
			seen[row.Key] = true
			if !there {
				out = append(out, row.Key)
				if row.Hold != "" {
					held = append(held, row.Key)
				}
			}
		}
		if len(rows) < unitPage {
			break
		}
		after = rows[len(rows)-1].Key
	}
	// The whole store is walked for the sidecars no row names: accepting a
	// loss is rare, and the walk is what reconcile itself does.
	_, err = s.d.Store.Orphans(ctx, 0, func(o store.Orphan) error {
		if o.Hosted && o.Reason == store.ReasonNoObject && o.ID.Repo == repo && !seen[o.ID.Key] {
			seen[o.ID.Key] = true
			if there, err := s.d.Store.HasObject(ctx, o.ID); err != nil || there {
				return err
			}
			out = append(out, o.ID.Key)
			if m, err := s.d.Store.Sidecar(ctx, o.ID); err == nil && m.Record != nil && m.Record.Hold != nil {
				held = append(held, o.ID.Key)
			}
		}
		return nil
	})
	if err != nil {
		s.log.Warn("accept missing could not examine part of the store", "repo", repo, "err", err)
	}
	return out, held, ctx.Err()
}

// removeDangling removes one pointer whose target is gone, under the package
// lock of its scope, after looking at the target again: a publish can have
// brought it back.
func (s *Service) removeDangling(ctx context.Context, repo *config.Repo, p index.Pointer, exists PointerTarget) (bool, error) {
	defer s.d.Engine.PackageLock(repo.Name, p.Scope)()
	if exists != nil {
		there, err := exists(ctx, repo, p)
		if err != nil || there {
			return false, err
		}
	}
	if err := s.d.Store.DeleteRecord(ctx, store.PointerKey(repo.Name, p.Kind, p.Scope, p.Name)); err != nil {
		return false, err
	}
	s.gens.bump(repo.Name, p.Scope)
	// A pointer row left behind is the hosted resync's to remove, as every
	// other failed hosted index write is (Plan Q final review I2; Plan S,
	// an R gap: this one was only logged).
	s.d.Engine.HostedIndexFailed("delete pointer", store.ID{Repo: repo.Name, Upstream: store.HostedUpstream, Key: store.PointerKey(repo.Name, p.Kind, p.Scope, p.Name)},
		s.d.Index.DeletePointer(repo.Name, p.Kind, p.Scope, p.Name))
	return true, nil
}

// bumpIf bumps a package's generation when a removal of reconcile's was made
// (Plan Q ruling Q12): the repo's root listing reads the index rows it
// removed. It runs deferred, under the package lock.
func (s *Service) bumpIf(done *bool, repo, pkg string) {
	if *done {
		s.gens.bump(repo, pkg)
	}
}
