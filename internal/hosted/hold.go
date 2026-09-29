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
// new reason. Under the unit's package lock, taken once (Plan Q ruling Q4),
// the hold record is audited first; when it cannot be written nothing is
// held (ErrUnaudited).
func (s *Service) Hold(ctx context.Context, c authz.Caller, repo *config.Repo, unit, reason string) error {
	_, err := s.HoldUnit(ctx, c, repo, unit, reason)
	return err
}

// HoldUnit is Hold, and returns what it held: the unit's name, but for an
// OCI tag, which holds the manifest it points to as the hold is placed
// (Plan S ruling S96): that manifest's unit, "<image>@sha256:<hex>", which
// the answer names, since the tag may move. Its hold records the tag, which
// Release reads.
func (s *Service) HoldUnit(ctx context.Context, c authz.Caller, repo *config.Repo, unit, reason string) (string, error) {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return "", fmt.Errorf("%w: a hold needs a reason", ErrInvalid)
	}
	if err := checkReason("a hold's reason", reason); err != nil {
		return "", err
	}
	// A sidecar that cannot be read cannot carry a hold: lockUnit refuses
	// the unit before the record (re-review N4).
	unlock, lu, err := s.lockUnit(ctx, repo, unit)
	if err != nil {
		return "", err
	}
	defer unlock()
	held := lu.Name
	detail := map[string]any{"reason": reason, "objects": len(lu.objects)}
	h := &store.Hold{By: c.Principal.Name, At: s.now().UTC(), Reason: reason}
	if digestUnit, ok := ociTagTarget(repo, lu); ok {
		held, detail["manifest"], h.Unit = digestUnit, digestUnit, lu.Name
	}
	if err := s.d.Audit.Audit(ctx, c, audit.ActionHold, repo.Name, lu.Name, audit.ResultOK, detail); err != nil {
		return "", fmt.Errorf("%w: %w", ErrUnaudited, err)
	}
	return held, s.editUnitLocked(ctx, c, repo, lu, audit.ActionHold, func(r *store.Record) { r.Hold = h })
}

// ociTagTarget is, for a locked OCI tag unit, the unit of the manifest the
// tag points to, its first object (Plan S ruling S96); false for any other
// unit.
func ociTagTarget(repo *config.Repo, lu lockedUnit) (string, bool) {
	if repo.Format != config.FormatOCI || len(lu.objects) == 0 || len(lu.Keys) == 0 || lu.objects[0].ID != lu.Keys[0].ID {
		return "", false
	}
	if _, tag, _, ok := SplitOCIUnit(lu.Name); !ok || tag == "" {
		return "", false
	}
	image, h, ok := ociManifestOfKey(lu.objects[0].ID.Key)
	if !ok {
		return "", false
	}
	return OCIDigestUnit(image, h), true
}

// checkReason checks the text of a hold's or a yank's reason (Plan P final
// review F2, Plan Q ruling Q13): one line of at most maxHoldReason bytes of
// UTF-8, with no control character.
func checkReason(what, reason string) error {
	return checkReasonMax(what, reason, maxHoldReason)
}

