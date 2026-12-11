package hosted

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/zone33hq/kissmirror/internal/audit"
	"github.com/zone33hq/kissmirror/internal/authz"
	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/index"
	"github.com/zone33hq/kissmirror/internal/store"
)

// Delete removes one key of a hosted repo and leaves its tombstone (hosted
// spec §8.1, §9.3). reason is store.TombstoneDelete for a client's DELETE,
// audited as `delete`, or store.TombstoneRetention for retention, audited as
// `retention.delete` (one record per key; a unit of several keys gets one
// per key). A delete of a read-only repo is ErrReadOnly, retention's too:
// read_only freezes the repo (review I6); a client's is audited as refused. Nothing deletes a held object
// (a *HeldError, which is ErrHeld): a hold that the delete level could
// bypass would not be a hold (Plan P ruling R28). A client's refused delete
// is audited as `delete` refused; retention skips the unit.
//
// The order is: the package lock, the audit record (fail closed), the
// tombstone record, then the object. The tombstone goes first: a crash in
// between leaves a tombstone over a live object, which blocks the name's
// reuse and loses nothing, and a delete retried finds the object and
// finishes. The reverse would free the name of something deleted, and a
// republish under it would pass for the original.
//
// An npm tarball is its version (Plan R rulings R9, R11): a client's delete
// of it first moves its package's dist-tags away from the version
// (retagLocked: each audited, fail closed, latest moved to the highest
// version left), which reads the index, so it answers ErrIndexNotReady while
// the index cannot; once every check has passed the delete goes through
// whatever the client does (Plan Q final review I1). Retention's delete of a
// dist-tagged version is ErrTagged: a tag protects it (hosted spec §9.2).
// The version's tags move first, each move audited and made before the
// version's own delete record is written (Plan R final review M2): a delete
// whose record then cannot be written (ErrUnaudited), or whose tombstone
// cannot, leaves the version live with its tags moved away from it. That
// loses nothing, as the version is still there and a dist-tag add points a
// tag at it again, and the delete run again finishes it. An npm key that is
// another version's only under ASCII case folding is ErrNotFound, read from
// the index before the store (Plan R final review M4).
func (s *Service) Delete(ctx context.Context, c authz.Caller, repo *config.Repo, key, reason string) error {
	if err := s.hostedRepo(repo); err != nil {
		return err
	}
	id, err := hostedID(repo.Name, key)
	if err != nil {
		return err
	}
	action := audit.ActionDelete
	switch reason {
	case store.TombstoneDelete:
	case store.TombstoneRetention:
		action = audit.ActionRetentionDelete
	default:
		return fmt.Errorf("hosted: delete reason %q (delete or retention)", reason)
	}
	if repo.Format == config.FormatOCI {
		// A manifest goes with its tags, and never from under an index;
		// a layer goes only by the blob collection (Plan S ruling S14).
		return s.deleteOCIKey(ctx, c, repo, key, reason)
	}
	// A read-only repo is frozen: a client's delete and retention's alike
	// (review I6). A client's is audited as refused, since its caller passed
	// admission holding delete (Plan P final review, ruling R-T8 reversed);
	// retention skips the repo, as for a hold.
	if repo.ReadOnly {
		if reason == store.TombstoneDelete {
			s.auditRefused(ctx, c, action, repo.Name, key, map[string]any{"reason": "read_only"})
		}
		return ErrReadOnly
	}
	tagged := pointerKind(repo.Format) != ""
	if tagged && !s.IndexReady() {
		return ErrIndexNotReady
	}
	// An npm key that is another version's under ASCII case folding is no
	// version, read from the index before the store, whose case-insensitive
	// filesystem would find the other's files and answer them unreadable
	// (Plan R final review M4).
	switch folded, err := s.FoldedVersion(ctx, repo, key); {
	case err != nil:
		return err
	case folded:
		return fmt.Errorf("%w: %s", ErrNotFound, key)
	}

	// A sidecar that cannot be read says nothing of what was published
	// there: the key is refused like a PUT, a hold or a release of it, 409
	// with what to do, and a client's refusal is audited (Plan P final
	// review M3).
	refused := func(err error) error {
		if errors.Is(err, ErrUnreadable) && reason == store.TombstoneDelete {
			s.auditRefused(ctx, c, action, repo.Name, key, map[string]any{"reason": "unreadable"})
		}
		return err
	}
	// The package is the record's, read once to know which lock to take and
	// again under it: what is deleted is what the lock protects (Plan Q
	// ruling Q3).
	undescribed := false
	unlock, m, err := s.lockRecord(repo.Name, func() (*store.Meta, error) {
		m, und, err := s.statDescribed(ctx, id)
		undescribed = und
		return m, err
	})
	if err != nil {
		return refused(err)
	}
	defer unlock()
	// A hold exempts its unit from every retention rule (hosted spec §9.5)
	// and from every delete (Plan P ruling R28), read under the lock the
	// hold is written under.
	if m.Record != nil && m.Record.Hold != nil {
		held := &HeldError{Key: key, Reason: m.Record.Hold.Reason}
		if reason == store.TombstoneDelete {
			s.auditRefused(ctx, c, action, repo.Name, key, map[string]any{
				"sha256": m.SHA256, "reason": "held", "hold_reason": m.Record.Hold.Reason})
		}
		return held
	}
	// When the repo is npm, the record's Package must match the key's
	// package: a foreign or empty package must not choose the lock
	// (Plan R review I1).
	if repo.Format == config.FormatNPM && m.Record != nil {
		if recordPkg := m.Record.Package; recordPkg != PackageOf(repo, key) {
			if reason == store.TombstoneDelete {
				s.auditRefused(ctx, c, action, repo.Name, key, map[string]any{
					"sha256": m.SHA256, "reason": "invalid package"})
			}
			return fmt.Errorf("%w: the record's package %q does not match the key's package", ErrInternal, recordPkg)
		}
	}
	// A delete that could not leave its tombstone does not start: it would
	// be audited, then fail, and a retry would fail the same (review I3).
	if err := s.tombstoneRoom(ctx, repo.Name, key); err != nil {
		if errors.Is(err, ErrTombstoneConflict) && reason == store.TombstoneDelete {
			s.auditRefused(ctx, c, action, repo.Name, key, map[string]any{"sha256": m.SHA256, "reason": "tombstone conflict"})
		}
		return err
	}
	if version := recordVersion(m); tagged && version != "" {
		gone := map[string]bool{version: true}
		if reason == store.TombstoneRetention {
			switch why, err := s.taggedLocked(repo, packageOf(m), gone); {
			case err != nil:
				return err
			case why != "":
				return fmt.Errorf("%w: %s (%s)", ErrTagged, key, why)
			}
		} else {
			ctx = context.WithoutCancel(ctx)
			if err := s.retagLocked(ctx, c, repo, packageOf(m), gone); err != nil {
				return err
			}
		}
	}
	return s.deleteLocked(ctx, c, repo, unitObject{ID: id, Meta: m, Undescribed: undescribed}, action, reason)
}

