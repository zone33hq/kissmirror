package pypi

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// MaxVersion is the longest version string NormalizeVersion reads, in bytes.
// Real versions are a few dozen bytes at most (a date stamp and a local
// label); a client-sent string past this is refused before it is parsed
// (hosted spec §8.2).
const MaxVersion = 128

// ErrBadVersion is what every refusal of NormalizeVersion wraps.
var ErrBadVersion = errors.New("pypi: not a valid PEP 440 version")

// versionPattern is PEP 440's own regular expression (Appendix B, as the
// packaging library spells it), anchored, with the case folded by the caller
// and the surrounding white space trimmed by the caller.
//
// Go's regexp picks submatches leftmost-first, as Python's backtracking
// engine does, so an ambiguous string ("1.0-1": a pre-release separator or
// an implicit post-release?) is read the way pip reads it; and it runs in
// linear time, so no client string can make it backtrack.
var versionPattern = regexp.MustCompile(`^v?` +
	`(?:(?P<epoch>[0-9]+)!)?` +
	`(?P<release>[0-9]+(?:\.[0-9]+)*)` +
	`(?P<pre>[-_.]?(?P<pre_l>alpha|a|beta|b|preview|pre|c|rc)[-_.]?(?P<pre_n>[0-9]+)?)?` +
	`(?P<post>(?:-(?P<post_n1>[0-9]+))|(?:[-_.]?(?P<post_l>post|rev|r)[-_.]?(?P<post_n2>[0-9]+)?))?` +
	`(?P<dev>[-_.]?(?P<dev_l>dev)[-_.]?(?P<dev_n>[0-9]+)?)?` +
	`(?:\+(?P<local>[a-z0-9]+(?:[-_.][a-z0-9]+)*))?$`)

// The submatch indexes of versionPattern, looked up once.
var (
	vEpoch   = versionPattern.SubexpIndex("epoch")
	vRelease = versionPattern.SubexpIndex("release")
	vPre     = versionPattern.SubexpIndex("pre")
	vPreL    = versionPattern.SubexpIndex("pre_l")
	vPreN    = versionPattern.SubexpIndex("pre_n")
	vPost    = versionPattern.SubexpIndex("post")
	vPostN1  = versionPattern.SubexpIndex("post_n1")
	vPostN2  = versionPattern.SubexpIndex("post_n2")
	vDev     = versionPattern.SubexpIndex("dev")
	vDevN    = versionPattern.SubexpIndex("dev_n")
	vLocal   = versionPattern.SubexpIndex("local")
)

// NormalizeVersion validates a version under PEP 440 and returns its
// canonical form, the one PEP 440's "Normalization" section defines and
// packaging's str(Version(v)) prints: case folded, a leading "v" and the
// surrounding white space dropped, leading zeros of every number dropped,
// "alpha", "beta", "c", "pre" and "preview" spelt "a", "b", "rc", "rc" and
// "rc", "rev" and "r" spelt "post", an implicit number made 0, the implicit
// post-release "-N" spelt ".postN", separators made "" before a pre-release
// and "." before a post- or dev-release, and a local version's separators
// made ".". A version that is its own canonical form comes back unchanged
// (hosted spec §8.2, Plan Q ruling Q6).
//
// Only ASCII is accepted. PEP 440 versions are ASCII, and Python's case-
// insensitive match would otherwise let a Kelvin sign stand for a "k" in a
// local label, which this function has no business reproducing.
func NormalizeVersion(v string) (string, error) {
	if len(v) > MaxVersion {
		return "", fmt.Errorf("%w: longer than %d bytes", ErrBadVersion, MaxVersion)
	}
	for i := 0; i < len(v); i++ {
		if v[i] >= 0x80 {
			return "", fmt.Errorf("%w: %q is not ASCII", ErrBadVersion, v)
		}
	}
	s := strings.ToLower(strings.Trim(v, " \t\n\r\f\v"))
	m := versionPattern.FindStringSubmatchIndex(s)
	if m == nil {
		return "", fmt.Errorf("%w: %q", ErrBadVersion, v)
	}
	group := func(i int) (string, bool) {
		if m[2*i] < 0 {
			return "", false
		}
		return s[m[2*i]:m[2*i+1]], true
	}

	var b strings.Builder
	b.Grow(len(s) + 8)
	if e, ok := group(vEpoch); ok {
		if e = trimZeros(e); e != "0" {
			b.WriteString(e)
			b.WriteByte('!')
		}
	}
	rel, _ := group(vRelease)
	for i, part := range strings.Split(rel, ".") {
		if i > 0 {
			b.WriteByte('.')
		}
		b.WriteString(trimZeros(part))
	}
	if _, ok := group(vPre); ok {
		l, _ := group(vPreL)
		switch l {
		case "alpha":
			l = "a"
		case "beta":
			l = "b"
		case "c", "pre", "preview":
			l = "rc"
		}
		b.WriteString(l)
		b.WriteString(number(group(vPreN)))
	}
	if _, ok := group(vPost); ok {
		n, ok := group(vPostN1)
		if !ok {
			n, ok = group(vPostN2)
		}
		b.WriteString(".post")
		b.WriteString(number(n, ok))
	}
	if _, ok := group(vDev); ok {
		b.WriteString(".dev")
		b.WriteString(number(group(vDevN)))
	}
	if local, ok := group(vLocal); ok {
		b.WriteByte('+')
		for i, part := range strings.FieldsFunc(local, func(r rune) bool { return r == '-' || r == '_' || r == '.' }) {
			if i > 0 {
				b.WriteByte('.')
			}
			if isDigits(part) {
				part = trimZeros(part)
			}
			b.WriteString(part)
		}
	}
	// The canonical form can be longer than what was sent ("1r" is
	// "1.post0"): past MaxVersion it is refused, so that every version this
	// returns is read again as itself.
	if b.Len() > MaxVersion {
		return "", fmt.Errorf("%w: its canonical form is longer than %d bytes", ErrBadVersion, MaxVersion)
	}
	return b.String(), nil
}

// number is the canonical spelling of an optional number: 0 when absent.
func number(n string, ok bool) string {
	if !ok {
		return "0"
	}
	return trimZeros(n)
}

// trimZeros drops the leading zeros of a decimal number, keeping one digit.
// It works on the string, so a number of any length is normalised without
// overflowing an integer.
func trimZeros(n string) string {
	n = strings.TrimLeft(n, "0")
	if n == "" {
		return "0"
	}
	return n
}

// isDigits reports whether s is a non-empty run of ASCII digits.
func isDigits(s string) bool {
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
