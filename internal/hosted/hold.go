package hosted

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/jonhicks/kissmirror/internal/audit"
	"github.com/jonhicks/kissmirror/internal/authz"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/store"
)

// Holds and tombstone removals (hosted spec §9.3, §9.5). Both are admin
// operations (§7.1): the admin API and the admin UI check the right, and
// this package audits them, fail closed, like every other change.

// maxHoldReason bounds a hold's reason, which goes into every sidecar of the
// unit, the index and the audit record.
const maxHoldReason = 1000

// Hold exempts a unit of a hosted repo from every retention rule (hosted spec
// §9.5): its hold, who set it, when and why, is written into the record of
// each of its objects, and the plan shows it. A unit already held gets the
// new reason. The hold record is audited first; when it cannot be written
// nothing is held (ErrUnaudited).
func (s *Service) Hold(ctx context.Context, c authz.Caller, repo *config.Repo, unit, reason string) error {
	reason = strings.TrimSpace(reason)
	switch {
	case reason == "":
		return fmt.Errorf("%w: a hold needs a reason", ErrInvalid)
	case len(reason) > maxHoldReason || !utf8.ValidString(reason) || strings.IndexFunc(reason, unprintable) >= 0:
		return fmt.Errorf("%w: a hold's reason is one line of at most %d bytes, without control characters", ErrInvalid, maxHoldReason)
	}
	u, err := s.unit(ctx, repo, unit)
	if err != nil {
		return err
	}
	// A sidecar that cannot be read cannot carry a hold: the refusal comes
	// before the record (re-review N4).
	for _, k := range u.Keys {
		if _, err := s.statRecord(ctx, k.ID); errors.Is(err, ErrUnreadable) {
			return err
		}
	}
	detail := map[string]any{"reason": reason, "objects": len(u.Keys)}
	if err := s.d.Audit.Audit(ctx, c, audit.ActionHold, repo.Name, u.Name, audit.ResultOK, detail); err != nil {
		return fmt.Errorf("%w: %w", ErrUnaudited, err)
	}
	h := &store.Hold{By: c.Principal.Name, At: s.now().UTC(), Reason: reason}
	return s.setHold(ctx, c, repo, u, audit.ActionHold, h)
}

// unprintable reports the characters a hold's reason may not hold (Plan P
// final review F2): every control character, as auth's text validation
// refuses them (a tab, an escape sequence and a newline alike can forge or
// garble a line of a text log or a terminal), and the Unicode line and
// paragraph separators, which some readers break lines at.
func unprintable(r rune) bool {
	return unicode.IsControl(r) || r == '\u2028' || r == '\u2029'
}

// Release lifts a unit's hold (hosted spec §9.5); a unit none of whose
// objects is held is ErrNotHeld. The release record is audited first, fail
// closed.
func (s *Service) Release(ctx context.Context, c authz.Caller, repo *config.Repo, unit string) error {
	u, err := s.unit(ctx, repo, unit)
	if err != nil {
		return err
	}
	held := ""
	for _, k := range u.Keys {
		m, err := s.statRecord(ctx, k.ID)
		if err != nil {
			return err
		}
		if m.Record != nil && m.Record.Hold != nil {
			held = m.Record.Hold.Reason
			break
		}
	}
	if held == "" {
		return fmt.Errorf("%w: %s", ErrNotHeld, u.Name)
	}
	detail := map[string]any{"reason": held, "objects": len(u.Keys)}
	if err := s.d.Audit.Audit(ctx, c, audit.ActionRelease, repo.Name, u.Name, audit.ResultOK, detail); err != nil {
		return fmt.Errorf("%w: %w", ErrUnaudited, err)
	}
	return s.setHold(ctx, c, repo, u, audit.ActionRelease, nil)
}

// unit finds a unit of a hosted repo by its name.
func (s *Service) unit(ctx context.Context, repo *config.Repo, name string) (Unit, error) {
	units, err := s.Units(ctx, repo)
	if err != nil {
		return Unit{}, err
	}
	for _, u := range units {
		if u.Name == name {
			return u, nil
		}
	}
	return Unit{}, fmt.Errorf("%w: %s", ErrNotFound, name)
}

// setHold writes h (nil: none) into the record of every object of u, each
// under its package lock, then its object's lock (UpdateHosted takes that
// one inside): the order of every write of a hosted repo, so that a hold
// never lands between a retention delete's look at the record and its
// tombstone. The audit record is written; a failure after it is recorded,
// failed, best effort.
func (s *Service) setHold(ctx context.Context, c authz.Caller, repo *config.Repo, u Unit, action string, h *store.Hold) error {
	cctx := context.WithoutCancel(ctx)
	for _, k := range u.Keys {
		err := s.updateRecord(cctx, repo.Name, k.ID, func(r *store.Record) { r.Hold = h })
		if err == nil || errors.Is(err, ErrNotFound) && len(u.Keys) > 1 {
			continue
		}
		fd := map[string]any{"error": err.Error()}
		if aerr := s.d.Audit.Audit(cctx, c, action, repo.Name, u.Name, audit.ResultFailed, fd); aerr != nil {
			s.log.Warn("a failed hold or release could not be audited", "repo", repo.Name, "unit", u.Name, "err", aerr)
		}
		return err
	}
	return nil
}

