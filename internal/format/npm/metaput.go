package npm

import (
	"encoding/json"
	"maps"
	"slices"
	"unicode"
	"unicode/utf8"
)

// MaxDeprecation is the longest deprecation message, in bytes (Plan R
// ruling R10): the record's state_reason holds it, whose bound it is.
const MaxDeprecation = 1024

// MetaPut is a metadata PUT's body (Plan R rulings R10, R11): the
// packument a client read, sent back with its changes. npm deprecate and
// undeprecate send it to PUT /<name> with some versions' deprecated
// changed; npm and pnpm unpublish send it to PUT /<name>/-rev/<rev>
// without the version they remove (survey §3.4, §3.5). Only what those
// change is read: the version keys, their deprecated values and _rev.
type MetaPut struct {
	// Rev is the body's _rev; "" when it has none (pnpm sends none). The
	// server checks the _rev of the URL, never this one (ruling R8).
	Rev string
	// Versions are the versions the body lists, in its order.
	Versions []string
	// Deprecated holds the deprecated value of each version whose object
	// has one that is a string: "" clears a deprecation (npm
	// undeprecate). A version without one, or with null, leaves its
	// deprecation as it is: a client that echoes a packument need not
	// echo what it does not change.
	Deprecated map[string]string
}

// ParseMetaPut reads a metadata PUT's document (ReadPut's Doc) for the
// package name. The document must be a JSON object of at most MaxMetaPut
// bytes, nested at most 64 deep, whose name and _id, when present, are the
// package's, with a versions object of at most maxPackageVersions
// versions, each an object with at most one deprecated member, a string of
// at most MaxDeprecation bytes of printable text, or null. A member named
// twice in the document, its versions, or a version's deprecated, is
// refused. Its refusals are Refusals: 413 for the size, else 400.
func ParseMetaPut(doc []byte, name string) (*MetaPut, error) {
	if len(doc) > MaxMetaPut {
		return nil, tooLarge("the body is larger than %d bytes", MaxMetaPut)
	}
	if !json.Valid(doc) || nestsDeeper(doc, maxJSONDepth) {
		return nil, badRequest("the body is not a JSON document nested at most %d deep", maxJSONDepth)
	}
	i := skipSpace(doc, 0)
	if doc[i] != '{' {
		return nil, badRequest("the body is not a JSON object")
	}
	top, err := uniqueMembers(doc, i, "the body")
	if err != nil {
		return nil, err
	}
	for _, k := range []string{"name", "_id"} {
		if m, ok := top[k]; ok {
			if s, _ := stringText(raw(doc, m)); s != name {
				return nil, badRequest("the body's %s %.220q is not the package of the URL, %s", k, raw(doc, m), name)
			}
		}
	}
	put := &MetaPut{Deprecated: make(map[string]string)}
	if m, ok := top["_rev"]; ok && string(raw(doc, m)) != "null" {
		var isString bool
		if put.Rev, isString = stringText(raw(doc, m)); !isString {
			return nil, badRequest("the body's _rev is not a string")
		}
	}
	versions, ok := top["versions"]
	if !ok || doc[versions.start] != '{' {
		return nil, badRequest("the body has no versions object")
	}
	seen := make(map[string]bool)
	eachMember(doc, versions.start, func(v member) {
		if err != nil {
			return
		}
		version := keyText(v.key)
		switch {
		case seen[version]:
			err = badRequest("the body lists version %.80q twice", version)
			return
		case len(seen) == maxPackageVersions:
			err = badRequest("the body lists more than %d versions", maxPackageVersions)
			return
		case doc[v.start] != '{':
			err = badRequest("version %.80q of the body is not an object", version)
			return
		}
		seen[version] = true
		put.Versions = append(put.Versions, version)
		var dep []byte
		eachMember(doc, v.start, func(m member) {
			if err != nil || !keyIs(m.key, "deprecated") {
				return
			}
			if dep != nil {
				err = badRequest("version %.80q has two deprecated members", version)
				return
			}
			dep = doc[m.start:m.end]
		})
		if err != nil || dep == nil || string(dep) == "null" {
			return
		}
		msg, isString := stringText(dep)
		switch {
		case !isString:
			err = badRequest("version %.80q's deprecated is not a string", version)
		case len(msg) > MaxDeprecation:
			err = badRequest("version %.80q's deprecation message is longer than %d bytes", version, MaxDeprecation)
		case !printable(msg):
			err = badRequest("version %.80q's deprecation message is not printable text", version)
		default:
			put.Deprecated[version] = msg
		}
	})
	if err != nil {
		return nil, err
	}
	return put, nil
}

// printable reports whether s is valid UTF-8 without a control character
// or an invalid one replaced.
func printable(s string) bool {
	if !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) || r == utf8.RuneError {
			return false
		}
	}
	return true
}

// MetaChange is what a metadata PUT changes, against the package as it is.
type MetaChange struct {
	// Removed is the version an unpublish removes: at most one, and only
	// for a PUT with a _rev in its URL (ruling R11).
	Removed []string
	// Deprecate maps each version whose deprecation changes to its new
	// message, "" to clear it (ruling R10).
	Deprecate map[string]string
}

// Diff compares the PUT with the package's live versions, current, each
// mapped to its deprecation message ("" when not deprecated). unpublish
// says the URL carries a _rev (PUT /<name>/-rev/<rev>): only then may the
// body leave a version out, which removes it; without one, a version left
// out is left as it is (ruling R10: only deprecated values change). Its
// refusals are 400 Refusals: a version the package does not have, more
// than one version removed, or a removal with deprecations changed.
func (p *MetaPut) Diff(current map[string]string, unpublish bool) (*MetaChange, error) {
	c := &MetaChange{Deprecate: make(map[string]string)}
	listed := make(map[string]bool, len(p.Versions))
	for _, v := range p.Versions {
		was, ok := current[v]
		if !ok {
			return nil, badRequest("version %.80q is not a version of the package", v)
		}
		listed[v] = true
		if msg, set := p.Deprecated[v]; set && msg != was {
			c.Deprecate[v] = msg
		}
	}
	if !unpublish {
		return c, nil
	}
	for _, v := range slices.Sorted(maps.Keys(current)) {
		if !listed[v] {
			c.Removed = append(c.Removed, v)
		}
	}
	switch {
	case len(c.Removed) > 1:
		return nil, badRequest("an unpublish removes one version at a time: this one would remove %d", len(c.Removed))
	case len(c.Removed) == 1 && len(c.Deprecate) > 0:
		return nil, badRequest("an unpublish cannot change deprecations too")
	}
	return c, nil
}
