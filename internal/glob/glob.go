// Package glob implements the one pattern syntax of KissMirror: '*' matches
// any run of characters, '/' included, and every other character is literal.
package glob

import "strings"

// Match reports whether s matches pattern.
func Match(pattern, s string) bool {
	parts := strings.Split(pattern, "*")
	if len(parts) == 1 {
		return pattern == s
	}
	first, last := parts[0], parts[len(parts)-1]
	if !strings.HasPrefix(s, first) {
		return false
	}
	s = s[len(first):]
	// Taking the leftmost occurrence of each middle part leaves the longest
	// possible remainder for the parts that follow, so it never misses a match.
	for _, part := range parts[1 : len(parts)-1] {
		i := strings.Index(s, part)
		if i < 0 {
			return false
		}
		s = s[i+len(part):]
	}
	return strings.HasSuffix(s, last)
}

// MatchAny reports whether s matches at least one pattern.
func MatchAny(patterns []string, s string) bool {
	for _, p := range patterns {
		if Match(p, s) {
			return true
		}
	}
	return false
}
