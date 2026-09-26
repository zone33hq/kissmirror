package apk

import "strings"

// packageName is the package a package file belongs to (apk spec §6): the
// P of the entry that lists it in a table held for its directory, whichever
// repo and upstream served that index, or, for a file no held table lists,
// its name cut before -<version>-r<n>.apk. An apk version has no "-", so
// the cut is at the last "-" before the release: py3-km-tools-2.0_rc1-r3.apk
// is py3-km-tools. A name that does not end in -r<n>.apk gives "".
//
// A table is only peeked at: naming a key must not keep an index's table
// in memory.
func (f *Format) packageName(l location) string {
	for _, sum := range f.gens.inDir(l.dir) {
		if t, ok := f.lookups.peek(sum); ok {
			if e, ok := t[l.name]; ok {
				return e.name
			}
		}
	}
	return cutName(l.name)
}

// cutName is the name of a package file cut before -<version>-r<n>.apk.
func cutName(file string) string {
	base, ok := strings.CutSuffix(file, ".apk")
	if !ok {
		return ""
	}
	i := strings.LastIndex(base, "-r")
	if i < 0 || i+2 == len(base) || strings.Trim(base[i+2:], "0123456789") != "" {
		return ""
	}
	base = base[:i]
	j := strings.LastIndexByte(base, '-')
	if j <= 0 || j+1 == len(base) {
		return ""
	}
	return base[:j]
}
