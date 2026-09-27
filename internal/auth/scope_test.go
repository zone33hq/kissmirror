package auth

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

// A token's scope (hosted spec §7.2): the owner's rights narrowed to the
// scope's repos, never widened, then capped by read_only; no level on '*';
// no admin right (Plan P ruling R5).
func TestScopedRights(t *testing.T) {
	s := newSnapshot(fixture())
	scoped := func(name string, readOnly bool, repos ...string) Principal {
		return Principal{Name: name, Kind: KindUser, TokenID: "abc", ReadOnly: readOnly, Repos: repos}
	}
	cases := []struct {
		name   string
		p      Principal
		repo   string
		hosted bool
		want   Level
	}{
		{"inside the scope, the owner's own grant", scoped("alice", false, "pypi"), "pypi", false, Write},
		{"outside the scope, nothing", scoped("alice", false, "pypi"), "npm", false, None},
		{"outside the scope, not even anonymous's star", scoped("alice", false, "pypi"), "docker", false, None},
		{"inside the scope through a star", scoped("bob", false, "docker"), "docker", false, Write},
		{"a scope never widens", scoped("alice", false, "npm"), "npm", false, Read},
		{"a scope on a repo the owner cannot reach", scoped("erin", false, "tools"), "tools", true, None},
		{"an admin's scoped token", scoped("carol", false, "tools"), "tools", true, Delete},
		{"an admin's scoped token elsewhere", scoped("carol", false, "tools"), "pypi", false, None},
		{"read-only and scoped", scoped("carol", true, "tools"), "tools", true, Read},
		{"no level on '*'", scoped("carol", false, "tools"), AllRepos, false, None},
		{"no level on '*' with hosted repos", scoped("carol", false, "tools"), AllRepos, true, None},
		{"a disabled owner stays at nothing", scoped("dave", false, "pypi"), "pypi", false, None},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := s.Rights(c.p)
			if got := r.Level(c.repo, c.hosted); got != c.want {
				t.Errorf("level on %s = %v, want %v", c.repo, got, c.want)
			}
			if r.Admin() || r.AdminGroup() != "" {
				t.Error("a scoped token has the admin right")
			}
			if !r.Scoped() {
				t.Error("not scoped")
			}
		})
	}
	// Without a scope, the same owner keeps admin and '*'.
	if r := s.Rights(user("carol")); !r.Admin() || r.Scoped() || r.Level(AllRepos, true) != Delete {
		t.Error("carol without a scope")
	}
	// An empty scope is no scope.
	if r := s.Rights(Principal{Name: "carol", Kind: KindUser, Repos: []string{}}); !r.Admin() || r.Scoped() {
		t.Error("an empty scope narrowed the rights")
	}
	// Grants lists the scope's repos that anything reaches, and no '*'.
	got := s.Rights(scoped("bob", false, "docker", "npm", "tools")).Grants()
	want := []Grant{{"docker", Write, "ops"}, {"npm", Write, "ops"}, {"tools", Write, "ops"}}
	if !slices.Equal(got, want) {
		t.Errorf("bob's scoped grants: %v, want %v", got, want)
	}
	if got := s.Rights(scoped("alice", true, "pypi", "tools")).Grants(); !slices.Equal(got, []Grant{{"pypi", Read, "dev"}, {"tools", Read, AnonymousGroup}}) {
		t.Errorf("alice's read-only scoped grants: %v", got)
	}
}

// CheckToken gives the principal the token's scope.
func TestCheckTokenCarriesTheScope(t *testing.T) {
	r := fixture()
	secret, id, hash, err := NewToken("alice")
	if err != nil {
		t.Fatal(err)
	}
	r.tokens[id] = Token{ID: id, Hash: hash, Owner: "alice", Repos: []string{"npm", "pypi"},
		CreatedAt: t0, CreatedBy: "carol", ExpiresAt: t0.Add(time.Hour)}
	p, _, err := newSnapshot(r).CheckToken(secret, t0)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(p.Repos, []string{"npm", "pypi"}) {
		t.Fatalf("principal %+v", p)
	}
	if got := newSnapshot(r).Rights(p).Level("docker", false); got != None {
		t.Errorf("the token reads docker at %v", got)
	}
}

// TokenRepos makes the scope a record holds; checkToken refuses any other.
func TestTokenRepos(t *testing.T) {
	got, err := TokenRepos([]string{"tools", "apps", "tools", "buildcache"})
	if err != nil || !slices.Equal(got, []string{"apps", "buildcache", "tools"}) {
		t.Fatalf("TokenRepos = %v, %v", got, err)
	}
	if got, err := TokenRepos(nil); got != nil || err != nil {
		t.Fatalf("no scope: %v, %v", got, err)
	}
	if got, err := TokenRepos([]string{}); got != nil || err != nil {
		t.Fatalf("an empty scope: %v, %v", got, err)
	}
	many := make([]string, MaxTokenRepos+1)
	for i := range many {
		many[i] = "r" + strings.Repeat("x", i%5) + string(rune('a'+i%26)) + string(rune('a'+i/26))
	}
	for name, in := range map[string][]string{
		"star":       {"*"},
		"bad name":   {"Tools"},
		"a path":     {"a/b"},
		"empty name": {""},
		"reserved":   {"_admin"},
		"too many":   many,
		"long":       {strings.Repeat("a", 5000)},
	} {
		if _, err := TokenRepos(in); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		} else if len(err.Error()) > 200 {
			t.Errorf("%s: the error echoes the whole input (%d bytes)", name, len(err.Error()))
		}
	}
	dup := slices.Clone(many[:MaxTokenRepos])
	if got, err := TokenRepos(append(dup, dup[0])); err != nil || len(got) != MaxTokenRepos {
		t.Errorf("%d names and a duplicate: %d, %v", MaxTokenRepos, len(got), err)
	}

	_, tok := newToken(t, "alice")
	for name, repos := range map[string][]string{
		"unsorted":  {"b", "a"},
		"duplicate": {"a", "a"},
		"bad name":  {"A"},
		"star":      {"*"},
		"too many":  many,
	} {
		tk := tok
		tk.Repos = repos
		if err := checkToken(tk.ID, tk); !errors.Is(err, ErrInvalid) {
			t.Errorf("record %s: %v", name, err)
		}
	}
	tok.Repos = []string{"a", "b"}
	if err := checkToken(tok.ID, tok); err != nil {
		t.Errorf("a valid scope: %v", err)
	}
}

func TestScopeText(t *testing.T) {
	for _, c := range []struct {
		ro    bool
		repos []string
		want  string
	}{
		{false, nil, "full"},
		{true, nil, "read-only"},
		{false, []string{"a", "b"}, "repos: a,b"},
		{true, []string{"a"}, "read-only, repos: a"},
	} {
		if got := ScopeText(c.ro, c.repos); got != c.want {
			t.Errorf("ScopeText(%v, %v) = %q, want %q", c.ro, c.repos, got, c.want)
		}
	}
}
