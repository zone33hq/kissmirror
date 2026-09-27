package auth

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/jonhicks/kissmirror/internal/store"
)

// The longest free texts a record holds, in characters.
const (
	MaxDescription = 200
	MaxTokenName   = 100
)

// MaxTokenRepos is how many repos a token's scope may name (hosted spec
// §7.2): a scope is a short list a person types, and every request of the
// token looks its repo up in it.
const MaxTokenRepos = 64

// TokenRepos is a token's scope as a record holds it: each name a repo name
// as the configuration accepts it (never '*': no scope already means every
// repo), sorted, duplicates dropped, at most MaxTokenRepos. A repo that is
// not configured is accepted: the scope keeps it, dormant (auth spec §4.2).
// nil and an empty list are no scope, returned as nil.
func TokenRepos(repos []string) ([]string, error) {
	if len(repos) == 0 {
		return nil, nil
	}
	out := slices.Clone(repos)
	for _, r := range out {
		if r == AllRepos {
			return nil, invalid("a token's repos are repo names; a token without repos already reaches every repo of its owner")
		}
		if store.ValidateRepo(r) != nil {
			return nil, invalid("%q is not a repo name", short(r))
		}
	}
	slices.Sort(out)
	out = slices.Compact(out)
	if len(out) > MaxTokenRepos {
		return nil, invalid("a token names at most %d repos (%d given)", MaxTokenRepos, len(out))
	}
	return out, nil
}

// ScopeText says what a token reaches, as the Tokens pages and `kissmirror
// token list` show it: "full", "read-only", "repos: a,b" or "read-only,
// repos: a,b" (hosted spec §7.2).
func ScopeText(readOnly bool, repos []string) string {
	var parts []string
	if readOnly {
		parts = append(parts, "read-only")
	}
	if len(repos) > 0 {
		parts = append(parts, "repos: "+strings.Join(repos, ","))
	}
	if len(parts) == 0 {
		return "full"
	}
	return strings.Join(parts, ", ")
}

// short cuts a name a client typed to 64 bytes for an error message, which
// quotes it with %q: an overlong name is not echoed whole.
func short(s string) string {
	if len(s) > 64 {
		return s[:64] + "..."
	}
	return s
}

