package npm

import (
	"strings"
	"unicode"
)

// maxName is npm's limit on a package name (validate-npm-package-name).
const maxName = 214

// validName applies npm's rules for the names a registry holds (npm spec
// §4.1): at most 214 characters, the characters encodeURIComponent leaves as
// they are, no leading "." or "_", and one "/" only between a leading
// "@scope" and the name. It is the rule for packages that exist, not the
// stricter one for new packages: names with capitals or with ~'!()* were
// published before npm refused them, and a lockfile still names them
// (JSONStream is a dependency of many trees), so they are served.
//
// Two names npm refuses are refused too, "node_modules" and "favicon.ico",
// and so is "-", which is the registry's own namespace in a path (/-/ping).
// A part that starts with "." is refused inside a scope as well: npm's rule
// does not say so, and a part named ".." would be a store key's parent.
func validName(name string) bool {
	if name == "" || len(name) > maxName {
		return false
	}
	if rest, scoped := strings.CutPrefix(name, "@"); scoped {
		scope, pkg, ok := strings.Cut(rest, "/")
		return ok && validPart(scope) && validPart(pkg) && pkg != "-"
	}
	switch strings.ToLower(name) {
	case "node_modules", "favicon.ico", "-":
		return false
	}
	return validPart(name) && name[0] != '_'
}

// validPart is one side of a scoped name, or an unscoped name.
func validPart(s string) bool {
	if s == "" || s[0] == '.' {
		return false
	}
	for i := 0; i < len(s); i++ {
		if !urlSafe(s[i]) {
			return false
		}
	}
	return true
}

// urlSafe is what encodeURIComponent leaves alone, the test npm applies.
func urlSafe(c byte) bool {
	switch {
	case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9':
		return true
	}
	return strings.IndexByte("-_.!~*'()", c) >= 0
}

// splitName reads a package name from the segments of a decoded path: one
// segment, or two when the first is a scope. All three spellings of a scoped
// name (@scope/name, @scope%2Fname, @scope%2fname) arrive here as two
// segments, because the path is decoded before it is split (§4.1). ok is
// false only when there is no segment to read; whether the name is valid is
// validName's question.
func splitName(segs []string) (name string, rest []string, ok bool) {
	if len(segs) == 0 || segs[0] == "" {
		return "", nil, false
	}
	if strings.HasPrefix(segs[0], "@") && len(segs) > 1 {
		return segs[0] + "/" + segs[1], segs[2:], true
	}
	return segs[0], segs[1:], true
}

// escapedName is the name as npm itself asks a registry for it: the slash
// of a scoped name encoded, in lower case. Every registry answers that
// form; not every repository manager routes a slash in the middle of a name.
func escapedName(name string) string { return strings.Replace(name, "/", "%2f", 1) }

// unscoped is a name without its scope: what a tarball's file name starts
// with.
func unscoped(name string) string {
	if i := strings.IndexByte(name, '/'); i >= 0 {
		return name[i+1:]
	}
	return name
}

// maxFile is the longest file name a store segment holds.
const maxFile = 255

// validFile reports whether a tarball's <file> is a plain file name (npm
// spec §4.3): no slash, no "..", no leading dot, no control character, and
// ending in ".tgz" after at least one character. What it refuses answers
// 400 before anything is looked up.
func validFile(file string) bool {
	stem, ok := strings.CutSuffix(file, ".tgz")
	if !ok || stem == "" || len(file) > maxFile || file[0] == '.' {
		return false
	}
	for _, r := range file {
		if r == '/' || r == '\\' || unicode.IsControl(r) || r == unicode.ReplacementChar {
			return false
		}
	}
	return true
}
