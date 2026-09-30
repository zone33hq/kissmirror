package npm

import (
	"errors"

	"github.com/zone33hq/kissmirror/internal/semver"
)

// CheckPublishVersion is the rule for the version of a publish (Plan R
// ruling R3): strict SemVer 2.0, in its canonical form, without build
// metadata, read as npm reads it (internal/semver, ruling R25). npm, pnpm and
// yarn clean the version before they send it (survey §3.6), so only a
// hand-made request is refused: "v1.0.0", "1.0.0 " or "01.0.0" would be a
// second spelling of a version, and "1.0.0+b" one that differs from 1.0.0
// only by what precedence ignores. Its refusals are 400 Refusals.
func CheckPublishVersion(s string) error {
	v, build, err := semver.Strict(s)
	switch {
	case errors.Is(err, semver.ErrTooLong):
		return badRequest("the version is longer than %d bytes", semver.MaxLength)
	case errors.Is(err, semver.ErrTooBig):
		return badRequest("version %.80q has a number larger than %d", s, semver.MaxSafeInteger)
	case err != nil:
		if c, ok := semver.Clean(s); ok {
			return badRequest("version %.80q is not a canonical semver version (it would be %s)", s, c)
		}
		return badRequest("version %.80q is not a valid semver version", s)
	case build:
		return badRequest("version %.80q has build metadata: versions with build metadata are not accepted (npm strips it)", s)
	case v.String() != s:
		return badRequest("version %.80q is not a canonical semver version (it would be %s)", s, v)
	}
	return nil
}