// updateRecord changes the record of one hosted object under its package
// lock, the package being the record's own (the invariant Delete relies on
// too).
func (s *Service) updateRecord(ctx context.Context, repo string, id store.ID, edit func(r *store.Record)) error {
	m, err := s.statRecord(ctx, id)
	if err != nil {
		return err
	}
	defer s.d.Engine.PackageLock(repo, packageOf(m))()
	err = s.d.Engine.UpdateHosted(ctx, id, func(m *store.Meta) error {
		if m.Record == nil {
			return fmt.Errorf("hosted: %s has no record", id)
		}
		edit(m.Record)
		return nil
	})
	switch {
	case errors.Is(err, store.ErrUnreadable):
		return &UnreadableError{Key: id.Key}
	case errors.Is(err, store.ErrNotFound):
		return fmt.Errorf("%w: %s", ErrNotFound, id.Key)
	}
	return err
}

// statRecord reads the sidecar of a hosted object for a change of its
// record, a hold or a release (re-review N4). An object that does not carry
// its sidecar's stamp is held and released like any other: the sidecar says
// what is held, and a hold must not wait for `index restamp`. A sidecar
// that cannot be read is an *UnreadableError, which says what to do; a key
// that holds nothing is ErrNotFound.
func (s *Service) statRecord(ctx context.Context, id store.ID) (*store.Meta, error) {
	m, err := s.d.Store.Stat(ctx, id)
	switch {
	case err == nil:
		return m, nil
	case errors.Is(err, store.ErrNotDescribed) && m != nil:
		return m, nil
	case errors.Is(err, store.ErrUnreadable):
		return nil, &UnreadableError{Key: id.Key}
	case errors.Is(err, store.ErrNotFound):
		return nil, fmt.Errorf("%w: %s", ErrNotFound, id.Key)
	}
	return nil, fmt.Errorf("hosted: %w", err)
}

// RemoveTombstone frees a deleted key of a hosted repo for reuse (hosted spec
// §9.3: `kissmirror tombstone rm`, the rare legitimate reuse): under the key's
// package lock, the removal is audited first, fail closed, with what the
// tombstone said, then its record and its index row go. A key with no
// tombstone is ErrNotFound.
func (s *Service) RemoveTombstone(ctx context.Context, c authz.Caller, repo *config.Repo, key string) error {
	if err := s.hostedRepo(repo); err != nil {
		return err
	}
	if _, err := hostedID(repo.Name, key); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	// Under the key's package lock, like every write of the key (review M1):
	// a publish over the tombstone (overwrite: true) or a delete writing a
	// new one never interleaves with the removal, and the audit record names
	// the tombstone that is removed.
	defer s.d.Engine.PackageLock(repo.Name, PackageOf(repo, key))()
	rk := store.TombstoneKey(repo.Name, key)
	doc, err := s.d.Store.GetRecord(ctx, rk)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return fmt.Errorf("%w: no tombstone for %s", ErrNotFound, key)
	case err != nil:
		return fmt.Errorf("hosted: tombstone of %s/%s: %w", repo.Name, key, err)
	}
	detail := map[string]any{}
	if t, err := store.DecodeTombstone(doc); err == nil {
		detail = map[string]any{"sha256": t.SHA256, "deleted_at": t.DeletedAt.UTC(), "deleted_by": t.DeletedBy.Actor, "reason": t.Reason}
	}
	if err := s.d.Audit.Audit(ctx, c, audit.ActionTombstoneRemove, repo.Name, key, audit.ResultOK, detail); err != nil {
		return fmt.Errorf("%w: %w", ErrUnaudited, err)
	}
	cctx := context.WithoutCancel(ctx)
	if err := s.d.Store.DeleteRecord(cctx, rk); err != nil {
		fd := map[string]any{"error": err.Error()}
		if aerr := s.d.Audit.Audit(cctx, c, audit.ActionTombstoneRemove, repo.Name, key, audit.ResultFailed, fd); aerr != nil {
			s.log.Warn("a failed tombstone removal could not be audited", "repo", repo.Name, "key", key, "err", aerr)
		}
		return fmt.Errorf("hosted: tombstone of %s/%s: %w", repo.Name, key, err)
	}
	if err := s.d.Index.DeleteTombstone(repo.Name, key); err != nil {
		s.log.Warn("index write failed", "op", "delete tombstone", "repo", repo.Name, "key", key, "err", err)
	}
	return nil
}
