package authz

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/zone33hq/kissmirror/internal/audit"
	"github.com/zone33hq/kissmirror/internal/auth"
)

// The one path of every identity change (ruling 8). An op is what a public
// method builds once the caller's right is checked: the change, and the
// record that says it.
type op struct {
	action, target string
	detail         map[string]any
	change         auth.Change
	// removes says that the change only takes access away: a token revoked,
	// an account disabled or deleted, a grant revoked, a group's admin flag
	// off, members or groups removed, a group deleted. Such a change stays
	// applied when its record cannot be written (§8.4 as amended, I7).
	removes bool
}

// apply makes an identity change: the guards are checked against a preview
// of the change, the change is applied, then its record is written. A
// change whose record cannot be written is reverted and refused with
// ErrAuditUnavailable, unless it only removes access: that one is kept, the
// log stream gets the record at error level (audit.Log.Unrecorded, which
// raises the event), and the answer is ErrAuditUnrecorded; so is a change
// whose undo fails too, which stays applied like one. A change the
// store refuses writes a failed record, best effort. The caller holds s.mu.
func (s *Service) apply(ctx context.Context, c Caller, o op) error {
	before := s.store.Snapshot()
	if o.change.Empty() {
		return nil
	}
	after, err := before.Preview(o.change, s.now())
	if err == nil {
		err = s.guard(c, before, after)
	}
	if err == nil {
		err = s.store.Apply(ctx, o.change)
	}
	if err != nil {
		return s.refuse(ctx, c, o.action, o.target, o.detail, storeError(err))
	}
	rec := s.record(c, o.action, o.target, audit.ResultOK, o.detail)
	if werr := s.log.Write(ctx, rec); werr != nil {
		if o.removes {
			s.log.Unrecorded(rec, werr)
			return fmt.Errorf("%w: %v", ErrAuditUnrecorded, werr)
		}
		back := auth.Revert(before, s.store.Snapshot())
		// The request may be gone by now; the undo must still happen.
		if rerr := s.store.Apply(context.WithoutCancel(ctx), back); rerr != nil {
			// The change stays applied with no record: the same state as a
			// removal's, so the same answer (auth spec §8.4, final review).
			// The log stream gets the record at error level and the event
			// is raised, and the caller is told it is applied, never that
			// it was not made.
			s.log.Unrecorded(rec, werr)
			return fmt.Errorf("%w and it could not be undone: %v; the undo failed: %v", ErrAuditUnrecorded, werr, rerr)
		}
		return fmt.Errorf("%w: %v", ErrAuditUnavailable, werr)
	}
	return nil
}

// refuse writes the record of a refused or failed change, best effort, and
// returns err: a refusal is worth recording, but not worth failing twice.
func (s *Service) refuse(ctx context.Context, c Caller, action, target string, detail map[string]any, err error) error {
	result := audit.ResultFailed
	if errors.Is(err, ErrForbidden) {
		result = audit.ResultRefused
	}
	d := map[string]any{}
	for k, v := range detail {
		d[k] = v
	}
	d["error"] = err.Error()
	_ = s.log.Write(ctx, s.record(c, action, target, result, d))
	return err
}

// storeError turns the store's refusal into a sentence for a person.
func storeError(err error) error {
	var e *Error
	if errors.As(err, &e) {
		return err
	}
	if errors.Is(err, auth.ErrInvalid) {
		msg := strings.TrimPrefix(err.Error(), auth.ErrInvalid.Error()+": ")
		return &Error{Kind: ErrInvalid, Msg: msg}
	}
	return err
}

// guard checks what a change would do to admins (spec §4.2): nobody
// disables, deletes or removes the admin right from themself, and the last
// enabled user with the admin right keeps it against anybody but root. Root
// is not a user and does not count.
func (s *Service) guard(c Caller, before, after *auth.Snapshot) error {
	if c.Principal.Kind == auth.KindUser {
		self := auth.Principal{Name: c.Principal.Name, Kind: auth.KindUser}
		u, ok := after.User(self.Name)
		if old, had := before.User(self.Name); had && !old.Disabled && (!ok || u.Disabled) {
			return forbidden("you cannot disable or delete your own account")
		}
		if before.Rights(self).Admin() && !after.Rights(self).Admin() {
			return forbidden("you cannot remove the admin right from yourself")
		}
	}
	// Root is the recovery path, and not held by the last-admin rule (§4.2
	// as amended, I7): an operator with the password file must be able to
	// undo any state, a lost admin included.
	//
	// It is a backstop: no user caller reaches it today. A change is made by
	// an enabled admin user (requireAdmin), who is counted in before; the
	// count can only fall to zero if that user loses the right or the
	// account, which the two self-guards above refuse first. It stays for a
	// caller of another kind that a later step may add, which those guards
	// do not cover.
	if c.Principal.Kind != auth.KindRoot && admins(before) > 0 && admins(after) == 0 {
		return forbidden("this would leave no enabled user with the admin right: the last admin keeps it")
	}
	return nil
}

