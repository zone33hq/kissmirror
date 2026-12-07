package auth

import (
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"
)

var t0 = time.Date(2026, 9, 25, 12, 0, 0, 0, time.UTC)

// fixture is a small instance: the two built-in groups, a group per shape of
// grant, and principals in every state the rights table needs.
func fixture() records {
	r := newRecords()
	for _, g := range []Group{
		{Name: AnonymousGroup, Grants: map[string]Level{AllRepos: Read}},
		{Name: AdminsGroup, Admin: true, Grants: map[string]Level{AllRepos: Delete}},
		{Name: "dev", Grants: map[string]Level{"pypi": Write, "npm": Read}},
		{Name: "ops", Grants: map[string]Level{AllRepos: Write}},
		{Name: "gone", Grants: map[string]Level{"removed-repo": Delete}},
		{Name: "pushers", Grants: map[string]Level{"pypi": Write}},
	} {
		g.CreatedAt, g.UpdatedAt = t0, t0
		r.groups[g.Name] = g
	}
	for _, u := range []User{
		{Name: "alice", Groups: []string{"dev"}},
		{Name: "bob", Groups: []string{"dev", "ops"}},
		{Name: "carol", Groups: []string{AdminsGroup}},
		{Name: "dave", Groups: []string{AdminsGroup}, Disabled: true},
		{Name: "erin"},
		{Name: "frank", Groups: []string{"gone", "no-such-group"}},
		{Name: "gina", Groups: []string{"pushers", "dev"}},
	} {
		u.PasswordHash = testHash
		u.CreatedAt, u.UpdatedAt, u.PasswordChangedAt = t0, t0, t0
		r.users[u.Name] = u
	}
	r.sas["ci"] = ServiceAccount{Name: "ci", Groups: []string{"dev"}, CreatedAt: t0, UpdatedAt: t0}
	r.sas["old-ci"] = ServiceAccount{Name: "old-ci", Groups: []string{"ops"}, Disabled: true, CreatedAt: t0, UpdatedAt: t0}
	return r
}

// testHash is a cheap hash of "password-of-test", for records that need one.
var testHash, _ = hashPassword("password-of-test", 1)

func user(name string) Principal { return Principal{Name: name, Kind: KindUser} }

// The rights table of spec §4.2 and §12.1: union, levels, '*', dormant
// grants, the read-only cap, disabled principals, root, anonymous and its '*'
// that never matches a hosted repo (ruling 5).
func TestRights(t *testing.T) {
	s := newSnapshot(fixture())
	cases := []struct {
		name   string
		p      Principal
		repo   string
		hosted bool
		want   Level
		admin  bool
	}{
		{"a group's own grant", user("alice"), "pypi", false, Write, false},
		{"a lower grant of the same group", user("alice"), "npm", false, Read, false},
		{"anonymous's star counts for everyone", user("alice"), "docker", false, Read, false},
		{"the union takes the highest", user("bob"), "npm", false, Write, false},
		{"another group's star", user("bob"), "docker", false, Write, false},
		{"admins", user("carol"), "anything", false, Delete, true},
		{"disabled: nothing, not even anonymous's", user("dave"), "docker", false, None, false},
		{"no groups: anonymous's rights", user("erin"), "pypi", false, Read, false},
		{"a dormant grant is data", user("frank"), "removed-repo", false, Delete, false},
		{"an unknown group grants nothing", user("frank"), "pypi", false, Read, false},
		{"unknown principal", user("nobody"), "pypi", false, None, false},
		{"service account", Principal{Name: "ci", Kind: KindServiceAccount}, "pypi", false, Write, false},
		{"disabled service account", Principal{Name: "old-ci", Kind: KindServiceAccount}, "pypi", false, None, false},
		{"a user's name is not a service account's", Principal{Name: "alice", Kind: KindServiceAccount}, "pypi", false, None, false},
		{"read-only cap", Principal{Name: "carol", Kind: KindUser, TokenID: "abc", ReadOnly: true}, "pypi", false, Read, false},
		{"read-only cap on nothing", Principal{Name: "dave", Kind: KindUser, ReadOnly: true}, "pypi", false, None, false},
		{"root", Root, "pypi", false, Delete, true},
		{"root is not cappable", Principal{Name: RootName, Kind: KindRoot, ReadOnly: true}, "pypi", true, Delete, true},
		{"anonymous", Anonymous, "pypi", false, Read, false},
		{"anonymous's star never matches a hosted repo", Anonymous, "hosted", true, None, false},
		{"a user through anonymous's star, hosted", user("erin"), "hosted", true, None, false},
		{"another group's star matches a hosted repo", user("bob"), "hosted", true, Write, false},
		{"admins' star matches a hosted repo", user("carol"), "hosted", true, Delete, true},
		{"system has no rights", System, "pypi", false, None, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := s.Rights(c.p)
			if got := r.Level(c.repo, c.hosted); got != c.want {
				t.Errorf("level on %s = %v, want %v", c.repo, got, c.want)
			}
			if r.Admin() != c.admin {
				t.Errorf("admin = %v, want %v", r.Admin(), c.admin)
			}
		})
	}

	// A hosted repo named in anonymous's grants is readable anonymously.
	f := fixture()
	f.groups[AnonymousGroup].Grants["hosted"] = Read
	if got := newSnapshot(f).Rights(Anonymous).Level("hosted", true); got != Read {
		t.Errorf("a named hosted grant: %v", got)
	}
}

