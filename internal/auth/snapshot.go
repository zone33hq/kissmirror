package auth

import (
	"cmp"
	"maps"
	"slices"
	"time"
)

// Snapshot is the whole store at one moment, immutable (spec §5.2): the
// records by name, the tokens by hash, and the rights of every principal,
// resolved once when the snapshot is built. A request reads it without a
// lock; a change builds a new one and swaps it in.
type Snapshot struct {
	r      records
	byHash map[string]string // token hash → id
	rights map[principalKey]Rights
	anon   Rights
}

type principalKey struct {
	kind Kind
	name string
}

// newSnapshot resolves the rights of every principal. A group a principal
// lists that does not exist grants nothing: a crash between the two writes of
// a group's deletion leaves such a name, and it must not stop the start.
func newSnapshot(r records) *Snapshot {
	s := &Snapshot{r: r, byHash: make(map[string]string, len(r.tokens)), rights: map[principalKey]Rights{}}
	for id, t := range r.tokens {
		s.byHash[t.Hash] = id
	}
	anon, hasAnon := r.groups[AnonymousGroup]
	s.anon = newRights(nil)
	if hasAnon {
		s.anon = newRights([]Group{anon})
	}
	groupsOf := func(names []string) []Group {
		gs := make([]Group, 0, len(names)+1)
		if hasAnon {
			// Every principal has at least the rights of a request without
			// credentials: a credential never lowers what a client may do.
			gs = append(gs, anon)
		}
		for _, n := range names {
			if g, ok := r.groups[n]; ok && n != AnonymousGroup {
				gs = append(gs, g)
			}
		}
		return gs
	}
	for name, u := range r.users {
		if !u.Disabled {
			s.rights[principalKey{KindUser, name}] = newRights(groupsOf(u.Groups))
		}
	}
	for name, a := range r.sas {
		if !a.Disabled {
			s.rights[principalKey{KindServiceAccount, name}] = newRights(groupsOf(a.Groups))
		}
	}
	return s
}

// Rights returns what a principal may do (spec §4.2): the union of its
// groups' grants and the anonymous group's, narrowed to a scoped token's
// repos and capped at read for a read-only token, either without admin
// (hosted spec §7.2, Plan P ruling R5). A disabled or unknown principal has
// none. Root has everything and is not capped (ruling 12); whether root
// exists at all is the configuration's business, which authz checks before
// asking.
func (s *Snapshot) Rights(p Principal) Rights {
	var r Rights
	switch p.Kind {
	case KindRoot:
		return Rights{all: true}
	case KindAnonymous:
		r = s.anon
	case KindUser, KindServiceAccount:
		r = s.rights[principalKey{p.Kind, p.Name}]
	default:
		return Rights{}
	}
	if p.ReadOnly {
		r.cap = Read
	}
	if len(p.Repos) > 0 {
		r.scope = p.Repos
	}
	return r
}

// CheckToken authenticates a token (spec §6.2): the hash is looked up, then
// the token's state and its owner's are checked. It is the hot path: one
// sha256 and a few map lookups, no key derivation, no I/O (ruling 6).
//
// The errors are ErrInvalidToken (malformed or unknown), ErrTokenRevoked,
// ErrTokenExpired and ErrOwnerDisabled (disabled or deleted), in that order
// of precedence. The token's owner is its record's, which the hash vouches
// for; the owner the secret spells is only a check of the format.
func (s *Snapshot) CheckToken(secret string, now time.Time) (Principal, Token, error) {
	if _, ok := ParseToken(secret); !ok {
		return Principal{}, Token{}, ErrInvalidToken
	}
	id, ok := s.byHash[TokenHash(secret)]
	if !ok {
		return Principal{}, Token{}, ErrInvalidToken
	}
	t := s.r.tokens[id]
	switch {
	case !t.RevokedAt.IsZero():
		return Principal{}, t, ErrTokenRevoked
	case !now.Before(t.ExpiresAt):
		return Principal{}, t, ErrTokenExpired
	}
	p := Principal{Name: t.Owner, TokenID: t.ID, ReadOnly: t.ReadOnly, Repos: t.Repos}
	if u, ok := s.r.users[t.Owner]; ok && !u.Disabled {
		p.Kind = KindUser
	} else if a, ok := s.r.sas[t.Owner]; ok && !a.Disabled {
		p.Kind = KindServiceAccount
	} else {
		return Principal{}, t, ErrOwnerDisabled
	}
	return p, t, nil
}

// PrincipalOf returns the principal a name stands for: a user or a service
// account, whichever holds the name (they share one namespace).
func (s *Snapshot) PrincipalOf(name string) (Principal, bool) {
	if _, ok := s.r.users[name]; ok {
		return Principal{Name: name, Kind: KindUser}, true
	}
	if _, ok := s.r.sas[name]; ok {
		return Principal{Name: name, Kind: KindServiceAccount}, true
	}
	return Principal{}, false
}

// User, ServiceAccount, Group and Token return one record, as a copy.
func (s *Snapshot) User(name string) (User, bool) {
	u, ok := s.r.users[name]
	return u.clone(), ok
}

