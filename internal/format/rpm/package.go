package rpm

import "strings"

// packageName is the package a package file belongs to (rpm spec §6): the
// name of the entry that lists it in a primary table held for one of the
// roots above it, whichever repo and upstream served that root's
// repomd.xml, or, for a file no held table lists, its name cut at its
// version (cutName). Tables are only peeked at: naming a key must not keep
// an index's table in memory.
func (f *Format) packageName(p string) string {
	for _, root := range prefixes(p) {
		for _, sum := range f.gens.inRoot(root) {
			rt, ok := f.lookups.peek(repomdKey(sum))
			if !ok || rt.primary == nil {
				continue
			}
			pt, ok := f.lookups.peek(primaryKey(root, rt.primary.sum))
			if !ok {
				continue
			}
			if e, ok := pt.pkgs[p]; ok && e.name != "" {
				return e.name
			}
		}
	}
	return cutName(lastSegment(p))
}

// cutName is the name of a package file, <name>-<version>-<release>.<arch>.rpm,
// cut before its version: an RPM version and release hold no "-", so the
// cut is at the second "-" from the end, once the architecture (the last
// "." part, src for a source package) is taken off:
// python3-libs-3.9.18-1.el9.x86_64.rpm is python3-libs. A name that does
// not have the four parts gives "".
func cutName(file string) string {
	base, ok := strings.CutSuffix(file, ".rpm")
	if !ok {
		return ""
	}
	i := strings.LastIndexByte(base, '.')
	if i <= 0 || i+1 == len(base) {
		return ""
	}
	base = base[:i] // the architecture
	for range 2 {
		j := strings.LastIndexByte(base, '-')
		if j <= 0 || j+1 == len(base) {
			return ""
		}
		base = base[:j] // the release, then the version
	}
	return base
}

// prefixes are the roots a path may be below, longest first: every
// directory of the path with its trailing "/", then "" for the repo's own
// root.
func prefixes(p string) []string {
	var out []string
	for i := strings.LastIndexByte(p, '/'); i >= 0; i = strings.LastIndexByte(p[:i], '/') {
		out = append(out, p[:i+1])
	}
	return append(out, "")
}

// lastSegment is what follows the last "/" of a path.
func lastSegment(p string) string {
	if i := strings.LastIndexByte(p, '/'); i >= 0 {
		return p[i+1:]
	}
	return p
}
