package authz

import (
	"context"
	"slices"

	"github.com/jonhicks/kissmirror/internal/audit"
	"github.com/jonhicks/kissmirror/internal/auth"
)

// Users (spec §4.1, §7.2). Every method checks the caller's right, validates,
// applies and audits through apply; the errors are ErrForbidden, ErrInvalid,
// ErrNotFound and ErrAuditUnavailable, each an *Error with its sentence.

// CreateUser creates a user with a one-time password: must_change is set, so
// that the first sign-in leads to the password page. Admin only.
func (s *Service) CreateUser(ctx context.Context, c Caller, name, password string, groups []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	o := op{action: audit.ActionUserCreate, target: userTarget(name), detail: map[string]any{"groups": groupList(groups)}}
	if err := s.requireAdmin(ctx, c, o.action, o.target); err != nil {
		return err
	}
	snap := s.store.Snapshot()
	if err := s.newPrincipalName(snap, name); err != nil {
		return s.refuse(ctx, c, o.action, o.target, o.detail, err)
	}
	if err := s.checkPassword(password); err != nil {
		return s.refuse(ctx, c, o.action, o.target, o.detail, err)
	}
	h, err := s.hash(password)
	if err != nil {
		return err
	}
	now := s.now().UTC()
	o.change.PutUsers = []auth.User{{Name: name, PasswordHash: h, MustChange: true, Groups: groupList(groups),
		PasswordChangedAt: now, CreatedAt: now, UpdatedAt: now}}
	return s.apply(ctx, c, o)
}

// newPrincipalName checks a name for a new user or service account: the
// grammar, and the one namespace they share.
func (s *Service) newPrincipalName(snap *auth.Snapshot, name string) error {
	if !auth.ValidName(name) {
		return invalid("%q is not a valid name: lower-case letters, digits, '.', '_' and '-', 1 to 63 characters, starting with a letter or a digit; root, anonymous and system are reserved", name)
	}
	if _, ok := snap.PrincipalOf(name); ok {
		return invalid("%q already exists (users and service accounts share one namespace)", name)
	}
	return nil
}

// SetUserPassword changes a password. A signed-in user changing their own
// gives the old one, and must_change is cleared (password.change); an admin
// resetting another's gives none, and must_change is set (password.reset).
// Either way the user's other sessions end, since PasswordChangedAt moves.
func (s *Service) SetUserPassword(ctx context.Context, c Caller, name, oldPassword, newPassword string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	mine := self(c, name)
	o := op{action: audit.ActionPasswordReset, target: userTarget(name)}
	if mine {
		o.action = audit.ActionPasswordChange
	} else if err := s.requireAdmin(ctx, c, o.action, o.target); err != nil {
		return err
	}
	u, ok := s.store.Snapshot().User(name)
	if !ok {
		return s.refuse(ctx, c, o.action, o.target, nil, notFound("there is no user %q", name))
	}
	if mine && !auth.CheckPassword(u.PasswordHash, oldPassword) {
		return s.refuse(ctx, c, o.action, o.target, nil, invalid("the current password is not right"))
	}
	if err := s.checkPassword(newPassword); err != nil {
		return s.refuse(ctx, c, o.action, o.target, nil, err)
	}
	h, err := s.hash(newPassword)
	if err != nil {
		return err
	}
	now := s.now().UTC()
	u.PasswordHash, u.MustChange, u.PasswordChangedAt, u.UpdatedAt = h, !mine, now, now
	o.change.PutUsers = []auth.User{u}
	return s.apply(ctx, c, o)
}

// DisableUser makes the user's tokens fail at once and ends their sessions
// (spec §4.1); EnableUser undoes it. Admin only; nobody disables themself.
func (s *Service) DisableUser(ctx context.Context, c Caller, name string) error {
	return s.setUserDisabled(ctx, c, name, true)
}

func (s *Service) EnableUser(ctx context.Context, c Caller, name string) error {
	return s.setUserDisabled(ctx, c, name, false)
}

func (s *Service) setUserDisabled(ctx context.Context, c Caller, name string, disabled bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	o := op{action: audit.ActionUserEnable, target: userTarget(name)}
	if disabled {
		o.action = audit.ActionUserDisable
	}
	u, err := s.adminUser(ctx, c, o, name)
	if err != nil {
		return err
	}
	if u.Disabled == disabled {
		return nil
	}
	u.Disabled, u.UpdatedAt = disabled, s.now().UTC()
	o.change.PutUsers = []auth.User{u}
	o.removes = disabled
	return s.apply(ctx, c, o)
}

