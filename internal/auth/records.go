package auth

import (
	"maps"
	"slices"
	"time"
)

// The records of spec §4, one JSON file each (§5.1). A user's, a service
// account's and a group's name is its id: a name never changes (renaming is
// delete and create, §4.1), and the directory a file is in says its kind. A
// token's id is its public id.
//
// Membership is kept on the principal (ruling 1): a group record has no
// member list, and the members of a group are computed from the snapshot.

// User is a person who signs in to the admin UI with a password.
type User struct {
	Name         string `json:"name"`
	PasswordHash string `json:"password_hash"`
	// MustChange is set by an admin's creation or reset: the next sign-in
	// leads to the password page and nothing else (spec §4.1).
	MustChange bool     `json:"must_change,omitempty"`
	Disabled   bool     `json:"disabled,omitempty"`
	Groups     []string `json:"groups"`
	// PasswordChangedAt is when the password was last set, by creation, by
	// the user or by an admin's reset. The admin UI ends every session
	// created before it (spec §7.1).
	PasswordChangedAt time.Time `json:"password_changed_at"`
	CreatedAt         time.Time `json:"created_at"`
	UpdatedAt         time.Time `json:"updated_at"`
}

// ServiceAccount is what CI jobs and agents authenticate as, by token only.
type ServiceAccount struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	// Owner is the user responsible for it: informational, shown in lists.
	// Deleting that user clears it.
	Owner     string    `json:"owner,omitempty"`
	Disabled  bool      `json:"disabled,omitempty"`
	Groups    []string  `json:"groups"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Group gives its members rights: a level per repo name or '*', and
// optionally admin (spec §4.2). The firewall step adds a scanner flag beside
// Admin.
type Group struct {
	Name        string           `json:"name"`
	Description string           `json:"description,omitempty"`
	Admin       bool             `json:"admin,omitempty"`
	Grants      map[string]Level `json:"grants"`
	CreatedAt   time.Time        `json:"created_at"`
	UpdatedAt   time.Time        `json:"updated_at"`
}

// Builtin reports whether the group is one of the two that exist from the
// first start and can never be deleted.
func (g Group) Builtin() bool { return g.Name == AnonymousGroup || g.Name == AdminsGroup }

// Token is a credential's record. The secret is never stored: Hash is its
// sha256, the key a request is looked up by, and ID the public part of it.
// Zero times are unset.
type Token struct {
	ID    string `json:"id"`
	Hash  string `json:"hash"`
	Owner string `json:"owner"`
	// Name is free text, "gitlab runners".
	Name     string `json:"name"`
	ReadOnly bool   `json:"read_only,omitempty"`
	// Repos is the token's scope (hosted spec §7.2): exact repo names,
	// sorted, without duplicates, at most MaxTokenRepos. The owner's rights
	// are narrowed to them, and the admin right goes (Plan P ruling R5).
	// Empty is every repo of the owner, as before scopes existed. A repo
	// that is not configured is kept, dormant, like a group's grant (auth
	// spec §4.2).
	//
	// A binary older than data format 4 would read a scoped token and drop
	// the field, widening the token; format 4 keeps such a binary from
	// opening the data directory at all.
	Repos     []string  `json:"repos,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	CreatedBy string    `json:"created_by"`
	ExpiresAt time.Time `json:"expires_at"`
	// LastUsedAt and LastUsedIP are written at most once a minute from
	// memory (spec §4.3, ruling 7).
	LastUsedAt time.Time `json:"last_used_at,omitzero"`
	LastUsedIP string    `json:"last_used_ip,omitempty"`
	RevokedAt  time.Time `json:"revoked_at,omitzero"`
	RevokedBy  string    `json:"revoked_by,omitempty"`
	// ExpiryAudited says that the token.expire record of this token was
	// written, so that the workers write it once however often they look.
	ExpiryAudited bool `json:"expiry_audited,omitempty"`
}

// The states of a token, as the Tokens page and kissmirror_tokens{state}
// count them (spec §6.7).
const (
	TokenActive   = "active"
	TokenExpiring = "expiring"
	TokenExpired  = "expired"
	TokenRevoked  = "revoked"
)

// ExpiringWithin is how close to its expiry a token counts as expiring: the
// window /_status and the Tokens page's filter use (spec §4.3, §7.2).
const ExpiringWithin = 14 * 24 * time.Hour

// State says what a token is at now. A revoked token stays revoked after its
// expiry, so that the page says what someone did rather than what time did.
func (t Token) State(now time.Time) string {
	switch {
	case !t.RevokedAt.IsZero():
		return TokenRevoked
	case !now.Before(t.ExpiresAt):
		return TokenExpired
	case t.ExpiresAt.Sub(now) <= ExpiringWithin:
		return TokenExpiring
	}
	return TokenActive
}

// Change is one validated change of the store, applied as a whole (spec
// §5.3): records to put, whole, and records to delete, by name or id.
//
// Two consequences are applied by the store itself, in the same change, so
// that no caller can forget them: deleting a group removes it from every
// principal that lists it (ruling 1), and deleting a user clears it as the
// owner of the service accounts that name it. A principal cannot be deleted
// while it still owns tokens: the change must delete them too.
type Change struct {
	PutUsers           []User
	PutServiceAccounts []ServiceAccount
	PutGroups          []Group
	PutTokens          []Token

	DeleteUsers           []string
	DeleteServiceAccounts []string
	DeleteGroups          []string
	DeleteTokens          []string // ids
}

// Empty reports whether the change changes nothing.
func (c Change) Empty() bool {
	return len(c.PutUsers)+len(c.PutServiceAccounts)+len(c.PutGroups)+len(c.PutTokens)+
		len(c.DeleteUsers)+len(c.DeleteServiceAccounts)+len(c.DeleteGroups)+len(c.DeleteTokens) == 0
}

// records is every record by name or id: the content of a snapshot, and of
// the store's directory.
type records struct {
	users  map[string]User
	sas    map[string]ServiceAccount
	groups map[string]Group
	tokens map[string]Token
}

func newRecords() records {
	return records{
		users: map[string]User{}, sas: map[string]ServiceAccount{},
		groups: map[string]Group{}, tokens: map[string]Token{},
	}
}

// clone copies the maps. The records' own slices and maps are shared: a
// record is replaced whole, never changed in place.
func (r records) clone() records {
	return records{users: maps.Clone(r.users), sas: maps.Clone(r.sas), groups: maps.Clone(r.groups), tokens: maps.Clone(r.tokens)}
}

// The copies a caller gets, so that nothing outside can change a record the
// snapshot holds.
func (u User) clone() User                     { u.Groups = slices.Clone(u.Groups); return u }
func (a ServiceAccount) clone() ServiceAccount { a.Groups = slices.Clone(a.Groups); return a }
func (g Group) clone() Group                   { g.Grants = maps.Clone(g.Grants); return g }
