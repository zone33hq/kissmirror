package config

import "fmt"

// The bounds of the auth block (auth spec §10). A token lives at least a day
// and at most ten years; a password of fewer than eight characters is not
// one any policy accepts, and 256 is the longest a user may type (§4.1); the
// audit log is kept at least a day and at most a century.
const (
	maxTokenMaxDays      = 3650
	minPasswordMinLength = 8
	maxPasswordMinLength = 256
	maxAuditKeepDays     = 36500
)

// AuthSettings is the `auth` block of the auth spec §10: the few figures of
// authentication that belong to the file. Identities themselves are runtime
// data in <data>/auth/ (§2), never configuration.
type AuthSettings struct {
	// TokenDefaultDays is the life of a token created without an expiry.
	TokenDefaultDays int `yaml:"token_default_days"`
	// TokenMaxDays is the longest life a token may be given (§4.3: expiry is
	// mandatory).
	TokenMaxDays int `yaml:"token_max_days"`
	// PasswordMinLength is the shortest password a user may set.
	PasswordMinLength int `yaml:"password_min_length"`
	// AuditKeepDays is how long the audit log's daily files are kept before
	// the nightly workers prune them (§8.4).
	AuditKeepDays int `yaml:"audit_keep_days"`
}

// resolveAuthSettings checks the ranges of §10. The built-in defaults set
// every key, so a zero is one the user wrote. The default life is checked
// against the maximum, so that a token created without an expiry is never
// refused for being too long.
func resolveAuthSettings(a AuthSettings) (AuthSettings, error) {
	switch {
	case a.TokenMaxDays < 1 || a.TokenMaxDays > maxTokenMaxDays:
		return AuthSettings{}, fmt.Errorf("auth.token_max_days: %d is not between 1 and %d (the longest life of a token, in days)",
			a.TokenMaxDays, maxTokenMaxDays)
	case a.TokenDefaultDays < 1 || a.TokenDefaultDays > a.TokenMaxDays:
		return AuthSettings{}, fmt.Errorf("auth.token_default_days: %d is not between 1 and auth.token_max_days (%d)",
			a.TokenDefaultDays, a.TokenMaxDays)
	case a.PasswordMinLength < minPasswordMinLength || a.PasswordMinLength > maxPasswordMinLength:
		return AuthSettings{}, fmt.Errorf("auth.password_min_length: %d is not between %d and %d",
			a.PasswordMinLength, minPasswordMinLength, maxPasswordMinLength)
	case a.AuditKeepDays < 1 || a.AuditKeepDays > maxAuditKeepDays:
		return AuthSettings{}, fmt.Errorf("auth.audit_keep_days: %d is not between 1 and %d (how long the audit log is kept, in days)",
			a.AuditKeepDays, maxAuditKeepDays)
	}
	return a, nil
}