// adminUser checks the admin right and finds the user an op is about.
func (s *Service) adminUser(ctx context.Context, c Caller, o op, name string) (auth.User, error) {
	if err := s.requireAdmin(ctx, c, o.action, o.target); err != nil {
		return auth.User{}, err
	}
	u, ok := s.store.Snapshot().User(name)
	if !ok {
		return auth.User{}, s.refuse(ctx, c, o.action, o.target, o.detail, notFound("there is no user %q", name))
	}
	return u, nil
}

// DeleteUser deletes a user and revokes its tokens, which the record names
// (spec §4.1). Admin only; nobody deletes themself.
func (s *Service) DeleteUser(ctx context.Context, c Caller, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	o := op{action: audit.ActionUserDelete, target: userTarget(name)}
	if _, err := s.adminUser(ctx, c, o, name); err != nil {
		return err
	}
	tokens := ownedTokens(s.store.Snapshot(), name)
	o.detail = map[string]any{"tokens_revoked": tokens}
	o.change = auth.Change{DeleteUsers: []string{name}, DeleteTokens: tokens}
	o.removes = true
	return s.apply(ctx, c, o)
}

// SetUserGroups replaces a user's groups. Admin only.
func (s *Service) SetUserGroups(ctx context.Context, c Caller, name string, groups []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	o := op{action: audit.ActionUserGroups, target: userTarget(name), detail: map[string]any{"groups": groupList(groups)}}
	u, err := s.adminUser(ctx, c, o, name)
	if err != nil {
		return err
	}
	o.detail["was"] = u.Groups
	o.removes = subset(groups, u.Groups)
	u.Groups, u.UpdatedAt = groupList(groups), s.now().UTC()
	o.change.PutUsers = []auth.User{u}
	return s.apply(ctx, c, o)
}

// Service accounts (spec §4.1): admins manage them all.

// CreateServiceAccount creates a service account; owner is a user, or "".
func (s *Service) CreateServiceAccount(ctx context.Context, c Caller, name, description, owner string, groups []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	o := op{action: audit.ActionSACreate, target: saTarget(name), detail: map[string]any{"groups": groupList(groups), "owner": owner}}
	if err := s.requireAdmin(ctx, c, o.action, o.target); err != nil {
		return err
	}
	if err := s.newPrincipalName(s.store.Snapshot(), name); err != nil {
		return s.refuse(ctx, c, o.action, o.target, o.detail, err)
	}
	now := s.now().UTC()
	o.change.PutServiceAccounts = []auth.ServiceAccount{{Name: name, Description: description, Owner: owner,
		Groups: groupList(groups), CreatedAt: now, UpdatedAt: now}}
	return s.apply(ctx, c, o)
}

// UpdateServiceAccount sets a service account's description and owner
// (sa.update).
func (s *Service) UpdateServiceAccount(ctx context.Context, c Caller, name, description, owner string) error {
	return s.changeServiceAccount(ctx, c, name, op{action: audit.ActionSAUpdate, detail: map[string]any{"owner": owner}},
		func(a *auth.ServiceAccount) { a.Description, a.Owner = description, owner })
}

// DisableServiceAccount makes its tokens fail at once; EnableServiceAccount
// undoes it.
func (s *Service) DisableServiceAccount(ctx context.Context, c Caller, name string) error {
	return s.changeServiceAccount(ctx, c, name, op{action: audit.ActionSADisable},
		func(a *auth.ServiceAccount) { a.Disabled = true })
}

func (s *Service) EnableServiceAccount(ctx context.Context, c Caller, name string) error {
	return s.changeServiceAccount(ctx, c, name, op{action: audit.ActionSAEnable},
		func(a *auth.ServiceAccount) { a.Disabled = false })
}

// SetServiceAccountGroups replaces a service account's groups.
func (s *Service) SetServiceAccountGroups(ctx context.Context, c Caller, name string, groups []string) error {
	return s.changeServiceAccount(ctx, c, name, op{action: audit.ActionSAGroups, detail: map[string]any{"groups": groupList(groups)}},
		func(a *auth.ServiceAccount) { a.Groups = groupList(groups) })
}

