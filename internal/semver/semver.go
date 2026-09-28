// Package semver reads versions and ranges as npm reads them (Plan R rulings
// R3, R9, R25): node-semver 7.7, the one npm 11 bundles, whose regular
// expressions are ported here as they are written in its internal/re.js. Go's
// regexp picks the submatches a backtracking engine would, so a version reads
// here as npm reads it, and in linear time whatever the input. It is a leaf,
// the one SemVer of the tree: the npm format checks what a client sends with
// it, and gives the hosted package its Latest (hosted.SetLatestOf), which
// keeps no version order of its own.
package semver

import (
	"cmp"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// MaxLength is the longest version node-semver reads (MAX_LENGTH), in bytes;
// a record's version is bounded the same (store's 256 bytes).
const MaxLength = 256

// MaxSafeInteger is JavaScript's Number.MAX_SAFE_INTEGER: node-semver refuses
// a major, minor or patch above it, and reads a numeric prerelease identifier
// below it as a number.
const MaxSafeInteger = 1<<53 - 1

// The errors of Strict and Parse.
var (
	// ErrTooLong is a version longer than MaxLength.
	ErrTooLong = errors.New("semver: the version is too long")
	// ErrInvalid is text that is no version.
	ErrInvalid = errors.New("semver: not a version")
	// ErrTooBig is a version with a number above MaxSafeInteger.
	ErrTooBig = errors.New("semver: a number of the version is too large")
)

// The pieces of node-semver's grammar (internal/re.js).
const (
	reNumeric    = `0|[1-9]\d*`
	reNumLoose   = `\d+`
	reNonNumeric = `\d*[a-zA-Z-][a-zA-Z0-9-]*`
	rePreID      = `(?:` + reNonNumeric + `|` + reNumeric + `)`
	rePreIDLoose = `(?:` + reNonNumeric + `|` + reNumLoose + `)`
	rePre        = `(?:-(` + rePreID + `(?:\.` + rePreID + `)*))`
	rePreLoose   = `(?:-?(` + rePreIDLoose + `(?:\.` + rePreIDLoose + `)*))`
	reBuild      = `(?:\+([a-zA-Z0-9-]+(?:\.[a-zA-Z0-9-]+)*))`
	reMain       = `(` + reNumeric + `)\.(` + reNumeric + `)\.(` + reNumeric + `)`
	reMainLoose  = `(` + reNumLoose + `)\.(` + reNumLoose + `)\.(` + reNumLoose + `)`
	reFullPlain  = `v?` + reMain + rePre + `?` + reBuild + `?`
	reXRangeID   = reNumeric + `|x|X|\*`
	reXPlain     = `[v=\s]*(` + reXRangeID + `)(?:\.(` + reXRangeID + `)(?:\.(` + reXRangeID + `)(?:` + rePre + `)?` + reBuild + `?)?)?`
)

var (
	// fullRE is FULL, the strict version.
	fullRE = regexp.MustCompile(`^` + reFullPlain + `$`)
	// looseRE is LOOSE, what a loose parse accepts.
	looseRE = regexp.MustCompile(`^[v=\s]*` + reMainLoose + rePreLoose + `?` + reBuild + `?$`)
	// comparatorRE is COMPARATOR without its operators, which a tag name
	// cannot hold (IsRange).
	comparatorRE = regexp.MustCompile(`^(` + reFullPlain + `)$|^$`)
	// tildeRE and xrangeRE are TILDE and XRANGE, likewise.
	tildeRE  = regexp.MustCompile(`^~>?` + reXPlain + `$`)
	xrangeRE = regexp.MustCompile(`^` + reXPlain + `$`)
)

// Version is a version as node-semver reads it: build metadata is not part
// of it (SemVer 2.0 §10: precedence ignores it, and npm strips it).
type Version struct {
	Major, Minor, Patch uint64
	// Pre are the prerelease identifiers, as String writes them.
	Pre []string
}

// String is the version in the form node-semver writes it (SemVer.format):
// what the public registry lists.
func (v Version) String() string {
	s := strconv.FormatUint(v.Major, 10) + "." + strconv.FormatUint(v.Minor, 10) + "." + strconv.FormatUint(v.Patch, 10)
	if len(v.Pre) > 0 {
		s += "-" + strings.Join(v.Pre, ".")
	}
	return s
}

// Prerelease reports whether the version has prerelease identifiers.
func (v Version) Prerelease() bool { return len(v.Pre) > 0 }

// of builds a Version from the submatches of fullRE or looseRE: the numbers
// bounded as node-semver bounds them, a numeric prerelease identifier below
// MaxSafeInteger written as the number it is (a loose "01" becomes "1"), and
// the build metadata left out. ok is false for a number node-semver refuses.
func of(m []string) (Version, bool) {
	var v Version
	for i, to := range []*uint64{&v.Major, &v.Minor, &v.Patch} {
		n, err := strconv.ParseUint(m[i+1], 10, 64)
		if err != nil || n > MaxSafeInteger {
			return Version{}, false
		}
		*to = n
	}
	if m[4] != "" {
		v.Pre = strings.Split(m[4], ".")
		for i, id := range v.Pre {
			if allDigits(id) {
				if n, err := strconv.ParseUint(id, 10, 64); err == nil && n < MaxSafeInteger {
					v.Pre[i] = strconv.FormatUint(n, 10)
				}
			}
		}
	}
	return v, true
}

// Strict reads s as node-semver's FULL, with nothing around it: the version,
// and whether s carried build metadata, which the version leaves out. Its
// errors are ErrTooLong, ErrInvalid and ErrTooBig.
func Strict(s string) (v Version, build bool, err error) {
	if len(s) > MaxLength {
		return Version{}, false, fmt.Errorf("%w: longer than %d bytes", ErrTooLong, MaxLength)
	}
	m := fullRE.FindStringSubmatch(s)
	if m == nil {
		return Version{}, false, fmt.Errorf("%w: %.80q", ErrInvalid, s)
	}
	v, ok := of(m)
	if !ok {
		return Version{}, false, fmt.Errorf("%w: %.80q has a number larger than %d", ErrTooBig, s, MaxSafeInteger)
	}
	return v, m[5] != "", nil
}

// Parse reads a version as node-semver's strict parse does (new SemVer(s)):
// surrounding space and one leading "v" are allowed, build metadata is read
// and dropped.
func Parse(s string) (Version, error) {
	if len(s) > MaxLength {
		return Version{}, fmt.Errorf("%w: longer than %d bytes", ErrTooLong, MaxLength)
	}
	v, _, err := Strict(strings.TrimSpace(s))
	return v, err
}

// Clean is node-semver's clean(s, {loose: true}): the version a tarball's
// package.json names, as npm reads it when it packs (Plan R ruling R3,
// survey §3.6): surrounding space, leading "v" and "=" and the build metadata
// go, a loose number loses its leading zeros. npm writes the cleaned version
// into the publish body and leaves package.json as it was, so "v3.0.1",
// " 3.0.4 " and "3.0.0+b1" in a tarball are 3.0.1, 3.0.4 and 3.0.0. ok is
// false for what does not read as a version.
func Clean(s string) (string, bool) {
	if s = strings.TrimLeft(strings.TrimSpace(s), "=v"); len(s) > MaxLength {
		return "", false
	}
	m := looseRE.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return "", false
	}
	v, ok := of(m)
	if !ok {
		return "", false
	}
	return v.String(), true
}

