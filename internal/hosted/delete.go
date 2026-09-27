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
	return s.delete(ctx, c, repo, key, reason, nil)
}

// delete is Delete of a key decided earlier when want is set: a retention
// plan's (review I2). Under the package lock, a key that is no longer that
// object, other bytes or the same published again, is ErrChanged, and one
// that does not match its sidecar is ErrUndescribed (review M9): what was
// decided about one object is never done to another, nor to bytes nobody
// can vouch for.
func (s *Service) delete(ctx context.Context, c authz.Caller, repo *config.Repo, key, reason string, want *UnitKey) error {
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

	// The package is the record's, read once to know which lock to take and
	// again under it: what is deleted is what the lock protects.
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
	m, _, err := s.statDescribed(ctx, id)
	if err != nil {
		return refused(err)
	}
	defer s.d.Engine.PackageLock(repo.Name, packageOf(m))()
	m, undescribed, err := s.statDescribed(ctx, id)
	if err != nil {
		return refused(err)
	}
	if want != nil {
		if m.SHA256 != want.SHA256 || !publishedAt(m).Equal(want.PublishedAt) {
			return fmt.Errorf("%w: %s", ErrChanged, key)
		}
		if undescribed {
			return fmt.Errorf("%w: %s", ErrUndescribed, key)
		}
	}
	// A hold exempts its unit from every retention rule (hosted spec §9.5)
	// and from every delete (Plan P ruling R28). The plan already kept what
	// was held when it was made; this is the hold set since, read under the
	// lock the hold is written under.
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
	detail := map[string]any{"sha256": m.SHA256, "size": m.Size, "reason": reason}
	if undescribed {
		// The sha256 and the size are the sidecar's: the bytes removed are
		// not the ones it describes (re-review N4b), an interrupted
		// overwrite's or a copy that lost its times.
		detail["undescribed"] = true
	}
	if err := s.d.Audit.Audit(ctx, c, action, repo.Name, key, audit.ResultOK, detail); err != nil {
		return fmt.Errorf("%w: %w", ErrUnaudited, err)
	}
	// The record is written: what it says is done even if the client has
	// gone in the meantime.
	cctx := context.WithoutCancel(ctx)
	failed := func(err error) error {
		fd := map[string]any{"sha256": m.SHA256, "reason": reason, "error": err.Error()}
		if aerr := s.d.Audit.Audit(cctx, c, action, repo.Name, key, audit.ResultFailed, fd); aerr != nil {
			s.log.Warn("a failed delete could not be audited", "repo", repo.Name, "key", key, "err", aerr)
		}
		return err
	}

	t := store.Tombstone{Repo: repo.Name, Key: key, DeletedAt: s.now().UTC(), DeletedBy: publisher(c), SHA256: m.SHA256, Reason: reason}
	doc, err := t.Encode()
	if err != nil {
		return failed(fmt.Errorf("hosted: %w", err))
	}
	if err := s.d.Store.PutRecord(cctx, t.RecordKey(), doc); err != nil {
		return failed(fmt.Errorf("hosted: tombstone of %s: %w", id, err))
	}
	if err := s.d.Index.PutTombstone(index.TombstoneFromRecord(&t)); err != nil {
		s.log.Warn("index write failed", "op", "put tombstone", "id", id.String(), "err", err)
	}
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