// changeServiceAccount is the shape of every change to one service account.
// A change that changes nothing is not recorded.
func (s *Service) changeServiceAccount(ctx context.Context, c Caller, name string, o op, edit func(*auth.ServiceAccount)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	o.target = saTarget(name)
	if err := s.requireAdmin(ctx, c, o.action, o.target); err != nil {
		return err
	}
	a, ok := s.store.Snapshot().ServiceAccount(name)
	if !ok {
		return s.refuse(ctx, c, o.action, o.target, o.detail, notFound("there is no service account %q", name))
	}
	was := a
	was.Groups = slices.Clone(a.Groups)
	edit(&a)
	if equalSA(was, a) {
		return nil
	}
	// Disabled, or fewer groups, and nothing else: access taken away.
	o.removes = a.Description == was.Description && a.Owner == was.Owner &&
		(a.Disabled || !was.Disabled) && subset(a.Groups, was.Groups)
	a.UpdatedAt = s.now().UTC()
	o.change.PutServiceAccounts = []auth.ServiceAccount{a}
	return s.apply(ctx, c, o)
}

// DeleteServiceAccount deletes one and revokes its tokens.
func (s *Service) DeleteServiceAccount(ctx context.Context, c Caller, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	o := op{action: audit.ActionSADelete, target: saTarget(name)}
	if err := s.requireAdmin(ctx, c, o.action, o.target); err != nil {
		return err
	}
	snap := s.store.Snapshot()
	if _, ok := snap.ServiceAccount(name); !ok {
		return s.refuse(ctx, c, o.action, o.target, nil, notFound("there is no service account %q", name))
	}
	tokens := ownedTokens(snap, name)
	o.detail = map[string]any{"tokens_revoked": tokens}
	o.change = auth.Change{DeleteServiceAccounts: []string{name}, DeleteTokens: tokens}
	o.removes = true
	return s.apply(ctx, c, o)
}

// Groups (spec §4.2): admins manage them. The anonymous group's limits
// (read only, no admin, no members) and the built-in groups' permanence are
// the store's rules, and come back as ErrInvalid.

// CreateGroup creates a group with no grants and no members.
func (s *Service) CreateGroup(ctx context.Context, c Caller, name, description string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	o := op{action: audit.ActionGroupCreate, target: groupTarget(name)}
	if err := s.requireAdmin(ctx, c, o.action, o.target); err != nil {
		return err
	}
	if _, ok := s.store.Snapshot().Group(name); ok {
		return s.refuse(ctx, c, o.action, o.target, nil, invalid("group %q already exists", name))
	}
	now := s.now().UTC()
	o.change.PutGroups = []auth.Group{{Name: name, Description: description, Grants: map[string]auth.Level{}, CreatedAt: now, UpdatedAt: now}}
	return s.apply(ctx, c, o)
}

// Grant sets a group's level on a repo or on '*'. A repo that is not
// configured is accepted: the grant is dormant until it is (spec §4.2).
func (s *Service) Grant(ctx context.Context, c Caller, group, repo string, lvl auth.Level) error {
	return s.changeGroup(ctx, c, group, op{action: audit.ActionGroupGrant, detail: map[string]any{"repo": repo, "level": lvl.String()}},
		func(g *auth.Group) error {
			if lvl < auth.Read || lvl > auth.Delete {
				return invalid("a grant is read, write or delete")
			}
			g.Grants[repo] = lvl
			return nil
		})
}

// RevokeGrant removes a group's grant on a repo or on '*'.
func (s *Service) RevokeGrant(ctx context.Context, c Caller, group, repo string) error {
	return s.changeGroup(ctx, c, group, op{action: audit.ActionGroupRevoke, detail: map[string]any{"repo": repo}, removes: true},
		func(g *auth.Group) error {
			if _, ok := g.Grants[repo]; !ok {
				return notFound("group %q has no grant on %q", group, repo)
			}
			delete(g.Grants, repo)
			return nil
		})
}

// SetGroupAdmin gives or takes the admin right of a group's members.
func (s *Service) SetGroupAdmin(ctx context.Context, c Caller, group string, admin bool) error {
	return s.changeGroup(ctx, c, group, op{action: audit.ActionGroupAdmin, detail: map[string]any{"admin": admin}, removes: !admin},
		func(g *auth.Group) error { g.Admin = admin; return nil })
}