// ValidText reports whether s can be a description or a token's name: valid
// UTF-8, at most max characters, no control character (a newline in a name
// would forge a line of every text log that prints it).
func ValidText(s string, max int) bool {
	if !utf8.ValidString(s) || utf8.RuneCountInString(s) > max {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// The checks of one record on its own: what a file must hold to be read at
// all. key is the file's name without .json.

func checkUser(key string, u User) error {
	switch {
	case !ValidName(u.Name):
		return invalid("%q is not a valid user name (lower-case letters, digits, '.', '_' and '-', 1 to 63, not root, anonymous or system)", u.Name)
	case u.Name != key:
		return invalid("the record is named %q, its file %q", u.Name, key)
	case !ValidPasswordHash(u.PasswordHash):
		return invalid("user %q has no valid password hash", u.Name)
	}
	return checkGroupList("user "+u.Name, u.Groups)
}

func checkServiceAccount(key string, a ServiceAccount) error {
	switch {
	case !ValidName(a.Name):
		return invalid("%q is not a valid service account name (lower-case letters, digits, '.', '_' and '-', 1 to 63, not root, anonymous or system)", a.Name)
	case a.Name != key:
		return invalid("the record is named %q, its file %q", a.Name, key)
	case a.Owner != "" && !ValidName(a.Owner):
		return invalid("service account %q: %q cannot be an owner", a.Name, a.Owner)
	case !ValidText(a.Description, MaxDescription):
		return invalid("service account %q: the description must be at most %d characters, without control characters", a.Name, MaxDescription)
	}
	return checkGroupList("service account "+a.Name, a.Groups)
}

// checkGroupList checks the names a principal lists; that each group exists
// is checked against the whole store, by checkGroupsExist.
func checkGroupList(who string, groups []string) error {
	for i, g := range groups {
		switch {
		case !ValidGroupName(g):
			return invalid("%s: %q is not a valid group name", who, g)
		case g == AnonymousGroup:
			return invalid("%s: the anonymous group has no members", who)
		case slices.Contains(groups[:i], g):
			return invalid("%s: group %q is listed twice", who, g)
		}
	}
	return nil
}

func checkGroup(key string, g Group) error {
	switch {
	case !ValidGroupName(g.Name):
		return invalid("%q is not a valid group name (lower-case letters, digits, '.', '_' and '-', 1 to 63)", g.Name)
	case g.Name != key:
		return invalid("the record is named %q, its file %q", g.Name, key)
	case !ValidText(g.Description, MaxDescription):
		return invalid("group %q: the description must be at most %d characters, without control characters", g.Name, MaxDescription)
	case g.Name == AnonymousGroup && g.Admin:
		return invalid("the anonymous group cannot have the admin right")
	}
	for repo, lvl := range g.Grants {
		switch {
		case !ValidGrantRepo(repo):
			return invalid("group %q: %q is neither a repo name nor '*'", g.Name, repo)
		case lvl < Read || lvl > Delete:
			return invalid("group %q: the grant on %q is not read, write or delete", g.Name, repo)
		case g.Name == AnonymousGroup && lvl != Read:
			return invalid("the anonymous group can only read (the grant on %q is %s)", repo, lvl)
		}
	}
	return nil
}

func checkToken(key string, t Token) error {
	switch {
	case len(t.Hash) != 64 || !isLowerHex(t.Hash):
		return invalid("token %q: the hash is not a sha256 in hexadecimal", t.ID)
	case t.ID != t.Hash[:idLen]:
		return invalid("token %q: the id is not the start of its hash", t.ID)
	case t.ID != key:
		return invalid("the record is token %q, its file %q", t.ID, key)
	case !ValidName(t.Owner):
		return invalid("token %q: %q cannot own a token", t.ID, t.Owner)
	case t.ExpiresAt.IsZero():
		return invalid("token %q has no expiry", t.ID)
	case !ValidText(t.Name, MaxTokenName):
		return invalid("token %q: the name must be at most %d characters, without control characters", t.ID, MaxTokenName)
	case len(t.Repos) > MaxTokenRepos:
		return invalid("token %q names %d repos, more than %d", t.ID, len(t.Repos), MaxTokenRepos)
	}
	for i, r := range t.Repos {
		switch {
		case store.ValidateRepo(r) != nil:
			return invalid("token %q: %q is not a repo name", t.ID, short(r))
		case i > 0 && t.Repos[i-1] >= r:
			// Sorted and unique, as TokenRepos makes them: a scope read
			// back is the scope written, and a hand-edited file that
			// repeats or shuffles names is a mistake worth stopping on.
			return invalid("token %q: the repos are not sorted without duplicates", t.ID)
		}
	}
	return nil
}

func isLowerHex(s string) bool {
	for i := 0; i < len(s); i++ {
		if c := s[i]; (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// The reference checks: what a record says about the others, against the
// store the change would leave: the groups a principal lists exist, a service
// account's owner is a user, a token's owner exists, and the user and service
// account namespaces do not overlap.
func (r records) checkUserRefs(u User) error {
	if _, ok := r.sas[u.Name]; ok {
		return invalid("%q is already a service account; users and service accounts share one namespace", u.Name)
	}
	return r.checkGroupsExist("user "+u.Name, u.Groups)
}

func (r records) checkServiceAccountRefs(a ServiceAccount) error {
	if _, ok := r.users[a.Name]; ok {
		return invalid("%q is already a user; users and service accounts share one namespace", a.Name)
	}
	if _, ok := r.users[a.Owner]; a.Owner != "" && !ok {
		return invalid("service account %q: its owner %q is not a user", a.Name, a.Owner)
	}
	return r.checkGroupsExist("service account "+a.Name, a.Groups)
}

func (r records) checkTokenRefs(t Token) error {
	_, user := r.users[t.Owner]
	_, sa := r.sas[t.Owner]
	if !user && !sa {
		return invalid("token %q: its owner %q is neither a user nor a service account", t.ID, t.Owner)
	}
	return nil
}

func (r records) checkGroupsExist(who string, groups []string) error {
	for _, g := range groups {
		if _, ok := r.groups[g]; !ok {
			return invalid("%s: there is no group %q", who, g)
		}
	}
	return nil
}