// Fold is the key under which two versions of a package are one (Plan R
// ruling R3): ASCII case folded, so that 1.0.0-RC.1 and 1.0.0-rc.1, two
// versions to SemVer, are refused as one, since their tarball keys would be
// one file on a case-insensitive filesystem.
func Fold(v string) string { return strings.ToLower(v) }

// Compare is SemVer precedence (SemVer 2.0 §11), as node-semver's compare:
// major, minor and patch numerically, then a version with a prerelease below
// the one without, then identifier by identifier, numeric ones numerically
// and below alphanumeric ones, alphanumeric ones in ASCII order, and a
// shorter list below a longer one it begins. A numeric identifier of more
// than 15 digits compares exactly here, where node-semver would compare the
// floats JavaScript reads.
func Compare(a, b Version) int {
	if c := cmp.Compare(a.Major, b.Major); c != 0 {
		return c
	}
	if c := cmp.Compare(a.Minor, b.Minor); c != 0 {
		return c
	}
	if c := cmp.Compare(a.Patch, b.Patch); c != 0 {
		return c
	}
	switch {
	case len(a.Pre) == 0 && len(b.Pre) == 0:
		return 0
	case len(a.Pre) == 0:
		return 1
	case len(b.Pre) == 0:
		return -1
	}
	for i := 0; i < len(a.Pre) && i < len(b.Pre); i++ {
		if c := compareIdentifiers(a.Pre[i], b.Pre[i]); c != 0 {
			return c
		}
	}
	return cmp.Compare(len(a.Pre), len(b.Pre))
}

