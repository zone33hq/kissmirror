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
// under the unit's package lock, taken once, after its audit record. An npm
// version's deprecation is the same change of its one tarball's record
// (hosted spec §8.3, Plan R ruling R10), which `npm deprecate` asks for at
// the write level: each version is its own unit, and a version published
// later inherits nothing.

// Errors of a change of state.
var (
	// ErrNotYanked is an unyank of a unit none of whose files is yanked.
	ErrNotYanked = errors.New("hosted: the unit is not yanked")
	// ErrNotDeprecated is an undeprecate of an npm version that is not
	// deprecated.
	ErrNotDeprecated = errors.New("hosted: the version is not deprecated")
)

// maxDeprecation bounds an npm deprecation's message (Plan R ruling R10): at
// most 1 KiB, the record's bound on a state's reason.
const maxDeprecation = 1 << 10

// Yank marks every file of a unit of a hosted pypi repo yanked, with why,
// when and by whom (store.Record's State, StateReason, StateAt, StateBy). A
// unit already yanked gets the new reason and time. reason may be empty, as
// on PyPI; when given it is one line, as a hold's. The yank record is
// audited first, fail closed (ErrUnaudited). A read_only repo is frozen:
// ErrReadOnly, audited as refused. It is SetState with store.StateYanked.
func (s *Service) Yank(ctx context.Context, c authz.Caller, repo *config.Repo, unit, reason string) error {
	return s.SetState(ctx, c, repo, unit, store.StateYanked, reason)
}

// Unyank clears the yank of every file of a unit; a unit none of whose files
// is yanked is ErrNotYanked. The unyank record is audited first, fail
// closed, with the reason the yank had. It is SetState with no state.
func (s *Service) Unyank(ctx context.Context, c authz.Caller, repo *config.Repo, unit string) error {
	return s.SetState(ctx, c, repo, unit, "", "")
}

// SetState sets or clears the state of every object of a unit, under the
// unit's package lock, taken once, after its audit record, fail closed
// (ErrUnaudited). The state is the format's: a PyPI release is yanked
// (store.StateYanked, Plan Q ruling Q13: audited yank and unyank, a reason
// optional), an npm version deprecated (store.StateDeprecated, Plan R ruling
// R10: `npm deprecate` at the write level, audited deprecate and
// undeprecate, a message required, at most 1 KiB, one printable line). A
// state already set gets the new reason and time, and its record says what
// it was. state "" clears the format's state: ErrNotYanked or
// ErrNotDeprecated when no object has it. A state of another format, or a
// format without states (raw), is ErrInvalid. A held unit's state changes:
// a hold stops deletes only. A read_only repo is frozen: ErrReadOnly,
// audited as refused.
func (s *Service) SetState(ctx context.Context, c authz.Caller, repo *config.Repo, unit, state, reason string) error {
	if err := s.hostedRepo(repo); err != nil {
		return err
	}
	own, setAction, clearAction, notSet := stateOf(repo.Format)
	switch {
	case state == store.StateYanked && own != state:
		return fmt.Errorf("%w: only the versions of a pypi repo are yanked, and %s is a %s repo", ErrInvalid, repo.Name, repo.Format)
	case state == store.StateDeprecated && own != state:
		return fmt.Errorf("%w: only the versions of an npm repo are deprecated, and %s is a %s repo", ErrInvalid, repo.Name, repo.Format)
	case own == "" || state != "" && state != own:
		return fmt.Errorf("%w: only the versions of a pypi or an npm repo have a state, and %s is a %s repo", ErrInvalid, repo.Name, repo.Format)
	}
	action := setAction
	if state == "" {
		action = clearAction
	}
	if repo.ReadOnly {
		s.auditRefused(ctx, c, action, repo.Name, unit, map[string]any{"reason": "read_only"})
		return ErrReadOnly
	}
	reason = strings.TrimSpace(reason)
	switch {
	case state == "":
		reason = ""
	case own == store.StateDeprecated && reason == "":
		return fmt.Errorf("%w: a deprecation needs a message", ErrInvalid)
	case own == store.StateDeprecated:
		if err := checkReasonMax("a deprecation's message", reason, maxDeprecation); err != nil {
			return err
		}
	default:
		if err := checkReason("a yank's reason", reason); err != nil {
			return err
		}
	}
	unlock, lu, err := s.lockUnit(ctx, repo, unit)
	if err != nil {
		return err
	}
	defer unlock()
	set, was := 0, ""
	for _, o := range lu.objects {
		if r := o.Meta.Record; r != nil && r.State == own {
			if set == 0 {
				was = r.StateReason
			}
			set++
		}
	}
	detail := map[string]any{"reason": reason, "objects": len(lu.objects)}
	if state == "" {
		if set == 0 {
			return fmt.Errorf("%w: %s", notSet, lu.Name)
		}
		detail["reason"] = was
		if own == store.StateYanked {
			detail["yanked"] = set
		} else {
			detail["deprecated"] = set
		}
	} else if set > 0 && own == store.StateDeprecated {
		detail["old_reason"] = was
	}
	if err := s.d.Audit.Audit(ctx, c, action, repo.Name, lu.Name, audit.ResultOK, detail); err != nil {
		return fmt.Errorf("%w: %w", ErrUnaudited, err)
	}
	at := s.now().UTC()
	return s.editUnitLocked(ctx, c, repo, lu, action, func(r *store.Record) {
		switch {
		case state != "":
			r.State, r.StateReason, r.StateAt, r.StateBy = state, reason, at, c.Principal.Name
		case r.State == own:
			r.State, r.StateReason, r.StateAt, r.StateBy = "", "", time.Time{}, ""
		}
	})
}

// stateOf is the state of a format's versions, the actions that set and
// clear it, and the error of a clear of what is not set: "" for a format
// without one.
func stateOf(format string) (state, set, clear string, notSet error) {
	switch format {
	case config.FormatPyPI:
		return store.StateYanked, audit.ActionYank, audit.ActionUnyank, ErrNotYanked
	case config.FormatNPM:
		return store.StateDeprecated, audit.ActionDeprecate, audit.ActionUndeprecate, ErrNotDeprecated
	}
	return "", "", "", nil
}