// admins counts the enabled users with the admin right.
func admins(snap *auth.Snapshot) int {
	n := 0
	for _, u := range snap.Users() {
		if !u.Disabled && snap.Rights(auth.Principal{Name: u.Name, Kind: auth.KindUser}).Admin() {
			n++
		}
	}
	return n
}

// requireAdmin refuses a caller without the admin right, and any caller that
// came with a token: tokens are for repos and reads, never for managing
// identities, so that a leaked token cannot give itself rights or mint
// another (spec §9.2's rule, applied everywhere).
func (s *Service) requireAdmin(ctx context.Context, c Caller, action, target string) error {
	switch {
	case c.Principal.TokenID != "":
		return s.refuse(ctx, c, action, target, nil, forbidden("a token cannot change identities; sign in to the admin UI"))
	case s.mustChange(c):
		return s.refuse(ctx, c, action, target, nil, forbidden("change your password first"))
	case !s.Rights(c.Principal).Admin():
		return s.refuse(ctx, c, action, target, nil, forbidden("%s does not have the admin right", c.Principal.Name))
	}
	return nil
}

// RequireAdmin refuses a caller without the admin right, or a user who must
// change their password first: the rule of the hosted repos' operations
// (hosted spec §7.1: hold, release, a retention run, a tombstone's removal,
// and reconcile), which the admin API and the admin UI call before the
// hosted service, which audits the operation itself. A refusal of a change
// (action set) is audited, refused, with target repo:<repo>; one of a read,
// such as a retention plan (action ""), is not.
func (s *Service) RequireAdmin(ctx context.Context, c Caller, action, repo string) error {
	var err error
	switch {
	case s.mustChange(c):
		err = forbidden("change your password first")
	case !s.Rights(c.Principal).Admin():
		err = forbidden("%s does not have the admin right this needs", c.Principal.Name)
	}
	if err != nil && action != "" {
		return s.refuse(ctx, c, action, repoTarget(repo), nil, err)
	}
	return err
}

// mustChange reports whether the caller is a user whose password must
// change (spec §4.1: "the next sign-in leads to the password page and
// nothing else"). Such a user changes identities and tokens only once it
// has: the page is the UI's rule, this is the one every front shares (fix
// wave I1).
func (s *Service) mustChange(c Caller) bool {
	if c.Principal.Kind != auth.KindUser {
		return false
	}
	u, ok := s.store.Snapshot().User(c.Principal.Name)
	return ok && u.MustChange
}

// self reports whether the caller is the user name, signed in rather than
// holding a token.
func self(c Caller, name string) bool {
	return c.Principal.Kind == auth.KindUser && c.Principal.Name == name && c.Principal.TokenID == ""
}

// Targets as the audit log names them (spec §8.1).
func userTarget(name string) string  { return "user:" + name }
func saTarget(name string) string    { return "sa:" + name }
func groupTarget(name string) string { return "group:" + name }

func repoTarget(repo string) string {
	if repo == "" {
		return ""
	}
	return "repo:" + repo
}

// tokenTarget names a token by its owner and id: "sa:ci-build/token:3f9a0c21b7e4".
func tokenTarget(snap *auth.Snapshot, t auth.Token) string {
	if _, ok := snap.ServiceAccount(t.Owner); ok {
		return saTarget(t.Owner) + "/token:" + t.ID
	}
	return userTarget(t.Owner) + "/token:" + t.ID
}

func groupDetail(g auth.Group) map[string]any {
	grants := map[string]any{}
	for repo, lvl := range g.Grants {
		grants[repo] = lvl.String()
	}
	return map[string]any{"admin": g.Admin, "grants": grants}
}

// checkPassword applies the length rule of spec §4.1.
func (s *Service) checkPassword(pw string) error {
	lo, n := s.cfg.Auth.PasswordMinLength, utf8.RuneCountInString(pw)
	if lo == 0 {
		lo = 12
	}
	if n < lo || n > 256 {
		return invalid("a password is %d to 256 characters long", lo)
	}
	return nil
}

func (s *Service) hash(pw string) (string, error) {
	return auth.HashPasswordCost(pw, s.iterations)
}

// ownedTokens lists the ids of a principal's tokens, which go with it.
func ownedTokens(snap *auth.Snapshot, owner string) []string {
	var ids []string
	for _, t := range snap.Tokens() {
		if t.Owner == owner {
			ids = append(ids, t.ID)
		}
	}
	slices.Sort(ids)
	return ids
}

// groupList is a principal's groups as given: nil is none.
func groupList(groups []string) []string {
	if groups == nil {
		return []string{}
	}
	return slices.Clone(groups)
}