// recordVersion is the version a stored object's record names, "" for none.
func recordVersion(m *store.Meta) string {
	if m.Record == nil {
		return ""
	}
	return m.Record.Version
}

// deleteLocked deletes one object whose package lock the caller holds, and
// which the caller checked (a hold, a tombstone that can be written): the
// audit record (fail closed), the tombstone record, then the object.
func (s *Service) deleteLocked(ctx context.Context, c authz.Caller, repo *config.Repo, o unitObject, action, reason string) error {
	id, m := o.ID, o.Meta
	detail := map[string]any{"sha256": m.SHA256, "size": m.Size, "reason": reason}
	if o.Undescribed {
		// The sha256 and the size are the sidecar's: the bytes removed are
		// not the ones it describes (re-review N4b), an interrupted
		// overwrite's or a copy that lost its times.
		detail["undescribed"] = true
	}
	if err := s.d.Audit.Audit(ctx, c, action, repo.Name, id.Key, audit.ResultOK, detail); err != nil {
		return fmt.Errorf("%w: %w", ErrUnaudited, err)
	}
	// From here the pages of the package change, or may have changed when
	// a step fails: they are rendered again once it is done, still under
	// the caller's lock (Plan Q ruling Q12).
	defer s.gens.bump(repo.Name, packageOf(m))
	// The record is written: what it says is done even if the client has
	// gone in the meantime.
	cctx := context.WithoutCancel(ctx)
	failed := func(err error) error {
		fd := map[string]any{"sha256": m.SHA256, "reason": reason, "error": err.Error()}
		if aerr := s.d.Audit.Audit(cctx, c, action, repo.Name, id.Key, audit.ResultFailed, fd); aerr != nil {
			s.log.Warn("a failed delete could not be audited", "repo", repo.Name, "key", id.Key, "err", aerr)
		}
		return err
	}

	if s.noTombstones(repo.Name) {
		// A content-addressed key leaves none (Plan S ruling S2): the audit
		// record is the history, and the same bytes may come back.
		if err := s.d.Engine.DeleteHosted(cctx, id); err != nil {
			return failed(fmt.Errorf("hosted: delete %s: %w", id, err))
		}
		return nil
	}
	t := store.Tombstone{Repo: repo.Name, Key: id.Key, DeletedAt: s.now().UTC(), DeletedBy: publisher(c), SHA256: m.SHA256, Reason: reason}
	doc, err := t.Encode()
	if err != nil {
		return failed(fmt.Errorf("hosted: %w", err))
	}
	if err := s.d.Store.PutRecord(cctx, t.RecordKey(), doc); err != nil {
		return failed(fmt.Errorf("hosted: tombstone of %s: %w", id, err))
	}
	// A tombstone the index does not have lets a respelling of the file
	// through: the hosted part of the index is then stale until the hosted
	// resync restores it (Plan Q final review I2).
	s.d.Engine.HostedIndexFailed("put tombstone", id, s.d.Index.PutTombstone(index.TombstoneFromRecord(&t)))
	if err := s.d.Engine.DeleteHosted(cctx, id); err != nil {
		return failed(fmt.Errorf("hosted: delete %s: %w", id, err))
	}
	return nil
}

