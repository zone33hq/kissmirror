// Package pypi is the PyPI repository format of spec §8.2–8.4: the simple
// endpoints, the two page parsers, the model, the renderers, content
// negotiation, the file lookup and the integration guides.
//
// The package understands the minimum and passes the rest through (spec §2):
// a page from a JSON upstream is re-rendered from the document the upstream
// sent, with only the file URLs rewritten, so that a field a future PEP adds
// keeps working without a release of KissMirror.
package pypi

import "strings"

// Normalize is the PEP 503 normalisation of a project name: runs of '-', '_'
// and '.' become a single '-', and ASCII letters are lower-cased.
//
// Only ASCII is lower-cased. Project names are ASCII by PEP 508, and a
// Unicode fold would map some runes to several runes, which would make the
// function non-idempotent on names it has no business rewriting.
func Normalize(name string) string {
	var b strings.Builder
	b.Grow(len(name))
	dash := false
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c == '-' || c == '_' || c == '.' {
			if !dash {
				b.WriteByte('-')
				dash = true
			}
			continue
		}
		dash = false
		if 'A' <= c && c <= 'Z' {
			c += 'a' - 'A'
		}
		b.WriteByte(c)
	}
	return b.String()
}

// IsNormalized reports whether a name is already its own normal form. It is
// what decides between serving a page and answering the 301 of spec §8.2, so
// it does the work without allocating.
func IsNormalized(name string) bool {
	dash := false
	for i := 0; i < len(name); i++ {
		c := name[i]
		switch {
		case c == '_' || c == '.':
			return false
		case 'A' <= c && c <= 'Z':
			return false
		case c == '-':
			if dash {
				return false
			}
			dash = true
		default:
			dash = false
		}
	}
	return true
}
