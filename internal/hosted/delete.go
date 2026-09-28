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
	// A delete that could not leave its tombstone does not start: it would
	// be audited, then fail, and a retry would fail the same (review I3).
	if err := s.tombstoneRoom(ctx, repo.Name, key); err != nil {
		if errors.Is(err, ErrTombstoneConflict) && reason == store.TombstoneDelete {
			s.auditRefused(ctx, c, action, repo.Name, key, map[string]any{"sha256": m.SHA256, "reason": "tombstone conflict"})
		}
		return err
	}
	return s.deleteLocked(ctx, c, repo, unitObject{ID: id, Meta: m, Undescribed: undescribed}, action, reason)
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
// release. It is Delete for a unit, under the unit's package lock taken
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
	n := 0
	for _, o := range lu.objects {
		if err := s.deleteLocked(cctx, c, repo, o, audit.ActionDelete, store.TombstoneDelete); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}