// Every right says where it comes from: the group of the highest grant, a
// repo's own grant before a star of the same level, then the first group by
// name.
func TestRightsSources(t *testing.T) {
	s := newSnapshot(fixture())
	cases := []struct {
		p           Principal
		repo, group string
		want        Level
	}{
		{user("alice"), "pypi", "dev", Write},
		{user("alice"), "docker", AnonymousGroup, Read},
		{user("bob"), "npm", "ops", Write},
		{user("bob"), "pypi", "dev", Write},  // dev's own grant beats ops' star of the same level
		{user("gina"), "pypi", "dev", Write}, // two own grants of one level: the first group by name
		{user("carol"), "pypi", AdminsGroup, Delete},
		{user("dave"), "pypi", "", None},
	}
	for _, c := range cases {
		lvl, group := s.Rights(c.p).Source(c.repo, false)
		if lvl != c.want || group != c.group {
			t.Errorf("%s on %s: %v from %q, want %v from %q", c.p.Name, c.repo, lvl, group, c.want, c.group)
		}
	}
	if g := s.Rights(user("carol")).AdminGroup(); g != AdminsGroup {
		t.Errorf("carol's admin comes from %q", g)
	}
	// Grants lists what counts, star first, then by repo, capped.
	got := s.Rights(user("bob")).Grants()
	want := []Grant{{AllRepos, Write, "ops"}, {"npm", Read, "dev"}, {"pypi", Write, "dev"}}
	if !slices.Equal(got, want) {
		t.Errorf("bob's grants: %v, want %v", got, want)
	}
	capped := s.Rights(Principal{Name: "bob", Kind: KindUser, ReadOnly: true}).Grants()
	for _, g := range capped {
		if g.Level != Read {
			t.Errorf("a capped grant: %v", g)
		}
	}
}

// A token is checked by its hash, then by its state and its owner's (spec
// §4.3, §6.2); each failure is its own error for the audit record.
func TestCheckToken(t *testing.T) {
	r := fixture()
	type tok struct {
		owner   string
		mutate  func(*Token)
		want    error
		kind    Kind
		readOnl bool
	}
	cases := map[string]tok{
		"valid user token":       {owner: "alice", kind: KindUser},
		"valid read-only":        {owner: "carol", mutate: func(t *Token) { t.ReadOnly = true }, kind: KindUser, readOnl: true},
		"valid service account":  {owner: "ci", kind: KindServiceAccount},
		"expired":                {owner: "alice", mutate: func(t *Token) { t.ExpiresAt = t0 }, want: ErrTokenExpired},
		"revoked":                {owner: "alice", mutate: func(t *Token) { t.RevokedAt = t0.Add(-time.Hour); t.RevokedBy = "carol" }, want: ErrTokenRevoked},
		"disabled user":          {owner: "dave", want: ErrOwnerDisabled},
		"disabled service acct":  {owner: "old-ci", want: ErrOwnerDisabled},
		"owner no longer exists": {owner: "zed", want: ErrOwnerDisabled},
	}
	secrets := map[string]string{}
	for name, c := range cases {
		secret, id, hash, err := NewToken(c.owner)
		if err != nil {
			t.Fatal(err)
		}
		tk := Token{ID: id, Hash: hash, Owner: c.owner, Name: name, CreatedAt: t0.Add(-24 * time.Hour), CreatedBy: "carol", ExpiresAt: t0.Add(24 * time.Hour)}
		if c.mutate != nil {
			c.mutate(&tk)
		}
		r.tokens[id] = tk
		secrets[name] = secret
	}
	s := newSnapshot(r)
	for name, c := range cases {
		p, tk, err := s.CheckToken(secrets[name], t0)
		if !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
			continue
		}
		if c.want != nil {
			continue
		}
		if p.Name != c.owner || p.Kind != c.kind || p.TokenID != tk.ID || p.ReadOnly != c.readOnl || tk.Hash != TokenHash(secrets[name]) {
			t.Errorf("%s: principal %+v, token %+v", name, p, tk)
		}
	}
	unknown, _, _, _ := NewToken("alice")
	for _, bad := range []string{unknown, "", "km_alice_short", "Bearer x"} {
		if _, _, err := s.CheckToken(bad, t0); !errors.Is(err, ErrInvalidToken) {
			t.Errorf("CheckToken(%q): %v", bad, err)
		}
	}
	// A secret whose owner part was changed hashes to nothing known.
	forged := "km_bob_" + secrets["valid user token"][len("km_alice_"):]
	if _, _, err := s.CheckToken(forged, t0); !errors.Is(err, ErrInvalidToken) {
		t.Errorf("a forged owner: %v", err)
	}
}