func (s *Snapshot) ServiceAccount(name string) (ServiceAccount, bool) {
	a, ok := s.r.sas[name]
	return a.clone(), ok
}

func (s *Snapshot) Group(name string) (Group, bool) {
	g, ok := s.r.groups[name]
	return g.clone(), ok
}

func (s *Snapshot) Token(id string) (Token, bool) {
	t, ok := s.r.tokens[id]
	return t, ok
}

// Users, ServiceAccounts and Groups list copies sorted by name; Tokens lists
// the tokens sorted by owner, then newest first, then id.
func (s *Snapshot) Users() []User {
	return sortedValues(s.r.users, User.clone, func(u User) string { return u.Name })
}

func (s *Snapshot) ServiceAccounts() []ServiceAccount {
	return sortedValues(s.r.sas, ServiceAccount.clone, func(a ServiceAccount) string { return a.Name })
}

func (s *Snapshot) Groups() []Group {
	return sortedValues(s.r.groups, Group.clone, func(g Group) string { return g.Name })
}

func (s *Snapshot) Tokens() []Token {
	out := slices.Collect(maps.Values(s.r.tokens))
	slices.SortFunc(out, func(a, b Token) int {
		return cmp.Or(cmp.Compare(a.Owner, b.Owner), b.CreatedAt.Compare(a.CreatedAt), cmp.Compare(a.ID, b.ID))
	})
	return out
}

// Members lists the principals that name a group, sorted by name (ruling 1).
// The anonymous group has none.
func (s *Snapshot) Members(group string) []Principal {
	var out []Principal
	for _, u := range s.r.users {
		if slices.Contains(u.Groups, group) {
			out = append(out, Principal{Name: u.Name, Kind: KindUser})
		}
	}
	for _, a := range s.r.sas {
		if slices.Contains(a.Groups, group) {
			out = append(out, Principal{Name: a.Name, Kind: KindServiceAccount})
		}
	}
	slices.SortFunc(out, func(a, b Principal) int { return cmp.Compare(a.Name, b.Name) })
	return out
}

// Empty reports whether the store holds nothing but the two built-in groups:
// what Import requires (spec §5.4).
func (s *Snapshot) Empty() bool {
	if len(s.r.users)+len(s.r.sas)+len(s.r.tokens) > 0 {
		return false
	}
	for name := range s.r.groups {
		if name != AnonymousGroup && name != AdminsGroup {
			return false
		}
	}
	return true
}

func sortedValues[V any](m map[string]V, clone func(V) V, name func(V) string) []V {
	out := make([]V, 0, len(m))
	for _, v := range m {
		out = append(out, clone(v))
	}
	slices.SortFunc(out, func(a, b V) int { return cmp.Compare(name(a), name(b)) })
	return out
}

// Rights is what a principal may do: admin or not, and a level per repo,
// each with the group it comes from. It is immutable and cheap to copy: the
// map is shared, the cap is applied on the way out.
type Rights struct {
	all   bool   // root
	admin string // the group that gives admin, "" for none
	// star is the best '*' grant of every group; starNamed the best of every
	// group but anonymous, which is what a hosted repo sees (ruling 5).
	star, starNamed Grant
	repos           map[string]Grant
	// reposNamed is repos without the anonymous group's grants, which is
	// what a tunnel repo that sets no clients sees (tunnel spec §6.3).
	reposNamed map[string]Grant
	cap        Level // Read for a read-only token, None for no cap
	// scope is a scoped token's repos (hosted spec §7.2), nil for none: a
	// repo outside it has no level, and '*' is never inside it.
	scope []string
}

// Grant is one right and where it comes from: the level on a repo (or '*')
// and the group that grants it.
type Grant struct {
	Repo  string `json:"repo"`
	Level Level  `json:"level"`
	Group string `json:"group"`
}

// better reports whether a beats b: the higher level, then the first group by
// name, so that a source is the same whatever the order of a principal's
// groups.
func better(a, b Grant) bool {
	return a.Level > b.Level || a.Level == b.Level && a.Level > None && (b.Group == "" || a.Group < b.Group)
}

// newRights resolves the union of groups. A group's grant of None is not a
// grant.
func newRights(groups []Group) Rights {
	r := Rights{repos: map[string]Grant{}, reposNamed: map[string]Grant{}}
	for _, g := range groups {
		if g.Admin && (r.admin == "" || g.Name < r.admin) && g.Name != AnonymousGroup {
			r.admin = g.Name
		}
		for repo, lvl := range g.Grants {
			grant := Grant{Repo: repo, Level: lvl, Group: g.Name}
			if repo == AllRepos {
				if better(grant, r.star) {
					r.star = grant
				}
				if g.Name != AnonymousGroup && better(grant, r.starNamed) {
					r.starNamed = grant
				}
				continue
			}
			if better(grant, r.repos[repo]) {
				r.repos[repo] = grant
			}
			if g.Name != AnonymousGroup && better(grant, r.reposNamed[repo]) {
				r.reposNamed[repo] = grant
			}
		}
	}
	return r
}