// changeGroup is the shape of every change to one group's record.
func (s *Service) changeGroup(ctx context.Context, c Caller, name string, o op, edit func(*auth.Group) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	o.target = groupTarget(name)
	if err := s.requireAdmin(ctx, c, o.action, o.target); err != nil {
		return err
	}
	g, ok := s.store.Snapshot().Group(name)
	if !ok {
		return s.refuse(ctx, c, o.action, o.target, o.detail, notFound("there is no group %q", name))
	}
	if err := edit(&g); err != nil {
		return s.refuse(ctx, c, o.action, o.target, o.detail, err)
	}
	g.UpdatedAt = s.now().UTC()
	o.change.PutGroups = []auth.Group{g}
	return s.apply(ctx, c, o)
}

// SetGroupMembers makes the given users and service accounts the group's
// members, and nobody else (group.members). Membership is on the principals
// (ruling 1), so each one whose list changes is rewritten.
func (s *Service) SetGroupMembers(ctx context.Context, c Caller, group string, members []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	o := op{action: audit.ActionGroupMembers, target: groupTarget(group)}
	sorted := slices.Sorted(slices.Values(groupList(members)))
	o.detail = map[string]any{"members": slices.Compact(sorted)}
	if err := s.requireAdmin(ctx, c, o.action, o.target); err != nil {
		return err
	}
	snap := s.store.Snapshot()
	if _, ok := snap.Group(group); !ok {
		return s.refuse(ctx, c, o.action, o.target, o.detail, notFound("there is no group %q", group))
	}
	if group == auth.AnonymousGroup && len(members) > 0 {
		return s.refuse(ctx, c, o.action, o.target, o.detail, invalid("the anonymous group has no members: its grants are everybody's"))
	}
	for _, m := range members {
		if _, ok := snap.PrincipalOf(m); !ok {
			return s.refuse(ctx, c, o.action, o.target, o.detail, notFound("there is no user or service account %q", m))
		}
	}
	now := s.now().UTC()
	want := func(name string) bool { return slices.Contains(members, name) }
	o.removes = true // until somebody joins
	for _, u := range snap.Users() {
		if next, changed := membership(u.Groups, group, want(u.Name)); changed {
			u.Groups, u.UpdatedAt = next, now
			o.change.PutUsers = append(o.change.PutUsers, u)
			o.removes = o.removes && !want(u.Name)
		}
	}
	for _, a := range snap.ServiceAccounts() {
		if next, changed := membership(a.Groups, group, want(a.Name)); changed {
			a.Groups, a.UpdatedAt = next, now
			o.change.PutServiceAccounts = append(o.change.PutServiceAccounts, a)
			o.removes = o.removes && !want(a.Name)
		}
	}
	return s.apply(ctx, c, o)
}

// membership adds or removes group in a principal's list.
func membership(groups []string, group string, member bool) ([]string, bool) {
	has := slices.Contains(groups, group)
	switch {
	case member && !has:
		return append(slices.Clone(groups), group), true
	case !member && has:
		return slices.DeleteFunc(slices.Clone(groups), func(g string) bool { return g == group }), true
	}
	return groups, false
}

// DeleteGroup deletes a group; the store removes it from its members (ruling
// 1), whom the record names. The built-in groups cannot be deleted.
func (s *Service) DeleteGroup(ctx context.Context, c Caller, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	o := op{action: audit.ActionGroupDelete, target: groupTarget(name)}
	if err := s.requireAdmin(ctx, c, o.action, o.target); err != nil {
		return err
	}
	snap := s.store.Snapshot()
	if _, ok := snap.Group(name); !ok {
		return s.refuse(ctx, c, o.action, o.target, nil, notFound("there is no group %q", name))
	}
	members := []string{}
	for _, p := range snap.Members(name) {
		members = append(members, p.Name)
	}
	o.detail = map[string]any{"members": members}
	o.change.DeleteGroups = []string{name}
	o.removes = true // a principal's rights are the union of its groups': one fewer grants nothing
	return s.apply(ctx, c, o)
}

// subset reports whether every group of next is in was: a new list that
// only takes groups away.
func subset(next, was []string) bool {
	for _, g := range next {
		if !slices.Contains(was, g) {
			return false
		}
	}
	return true
}

func equalSA(a, b auth.ServiceAccount) bool {
	return a.Name == b.Name && a.Description == b.Description && a.Owner == b.Owner && a.Disabled == b.Disabled &&
		slices.Equal(a.Groups, b.Groups)
}