// stat reads the sidecar of a hosted object; a key that holds nothing is
// ErrNotFound. An object on disk that does not carry its sidecar's stamp
// reads as not found, as it does for every reader, until `kissmirror index
// restamp` repairs it. A sidecar that cannot be read is an
// *UnreadableError, not "not found" (Plan P final review M3), although
// store.ErrUnreadable wraps store.ErrNotFound: it is an original all the
// same.
func (s *Service) stat(ctx context.Context, id store.ID) (*store.Meta, error) {
	m, err := s.d.Store.Stat(ctx, id)
	switch {
	case err == nil:
		return m, nil
	case errors.Is(err, store.ErrUnreadable):
		return nil, &UnreadableError{Key: id.Key}
	case errors.Is(err, store.ErrNotFound):
		return nil, fmt.Errorf("%w: %s", ErrNotFound, id.Key)
	}
	return nil, fmt.Errorf("hosted: %w", err)
}

// statDescribed is stat for a delete: an object that does not match its
// sidecar (an interrupted overwrite, Plan P ruling R24) is deleted like any
// other, the sidecar saying what was published there, which is what the
// audit record and the tombstone name (Plan P ruling R25: "or delete it").
// It reports whether the object is undescribed.
func (s *Service) statDescribed(ctx context.Context, id store.ID) (*store.Meta, bool, error) {
	if m, err := s.d.Store.Stat(ctx, id); errors.Is(err, store.ErrNotDescribed) && m != nil {
		return m, true, nil
	}
	m, err := s.stat(ctx, id)
	return m, false, err
}

// publishedAt is when a stored object was published: its record's time, the
// one its index row carries.
func publishedAt(m *store.Meta) time.Time {
	if m.Record == nil {
		return time.Time{}
	}
	return m.Record.PublishedAt
}

// packageOf is the package lock's name of a stored object: its record's
// package, which Publish set from the upload's.
func packageOf(m *store.Meta) string {
	if m.Record == nil {
		return ""
	}
	return m.Record.Package
}

