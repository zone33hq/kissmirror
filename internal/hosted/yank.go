package hosted

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jonhicks/kissmirror/internal/audit"
	"github.com/jonhicks/kissmirror/internal/authz"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/store"
)

// Yank and unyank (hosted spec §8.2, PEP 592, Plan Q ruling Q13). A yanked
// version stays installable by an exact pin, so that lockfiles keep working,
// and is skipped by a resolver that picks a version. PyPI has no client API
// for it: in this plan it is an admin operation, through the admin socket,
// the admin UI's unit row and the admin API (a write-level yank over HTTP is
// later). Like a hold, it changes the records of every file of the unit
// under the unit's package lock, taken once, after its audit record.

// ErrNotYanked is an unyank of a unit none of whose files is yanked.
var ErrNotYanked = errors.New("hosted: the unit is not yanked")

// Yank marks every file of a unit of a hosted pypi repo yanked, with why,
// when and by whom (store.Record's State, StateReason, StateAt, StateBy). A
// unit already yanked gets the new reason and time. reason may be empty, as
// on PyPI; when given it is one line, as a hold's. The yank record is
// audited first, fail closed (ErrUnaudited). A read_only repo is frozen:
// ErrReadOnly, audited as refused.
func (s *Service) Yank(ctx context.Context, c authz.Caller, repo *config.Repo, unit, reason string) error {
	reason = strings.TrimSpace(reason)
	if err := s.stateRepo(ctx, c, repo, audit.ActionYank, unit); err != nil {
		return err
	}
	if err := checkReason("a yank's reason", reason); err != nil {
		return err
	}
	unlock, lu, err := s.lockUnit(ctx, repo, unit)
	if err != nil {
		return err
	}
	defer unlock()
	detail := map[string]any{"reason": reason, "objects": len(lu.objects)}
	if err := s.d.Audit.Audit(ctx, c, audit.ActionYank, repo.Name, lu.Name, audit.ResultOK, detail); err != nil {
		return fmt.Errorf("%w: %w", ErrUnaudited, err)
	}
	at := s.now().UTC()
	return s.editUnitLocked(ctx, c, repo, lu, audit.ActionYank, func(r *store.Record) {
		r.State, r.StateReason, r.StateAt, r.StateBy = store.StateYanked, reason, at, c.Principal.Name
	})
}

// Unyank clears the yank of every file of a unit; a unit none of whose files
// is yanked is ErrNotYanked. The unyank record is audited first, fail
// closed, with the reason the yank had.
func (s *Service) Unyank(ctx context.Context, c authz.Caller, repo *config.Repo, unit string) error {
	if err := s.stateRepo(ctx, c, repo, audit.ActionUnyank, unit); err != nil {
		return err
	}
	unlock, lu, err := s.lockUnit(ctx, repo, unit)
	if err != nil {
		return err
	}
	defer unlock()
	yanked, was := 0, ""
	for _, o := range lu.objects {
		if r := o.Meta.Record; r != nil && r.State == store.StateYanked {
			if yanked == 0 {
				was = r.StateReason
			}
			yanked++
		}
	}
	if yanked == 0 {
		return fmt.Errorf("%w: %s", ErrNotYanked, lu.Name)
	}
	detail := map[string]any{"reason": was, "objects": len(lu.objects), "yanked": yanked}
	if err := s.d.Audit.Audit(ctx, c, audit.ActionUnyank, repo.Name, lu.Name, audit.ResultOK, detail); err != nil {
		return fmt.Errorf("%w: %w", ErrUnaudited, err)
	}
	return s.editUnitLocked(ctx, c, repo, lu, audit.ActionUnyank, func(r *store.Record) {
		if r.State == store.StateYanked {
			r.State, r.StateReason, r.StateAt, r.StateBy = "", "", time.Time{}, ""
		}
	})
}

// stateRepo checks that a yank or an unyank can be made in repo: a hosted
// pypi repo (npm deprecates, in its own plan), not read_only. A read_only
// repo's refusal is audited, best effort, as every refused change of an
// admitted caller is (hosted spec §14).
func (s *Service) stateRepo(ctx context.Context, c authz.Caller, repo *config.Repo, action, unit string) error {
	if err := s.hostedRepo(repo); err != nil {
		return err
	}
	if repo.Format != config.FormatPyPI {
		return fmt.Errorf("%w: only the versions of a pypi repo are yanked, and %s is a %s repo", ErrInvalid, repo.Name, repo.Format)
	}
	if repo.ReadOnly {
		s.auditRefused(ctx, c, action, repo.Name, unit, map[string]any{"reason": "read_only"})
		return ErrReadOnly
	}
	return nil
}