// Accessors give copies: a caller that changes what it was given does not
// change the snapshot every request reads.
func TestSnapshotAccessorsCopy(t *testing.T) {
	s := newSnapshot(fixture())
	u, ok := s.User("bob")
	if !ok {
		t.Fatal("bob")
	}
	u.Groups[0] = AdminsGroup
	g, _ := s.Group("dev")
	g.Grants["pypi"] = Delete
	if again, _ := s.User("bob"); again.Groups[0] != "dev" {
		t.Fatal("a user's groups were changed through a copy")
	}
	if again, _ := s.Group("dev"); again.Grants["pypi"] != Write {
		t.Fatal("a group's grants were changed through a copy")
	}
	for _, u := range s.Users() {
		u.Groups = append(u.Groups[:0], AdminsGroup)
	}
	if s.Rights(user("alice")).Admin() {
		t.Fatal("rights changed through a listed copy")
	}
	names := func(n int, f func(int) string) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = f(i)
		}
		return out
	}
	users := s.Users()
	if got := names(len(users), func(i int) string { return users[i].Name }); !slices.IsSorted(got) || len(got) != 7 {
		t.Errorf("users: %v", got)
	}
	groups := s.Groups()
	if got := names(len(groups), func(i int) string { return groups[i].Name }); !slices.IsSorted(got) || len(got) != 6 {
		t.Errorf("groups: %v", got)
	}
	if m := s.Members("dev"); !reflect.DeepEqual(m, []Principal{user("alice"), user("bob"), {Name: "ci", Kind: KindServiceAccount}, user("gina")}) {
		t.Errorf("members of dev: %v", m)
	}
	for name, want := range map[string]bool{AdminsGroup: true, AnonymousGroup: true, "dev": false} {
		if g, _ := s.Group(name); g.Builtin() != want {
			t.Errorf("%s: builtin %v", name, g.Builtin())
		}
	}
}

// A tunnel repo is reached by a grant that names it: NamedLevel reads the
// repo's own grant only, never a group's '*' (anonymous's included), never
// root's everything, and keeps a read-only cap and a token's scope (tunnel
// spec §6.3, rulings 2 and 10).
func TestNamedLevel(t *testing.T) {
	r := newRecords()
	for _, g := range []Group{
		{Name: AnonymousGroup, Grants: map[string]Level{AllRepos: Read}},
		{Name: AdminsGroup, Admin: true, Grants: map[string]Level{AllRepos: Delete}},
		{Name: "ci", Grants: map[string]Level{AllRepos: Read}},
		{Name: "pay", Grants: map[string]Level{"payments": Read}},
	} {
		g.CreatedAt, g.UpdatedAt = t0, t0
		r.groups[g.Name] = g
	}
	for _, u := range []User{
		{Name: "cia", Groups: []string{"ci"}},
		{Name: "paula", Groups: []string{"pay"}},
		{Name: "adam", Groups: []string{AdminsGroup}},
	} {
		u.PasswordHash = testHash
		u.CreatedAt, u.UpdatedAt, u.PasswordChangedAt = t0, t0, t0
		r.users[u.Name] = u
	}
	s := newSnapshot(r)

	if got := s.Rights(Root).NamedLevel("payments"); got != None {
		t.Errorf("root: %v", got)
	}
	if got := s.Rights(Root).Level("payments", false); got != Delete {
		t.Errorf("root keeps everything on the other repos: %v", got)
	}
	if lvl, group := s.Rights(Root).NamedSource("payments"); lvl != None || group != "" {
		t.Errorf("root's source: %v %q", lvl, group)
	}
	paula := user("paula")
	for _, tc := range []struct {
		name string
		p    Principal
		want Level
	}{
		{"a '*' group", user("cia"), None},
		{"the group that names it", paula, Read},
		{"admins' '*'", user("adam"), None},
		{"anonymous's '*'", Anonymous, None},
		{"a read-only token", Principal{Name: "paula", Kind: KindUser, TokenID: "t1", ReadOnly: true}, Read},
		{"a token scoped elsewhere", Principal{Name: "paula", Kind: KindUser, TokenID: "t2", Repos: []string{"pypi"}}, None},
		{"a token scoped to it", Principal{Name: "paula", Kind: KindUser, TokenID: "t3", Repos: []string{"payments"}}, Read},
		{"a scope names it but the owner has no grant", Principal{Name: "cia", Kind: KindUser, TokenID: "t4", Repos: []string{"payments"}}, None},
	} {
		if got := s.Rights(tc.p).NamedLevel("payments"); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}