// checkReasonMax is checkReason with its own bound: an npm deprecation's
// message is at most 1 KiB (Plan R ruling R10).
func checkReasonMax(what, reason string, max int) error {
	if len(reason) > max || !utf8.ValidString(reason) || strings.IndexFunc(reason, unprintable) >= 0 {
		return fmt.Errorf("%w: %s is one line of at most %d bytes, without control characters", ErrInvalid, what, max)
	}
	return nil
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
// objects is held is ErrNotHeld. Under the unit's package lock, the release
// record is audited first, fail closed.
func (s *Service) Release(ctx context.Context, c authz.Caller, repo *config.Repo, unit string) error {
	unlock, lu, err := s.lockUnit(ctx, repo, unit)
	if err != nil {
		return err
	}
	defer unlock()
	held := ""
	for _, o := range lu.objects {
		if r := o.Meta.Record; r != nil && r.Hold != nil {
			held = r.Hold.Reason
			break
		}
	}
	if held == "" {
		return fmt.Errorf("%w: %s", ErrNotHeld, lu.Name)
	}
	if digestUnit, ok := ociTagTarget(repo, lu); ok {
		// A tag releases the hold placed by it on the manifest it points to
		// still; one that moved since leaves its hold where it was placed,
		// and the manifest it points to now, which another hold may keep,
		// alone (Plan S ruling S96).
		if r := lu.objects[0].Meta.Record; r == nil || r.Hold == nil || r.Hold.Unit != lu.Name {
			return fmt.Errorf("%w: %s now points to %s, which its hold was not placed on: release the manifest it held by its digest (<image>@sha256:<hex>, as the hold answered)",
				ErrNotHeld, lu.Name, digestUnit)
		}
	}
	detail := map[string]any{"reason": held, "objects": len(lu.objects)}
	if err := s.d.Audit.Audit(ctx, c, audit.ActionRelease, repo.Name, lu.Name, audit.ResultOK, detail); err != nil {
		return fmt.Errorf("%w: %w", ErrUnaudited, err)
	}
	return s.editUnitLocked(ctx, c, repo, lu, audit.ActionRelease, func(r *store.Record) { r.Hold = nil })
}

// editUnitLocked changes the record of every object of a unit whose package
// lock the caller holds, each under its object's lock (UpdateHosted takes
// that one inside), after the caller wrote the change's audit record. An
// object gone since the unit was read is passed over. A failure stops the
// unit there: it is recorded, failed, best effort, and returned; what was
// changed before it stays, and a retry of the operation finishes it.
func (s *Service) editUnitLocked(ctx context.Context, c authz.Caller, repo *config.Repo, lu lockedUnit, action string, edit func(r *store.Record)) error {
	cctx := context.WithoutCancel(ctx)
	// The unit's pages are rendered again once its records changed (Plan Q
	// ruling Q12), still under its lock.
	defer s.gens.bump(repo.Name, lu.pkg)
	for _, o := range lu.objects {
		err := s.updateRecordLocked(cctx, o.ID, edit)
		if err == nil || errors.Is(err, ErrNotFound) && len(lu.objects) > 1 {
			continue
		}
		fd := map[string]any{"key": o.ID.Key, "error": err.Error()}
		if aerr := s.d.Audit.Audit(cctx, c, action, repo.Name, lu.Name, audit.ResultFailed, fd); aerr != nil {
			s.log.Warn("a failed change of a unit's records could not be audited", "repo", repo.Name, "unit", lu.Name, "action", action, "err", aerr)
		}
		return err
	}
	return nil
}

// RemoveTombstone frees a deleted key of a hosted repo for reuse (hosted spec
// §9.3: `kissmirror tombstone rm`, the rare legitimate reuse): under the key's
// package lock, the removal is audited first, fail closed, with what the
// tombstone said, then its record and its index row go. A key with no
// tombstone is ErrNotFound. An npm version's tombstone is named by its key
// or by its unit, <package>@<version> (Plan R ruling R13), which no key of
// a tarball is: a key has "/-/".
func (s *Service) RemoveTombstone(ctx context.Context, c authz.Caller, repo *config.Repo, key string) error {
	if err := s.hostedRepo(repo); err != nil {
		return err
	}
	if repo.Format == config.FormatNPM && !strings.Contains(key, npmSep) {
		if pkg, version, ok := SplitNPMUnit(key); ok {
			key = NPMKey(pkg, version)
		}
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
	// A tombstone row left behind would refuse a publish of a free key: the
	// hosted part is stale until the resync removes it (Plan Q final review
	// I2).
	s.d.Engine.HostedIndexFailed("delete tombstone", store.ID{Repo: repo.Name, Upstream: store.HostedUpstream, Key: key},
		s.d.Index.DeleteTombstone(repo.Name, key))
	return nil
}
