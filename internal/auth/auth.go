// Package auth holds the identities of the auth spec: users, service
// accounts, groups with their grants, and tokens (§4); the rights they add up
// to; passwords and tokens as bytes; and the store that keeps them in
// <data>/auth/ (§5).
//
// Nothing here decides anything or writes an audit record: that is the authz
// package, the one decision point (§2). This package answers "what is
// recorded" and "what does it add up to", from an immutable Snapshot that a
// request reads without a lock.
package auth

import (
	"errors"
	"fmt"
	"regexp"

	"github.com/zone33hq/kissmirror/internal/store"
)

// Level is what a grant gives on a repo (spec §4.2). Levels are ordered and
// each includes the ones below it, so a check is a comparison.
type Level int

const (
	None Level = iota
	Read
	Write
	Delete
)

var levelNames = [...]string{None: "none", Read: "read", Write: "write", Delete: "delete"}

// String is the level's spelling in the file, the UI, the CLI and the audit
// log.
func (l Level) String() string {
	if l < None || l > Delete {
		return fmt.Sprintf("level(%d)", int(l))
	}
	return levelNames[l]
}

// ParseLevel reads a level as String writes it. "none" is a level (an Access
// report says it), though never a grant's.
func ParseLevel(s string) (Level, error) {
	for l, name := range levelNames {
		if s == name {
			return Level(l), nil
		}
	}
	return None, fmt.Errorf("%q is not a level (read, write or delete)", s)
}

func (l Level) MarshalText() ([]byte, error) {
	if l < None || l > Delete {
		return nil, fmt.Errorf("auth: %d is not a level", int(l))
	}
	return []byte(l.String()), nil
}

func (l *Level) UnmarshalText(b []byte) error {
	v, err := ParseLevel(string(b))
	if err != nil {
		return err
	}
	*l = v
	return nil
}

// Kind is what a principal is, as the audit log's actor_kind says it (spec
// §8.1).
type Kind string

const (
	KindUser           Kind = "user"
	KindServiceAccount Kind = "service_account"
	KindRoot           Kind = "root"
	KindAnonymous      Kind = "anonymous"
	KindSystem         Kind = "system"
)

// The built-in names (spec §4.1, §4.2). root, anonymous and system are
// actors that no user or service account may be named after, so that an
// actor in a log line is never ambiguous; anonymous and admins are the two
// groups that exist from the first start and can never be deleted.
const (
	RootName      = "root"
	AnonymousName = "anonymous"
	SystemName    = "system"
	AdminsGroup   = "admins"
	// AnonymousGroup is the group whose grants are the rights of a request
	// without credentials.
	AnonymousGroup = AnonymousName
)

// Principals that are not records.
var (
	Anonymous = Principal{Name: AnonymousName, Kind: KindAnonymous}
	Root      = Principal{Name: RootName, Kind: KindRoot}
	System    = Principal{Name: SystemName, Kind: KindSystem}
)

// Principal is who a request or a change is from: a user or a service
// account by name, root or anonymous. TokenID, ReadOnly and Repos are set
// when the principal was authenticated by a token; ReadOnly caps its rights
// at read and removes admin (spec §4.2), Repos narrows them to those repos
// and removes admin too (hosted spec §7.2, Plan P ruling R5).
//
// Repos makes a Principal a value that == cannot compare: compare names and
// kinds, or use reflect.DeepEqual.
type Principal struct {
	Name     string   `json:"name"`
	Kind     Kind     `json:"kind"`
	TokenID  string   `json:"token,omitempty"`
	ReadOnly bool     `json:"read_only,omitempty"`
	Repos    []string `json:"repos,omitempty"`
}

// Errors of the store and of token checks. The four token errors are all a
// 401 to a client; they are distinct for the audit record's detail.
var (
	// ErrInvalid is wrapped by every change the store refuses: a bad name, a
	// reference to nothing, a grant the anonymous group cannot hold.
	ErrInvalid = errors.New("auth: invalid")
	// ErrNotEmpty is Import's refusal of a store that already holds
	// identities (spec §5.4).
	ErrNotEmpty = errors.New("auth: the store is not empty")
	// ErrInvalidToken is a credential that is not a token of this instance:
	// malformed, or unknown.
	ErrInvalidToken  = errors.New("auth: invalid token")
	ErrTokenExpired  = errors.New("auth: token expired")
	ErrTokenRevoked  = errors.New("auth: token revoked")
	ErrOwnerDisabled = errors.New("auth: the token's owner is disabled")
)

// invalid wraps ErrInvalid with a sentence that says what is wrong.
func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, args...))
}

var nameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,62}$`)

// ValidName reports whether s can name a user or a service account (spec
// §4.1): lower-case letters, digits, '.', '_' and '-', 1 to 63 characters,
// starting with a letter or a digit, and none of the reserved actors. Names
// are file names in the store, so this is checked before any path is built;
// the grammar alone keeps out '/', "." and "..". Names beginning with '_'
// are reserved too, which the grammar's first character already says.
func ValidName(s string) bool {
	switch s {
	case RootName, AnonymousName, SystemName:
		return false
	}
	return nameRE.MatchString(s)
}

// ValidGroupName reports whether s can name a group: the same grammar,
// without the reserved actors, since the anonymous group is a group of that
// name. Groups have a namespace of their own.
func ValidGroupName(s string) bool { return nameRE.MatchString(s) }

// ValidGrantRepo reports whether s can be the repo of a grant: '*' or a repo
// name as the configuration accepts it. A grant on a repo that is not
// configured is valid and dormant (spec §4.2).
func ValidGrantRepo(s string) bool {
	return s == AllRepos || store.ValidateRepo(s) == nil
}

// AllRepos is the grant key that covers every repo.
const AllRepos = "*"
