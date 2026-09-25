package apt

import "strings"

// packageName is the package a key belongs to, for the index (apt spec §7):
//
//   - a package file under <root>pool/<component>/<prefix>/<source>/ belongs
//     to <source>, the source package, so that a purge or a search of nginx
//     acts on every binary and source file of it. The source is the
//     directory the file is in: Debian's security archive has one segment
//     more (pool/updates/main/o/openssl/), and the directory is the same
//     either way;
//   - any other package file (Docker's dists/<suite>/pool/<component>/<arch>/,
//     a flat repository) belongs to the part of its file name before the
//     first "_";
//   - release, index and other keys belong to no package: they are not
//     packages, and a listing of packages does not show them.
func packageName(key string) string {
	l := classify(key)
	if l.class != classPackage {
		return ""
	}
	segs := strings.Split(key, "/")
	name := segs[len(segs)-1]
	for i, s := range segs {
		if s != "pool" {
			continue
		}
		// pool/<component>/<prefix>/<source>/<file>: four segments at least
		// after "pool", and the file's directory is the source.
		if len(segs)-i-1 >= 4 && (i < 2 || segs[i-2] != "dists") {
			return segs[len(segs)-2]
		}
		break
	}
	before, _, _ := strings.Cut(name, "_")
	return before
}
