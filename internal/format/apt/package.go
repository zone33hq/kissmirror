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
//
// A flat repository's package file under dists/<suite>/ outside pool/ is
// index-class (§4.1) and served by the package path (§4.3): it is named by
// the file-name rule too, so that it is listed, purged and searched with its
// package, and a deny entry that blocks the package under pool/ blocks it
// there. Such a name is a package name with a "_" (name_version...), not a
// by-hash name: the index files stored under dists/ are by-hash keys, and
// the .tar. files a release file lists (dep11 icons, installer images) have
// no "_".
func packageName(key string) string {
	l := classify(key)
	segs := strings.Split(key, "/")
	name := segs[len(segs)-1]
	switch l.class {
	case classPackage:
	case classIndex:
		if _, _, _, ok := byHash(l.rel); ok || !isPackageFile(name) || !strings.Contains(name, "_") {
			return ""
		}
		before, _, _ := strings.Cut(name, "_")
		return before
	default:
		return ""
	}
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