// compareIdentifiers compares two prerelease identifiers.
func compareIdentifiers(a, b string) int {
	an, bn := allDigits(a), allDigits(b)
	switch {
	case an && bn:
		a, b = strings.TrimLeft(a, "0"), strings.TrimLeft(b, "0")
		if c := cmp.Compare(len(a), len(b)); c != 0 {
			return c
		}
		return strings.Compare(a, b)
	case an:
		return -1
	case bn:
		return 1
	}
	return strings.Compare(a, b)
}

// allDigits reports whether s is one or more ASCII digits.
func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// Latest is the version "latest" falls back to (Plan R ruling R9): the
// highest of the versions that is not a prerelease, else the highest, else
// "" when there is none. A version that does not parse is skipped.
func Latest(versions []string) string {
	var best, bestPre Version
	var found, foundPre string
	for _, s := range versions {
		v, err := Parse(s)
		if err != nil {
			continue
		}
		if v.Prerelease() {
			if foundPre == "" || Compare(v, bestPre) > 0 {
				bestPre, foundPre = v, s
			}
		} else if found == "" || Compare(v, best) > 0 {
			best, found = v, s
		}
	}
	if found != "" {
		return found
	}
	return foundPre
}

// IsRange reports whether node-semver's validRange(tag) would find a range
// in a tag made of the characters encodeURIComponent leaves as they are
// (semver 7.7, classes/range.js), the only ones a dist-tag may hold (Plan R
// ruling R9). Such a tag has no space, "|", "<", ">", "=", "^" or "+", so it
// is one comparator, which node-semver reads in this order:
//
//   - "~" and an x-range (TILDE) is a range;
//   - an x-range (XRANGE) with an x, an X or a "*" in it is a range; one
//     without is a version, which is a range when it has at most one leading
//     "v" (COMPARATOR's FULLPLAIN);
//   - anything else loses its first "*" (replaceStars) and is a range when
//     what is left is empty or a version.
//
// Where node-semver would then refuse a number too large for JavaScript,
// this still says range: it calls a few tags ranges that npm would allow
// (such as "~99999999999999999999"), never the reverse.
func IsRange(tag string) bool {
	if tildeRE.MatchString(tag) {
		return true
	}
	if m := xrangeRE.FindStringSubmatch(tag); m != nil {
		if isX(m[1]) || isX(m[2]) || isX(m[3]) {
			return true
		}
		return !strings.HasPrefix(tag, "vv")
	}
	if i := strings.IndexByte(tag, '*'); i >= 0 {
		tag = tag[:i] + tag[i+1:]
	}
	return comparatorRE.MatchString(tag)
}

// isX is node-semver's isX: a missing identifier, an x, an X or a "*".
func isX(id string) bool { return id == "" || id == "x" || id == "X" || id == "*" }