// DeleteUnit deletes every object of a unit of a hosted repo and leaves a
// tombstone for each (Plan Q ruling Q33): `kissmirror pypi delete`, a whole
// release, or an npm version's unpublish (Plan R ruling R11), which first
// moves its package's dist-tags away from it (retagLocked, audited, fail
// closed). It is Delete for a unit, under the unit's package lock taken
// once (Plan Q ruling Q4): every object is looked at before the first goes,
// and a hold on any, or a tombstone that could not be written, refuses the
// whole unit, audited as a refused delete of the unit. Each object then
// gets its own delete record, written before it goes (fail closed per key);
// a failure stops the unit there, and is returned with the count of what
// went. A read_only repo is ErrReadOnly, audited as refused.
func (s *Service) DeleteUnit(ctx context.Context, c authz.Caller, repo *config.Repo, unit string) (int, error) {
	if err := s.hostedRepo(repo); err != nil {
		return 0, err
	}
	if repo.ReadOnly {
		s.auditRefused(ctx, c, audit.ActionDelete, repo.Name, unit, map[string]any{"reason": "read_only"})
		return 0, ErrReadOnly
	}
	if repo.Format == config.FormatOCI {
		// A tag unit is its tag, then its manifest if nothing keeps it
		// (Plan S ruling S12).
		return s.deleteOCIUnitAdmin(ctx, c, repo, unit)
	}
	unlock, lu, err := s.lockUnit(ctx, repo, unit)
	if err != nil {
		if errors.Is(err, ErrUnreadable) {
			s.auditRefused(ctx, c, audit.ActionDelete, repo.Name, unit, map[string]any{"reason": "unreadable"})
		}
		return 0, err
	}
	defer unlock()
	for _, o := range lu.objects {
		if r := o.Meta.Record; r != nil && r.Hold != nil {
			s.auditRefused(ctx, c, audit.ActionDelete, repo.Name, lu.Name, map[string]any{
				"reason": "held", "hold_reason": r.Hold.Reason, "key": o.ID.Key})
			return 0, &HeldError{Key: lu.Name, Reason: r.Hold.Reason}
		}
		// When the repo is npm, the record's Package must match the key's
		// package (Plan R review I1).
		if repo.Format == config.FormatNPM {
			if r := o.Meta.Record; r != nil && r.Package != PackageOf(repo, o.ID.Key) {
				s.auditRefused(ctx, c, audit.ActionDelete, repo.Name, lu.Name, map[string]any{
					"reason": "invalid package", "key": o.ID.Key})
				return 0, fmt.Errorf("%w: the record's package %q does not match the key's package", ErrInternal, r.Package)
			}
		}
		if err := s.tombstoneRoom(ctx, repo.Name, o.ID.Key); err != nil {
			if errors.Is(err, ErrTombstoneConflict) {
				s.auditRefused(ctx, c, audit.ActionDelete, repo.Name, lu.Name, map[string]any{"reason": "tombstone conflict", "key": o.ID.Key})
			}
			return 0, err
		}
	}
	// Every object is checked: the unit goes whole even if the client goes
	// away, as a yank or a hold does (Plan Q final review I1). A record
	// written with a cancelled context would fail (audit.Log.Write answers
	// ctx.Err() first) and leave the release half deleted.
	cctx := context.WithoutCancel(ctx)
	if err := s.retagLocked(cctx, c, repo, lu.pkg, unitVersions(lu.objects)); err != nil {
		return 0, err
	}
	n := 0
	for _, o := range lu.objects {
		if err := s.deleteLocked(cctx, c, repo, o, audit.ActionDelete, store.TombstoneDelete); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// unitVersions are the versions the records of a unit's objects name.
func unitVersions(objects []unitObject) map[string]bool {
	out := map[string]bool{}
	for _, o := range objects {
		if v := recordVersion(o.Meta); v != "" {
			out[v] = true
		}
	}
	return out
}

// DeletePackage deletes every version of a package of a hosted npm repo and
// leaves a tombstone for each (Plan R ruling R11): `npm unpublish <name>
// --force`, and npm's unpublish of a package's last version. Under the
// package lock, taken once, every object of the package is looked at before
// the first goes: a hold on any, a sidecar that cannot be read or a
// tombstone that could not be written refuses the whole package, audited as
// a refused delete of it. Once every object is checked the package goes
// whole, whatever the client does (Plan Q final review I1): its dist-tags
// first, each audited tag.delete, fail closed, then each version with its
// own delete record. It returns how many objects went; a failure stops
// there, and is returned with the count, as a *PartialError once something
// went (Plan R ruling R36). A package with no object left is
// ErrNotFound. It reads the index (ErrIndexNotReady); a read_only repo is
// ErrReadOnly, audited as refused.
func (s *Service) DeletePackage(ctx context.Context, c authz.Caller, repo *config.Repo, pkg string) (int, error) {
	if err := s.hostedRepo(repo); err != nil {
		return 0, err
	}
	if repo.Format == config.FormatOCI {
		// An image's manifests go one by one (DeleteManifest, retention, an
		// admin's DeleteUnit), which keep immutable tags, holds and the
		// children of a kept index; a whole-package delete would pass over
		// all three (Plan S ruling S121).
		return 0, fmt.Errorf("%w: the oci repo %s deletes an image's manifests one by one, not the image at once (kissmirror oci delete %s <image>:<tag>)", ErrInvalid, repo.Name, repo.Name)
	}
	kind := pointerKind(repo.Format)
	prefix, ok := packagePrefix(repo, pkg)
	if kind == "" || !ok {
		return 0, fmt.Errorf("%w: %.220q is no package of the %s repo %s", ErrInvalid, pkg, repo.Format, repo.Name)
	}
	if _, err := hostedID(repo.Name, prefix+"x"); err != nil {
		return 0, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	refused := func(detail map[string]any) {
		s.auditRefused(ctx, c, audit.ActionDelete, repo.Name, pkg, detail)
	}
	if repo.ReadOnly {
		refused(map[string]any{"reason": "read_only"})
		return 0, ErrReadOnly
	}
	if !s.IndexReady() {
		return 0, ErrIndexNotReady
	}
	defer s.d.Engine.PackageLock(repo.Name, pkg)()
	rows, err := packageRows(ctx, s.d.Index, repo.Name, prefix, "the package "+pkg, maxProjectFiles)
	if err != nil {
		return 0, err
	}
	var objects []unitObject
	for _, row := range rows {
		id := store.ID{Repo: repo.Name, Upstream: store.HostedUpstream, Key: row.Key}
		m, undescribed, err := s.statDescribed(ctx, id)
		switch {
		case errors.Is(err, ErrNotFound):
			continue
		case errors.Is(err, ErrUnreadable):
			refused(map[string]any{"reason": "unreadable", "key": row.Key})
			return 0, err
		case err != nil:
			return 0, err
		}
		if p := packageOf(m); p != pkg {
			return 0, fmt.Errorf("%w: %s names the package %q, not %q", ErrInternal, row.Key, p, pkg)
		}
		if r := m.Record; r != nil && r.Hold != nil {
			refused(map[string]any{"reason": "held", "hold_reason": r.Hold.Reason, "key": row.Key})
			return 0, &HeldError{Key: NPMUnit(pkg, r.Version), Reason: r.Hold.Reason}
		}
		if err := s.tombstoneRoom(ctx, repo.Name, row.Key); err != nil {
			if errors.Is(err, ErrTombstoneConflict) {
				refused(map[string]any{"reason": "tombstone conflict", "key": row.Key})
			}
			return 0, err
		}
		objects = append(objects, unitObject{ID: id, Meta: m, Undescribed: undescribed})
	}
	if len(objects) == 0 {
		return 0, fmt.Errorf("%w: %s", ErrNotFound, pkg)
	}
	// Every object is checked: the package goes whole (Plan Q final review
	// I1), its tags first, every one of them, whatever it points to. This
	// read alone is not bounded by maxPackageTags (Plan R final review I1):
	// a whole-package delete is the remedy for a package over the bound,
	// which only records written before it can make, and removes them all.
	cctx := context.WithoutCancel(ctx)
	ps, err := s.d.Index.Pointers(repo.Name, kind, pkg)
	if err != nil {
		return 0, fmt.Errorf("hosted: %w", err)
	}
	changes := make([]tagChange, 0, len(ps))
	for _, p := range ps {
		changes = append(changes, tagChange{name: p.Name, old: p.Target})
	}
	if _, err := s.auditTags(cctx, c, repo.Name, pkg, changes); err != nil {
		return 0, err
	}
	if err := s.applyTagsLocked(cctx, c, repo, kind, pkg, changes); err != nil {
		return 0, err
	}
	n := 0
	for _, o := range objects {
		if err := s.deleteLocked(cctx, c, repo, o, audit.ActionDelete, store.TombstoneDelete); err != nil {
			if n == 0 && len(changes) == 0 {
				return 0, err
			}
			return n, &PartialError{Package: pkg, Deleted: n, Total: len(objects), Tags: len(changes), Err: err}
		}
		n++
	}
	return n, nil
}

// PartialError is a package's delete that stopped after some of it went
// (Plan R ruling R36, as Plan Q final review M7 for a pypi release): its
// dist-tags were removed, and Deleted of its Total versions deleted, each
// with its record and its tombstone. Err is what stopped it, whose kind, and
// so whose answer, the error keeps; the delete run again finishes it.
type PartialError struct {
	Package        string
	Deleted, Total int
	// Tags is how many dist-tags were removed.
	Tags int
	Err  error
}

func (e *PartialError) Error() string {
	was := "were"
	if e.Deleted == 1 {
		was = "was"
	}
	return fmt.Sprintf("hosted: %d of the %d versions of %s %s deleted, and its %d dist-tags removed, before the delete stopped "+
		"(running it again finishes it): %v", e.Deleted, e.Total, e.Package, was, e.Tags, e.Err)
}

func (e *PartialError) Unwrap() error { return e.Err }
