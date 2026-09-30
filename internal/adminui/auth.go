package adminui

import (
	"context"

	"github.com/zone33hq/kissmirror/internal/auth"
	"github.com/zone33hq/kissmirror/internal/authz"
)

// Authenticator checks a sign-in. It is the seam step 3 left for users
// (step-3 spec §6), now filled: *authz.Service is the implementation, which
// signs root in with the configured password and a user with theirs, and
// audits every attempt (auth spec §7.1). LDAP or OIDC, later, is another
// implementation (§3); the pages do not change, because what a session may do
// is always read from authz, whoever vouched for the name.
//
// mustChange says that the user must change their password before anything
// else. A refusal is authz.ErrInvalidCredentials whatever the reason; a
// sign-in that could not be audited is authz.ErrAuditUnavailable.
type Authenticator interface {
	Login(ctx context.Context, name, password, ip string) (p auth.Principal, mustChange bool, err error)
}

var _ Authenticator = (*authz.Service)(nil)
