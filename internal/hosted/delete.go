package hosted

import (
	"context"
	"errors"
	"fmt"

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
// read_only freezes the repo (review I6).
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
	// A read-only repo is frozen: a client's delete and retention's alike
	// (review I6).
	if repo.ReadOnly {
		return ErrReadOnly
	}
	action := audit.ActionDelete
	switch reason {
	case store.TombstoneDelete:
	case store.TombstoneRetention:
		action = audit.ActionRetentionDelete
	default:
		return fmt.Errorf("hosted: delete reason %q (delete or retention)", reason)
	}

	// The package is the record's, read once to know which lock to take and
	// again under it: what is deleted is what the lock protects.
	m, _, err := s.statDescribed(ctx, id)
	if err != nil {
		return err
	}
	defer s.d.Engine.PackageLock(repo.Name, packageOf(m))()
	m, undescribed, err := s.statDescribed(ctx, id)
	if err != nil {
		return err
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
// restamp` repairs it.
func (s *Service) stat(ctx context.Context, id store.ID) (*store.Meta, error) {
	m, err := s.d.Store.Stat(ctx, id)
	switch {
	case err == nil:
		return m, nil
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

// packageOf is the package lock's name of a stored object: its record's
// package, which Publish set from the upload's.
func packageOf(m *store.Meta) string {
	if m.Record == nil {
		return ""
	}
	return m.Record.Package
}
