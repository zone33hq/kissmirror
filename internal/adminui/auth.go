package adminui

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
)

// Authenticator decides whether submitted credentials are accepted. It is
// the one seam the step-3 spec leaves for users, roles and LDAP (§6): the
// later user store is another implementation, and the pages do not change.
// In this step the credentials are a password alone; the principal is the
// implied "admin", so the answer is a yes or a no.
type Authenticator interface {
	// Authenticate returns true when the submitted credentials are accepted.
	Authenticate(ctx context.Context, password string) bool
}

// PasswordAuthenticator is the single-password implementation of §6. It keeps
// the SHA-256 digest of the secret rather than the secret itself, and compares
// digests: both are 32 bytes whatever the password's length, so the
// comparison, which is constant-time, takes the same time for a password of
// any length. crypto/subtle alone returns early when the lengths differ,
// which would tell a patient client how long the password is.
//
// An empty secret refuses everything, the empty password included: a UI that
// was never given a password must not become one that accepts none.
func PasswordAuthenticator(secret string) Authenticator {
	if secret == "" {
		return passwordAuthenticator{}
	}
	return passwordAuthenticator{sum: sha256.Sum256([]byte(secret)), set: true}
}

type passwordAuthenticator struct {
	sum [sha256.Size]byte
	set bool
}

func (p passwordAuthenticator) Authenticate(_ context.Context, password string) bool {
	got := sha256.Sum256([]byte(password))
	return subtle.ConstantTimeCompare(got[:], p.sum[:]) == 1 && p.set
}

// String and GoString keep even the digest out of fmt and slog: an unsalted
// digest of a short password is a password to anyone with a dictionary.
func (p passwordAuthenticator) String() string   { return "adminui.PasswordAuthenticator" }
func (p passwordAuthenticator) GoString() string { return p.String() }