// Admin reports whether the principal has the admin right (spec §4.2). A
// read-only token never has it, nor a scoped one (Plan P ruling R5): admin
// reaches every repo and every identity, which a scope exists to rule out.
func (r Rights) Admin() bool { return r.all || r.admin != "" && r.cap == None && r.scope == nil }

// Scoped reports whether the rights are a scoped token's, narrowed to some
// repos (hosted spec §7.2).
func (r Rights) Scoped() bool { return r.scope != nil }

// AdminGroup is the group that gives the admin right, "" for none (and for
// root, which needs no group).
func (r Rights) AdminGroup() string {
	if !r.Admin() {
		return ""
	}
	return r.admin
}

// Level is the principal's level on a repo. hosted says the repo is a hosted
// one, which the anonymous group's '*' never reaches (ruling 5). Only authz
// knows which repos are hosted: every other package asks it (authz.Service
// Level, LevelIn and SourceIn, Plan P ruling R6). For AllRepos, hosted says
// that some configured repo is hosted, so that "reads every repo" is never
// true of a principal that reads the hosted ones only through anonymous.
func (r Rights) Level(repo string, hosted bool) Level {
	l, _ := r.Source(repo, hosted)
	return l
}

// Source is Level with the group that grants it, "" when nothing does. A
// repo's own grant wins over a '*' of the same level: it is the one an
// administrator wrote for that repo.
//
// A scoped token has no level on a repo outside its scope, and none on '*',
// which no scope covers (hosted spec §7.2).
func (r Rights) Source(repo string, hosted bool) (Level, string) {
	if r.all {
		return Delete, ""
	}
	if r.scope != nil && !slices.Contains(r.scope, repo) {
		return None, ""
	}
	best := r.repos[repo]
	star := r.star
	if hosted {
		star = r.starNamed
	}
	if star.Level > best.Level {
		best = star
	}
	return r.capped(best.Level), best.Group
}

// NamedSource is the level a principal has on a tunnel repo, with the group
// that grants it: the repo's own grant and nothing else, so that no '*' of
// any group, anonymous's and admins' included, reaches it (tunnel spec §6.3,
// ruling 2), and root, which holds every right without a grant, has none
// (ruling 10). A read-only cap and a token's scope apply as everywhere: a
// repo outside the scope has no level.
func (r Rights) NamedSource(repo string) (Level, string) {
	return r.namedSource(repo, r.repos)
}

// NamedSourceNoAnonymous is NamedSource without the anonymous group's
// grants, which every user and service account carries: the level on a
// tunnel repo that sets no clients, where a grant of anonymous grants nothing
// to anyone (tunnel spec §6.3, controller ruling T3c).
func (r Rights) NamedSourceNoAnonymous(repo string) (Level, string) {
	return r.namedSource(repo, r.reposNamed)
}

func (r Rights) namedSource(repo string, grants map[string]Grant) (Level, string) {
	if r.all {
		return None, ""
	}
	if r.scope != nil && !slices.Contains(r.scope, repo) {
		return None, ""
	}
	g := grants[repo]
	return r.capped(g.Level), g.Group
}

// NamedLevel is NamedSource without the group.
func (r Rights) NamedLevel(repo string) Level {
	l, _ := r.NamedSource(repo)
	return l
}

func (r Rights) capped(l Level) Level {
	if r.cap != None && l > r.cap {
		return r.cap
	}
	return l
}

// Grants lists the grants that count, the best per repo key, '*' first and
// then by repo, capped: what the Access page and the MCP access tool show
// (spec §7.2, §9.2). Root has none to list: it has everything.
//
// A scoped token's grants are one per repo of its scope that anything
// reaches, the repo's own grant or a '*' as Source gives it for a proxy
// repo, and no '*' entry: the scope is what it may reach (hosted spec §7.2).
func (r Rights) Grants() []Grant {
	var out []Grant
	if r.scope != nil {
		for _, repo := range r.scope {
			if lvl, group := r.Source(repo, false); lvl > None {
				out = append(out, Grant{Repo: repo, Level: lvl, Group: group})
			}
		}
		return out
	}
	if r.star.Level > None {
		out = append(out, Grant{Repo: AllRepos, Level: r.capped(r.star.Level), Group: r.star.Group})
	}
	for _, repo := range slices.Sorted(maps.Keys(r.repos)) {
		g := r.repos[repo]
		g.Level = r.capped(g.Level)
		out = append(out, g)
	}
	return out
}

// Preview returns the snapshot a change would leave, validated as Apply
// validates it, without writing anything. authz checks against it what a
// change would do to rights: that the last admin keeps the right, that an
// admin does not lock themself out (spec §4.2).
func (s *Snapshot) Preview(ch Change, now time.Time) (*Snapshot, error) {
	next, err := s.r.apply(ch, now.UTC())
	if err != nil {
		return nil, err
	}
	return newSnapshot(next), nil
}
