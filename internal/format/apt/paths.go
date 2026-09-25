package apt

import (
	"net/url"
	"slices"
	"strings"
)

// class is what the format does with a path (apt spec §4.1). The class
// decides the handling, not the upstream: every layout of the presets maps
// one to one onto its upstream's, and is sorted by the same rules.
type class int

const (
	// classListing is a directory: a path that ends in "/", or one of the
	// directories classify names, a repo root among them. Proxied, never
	// cached.
	classListing class = iota
	// classRelease is <root>dists/<suite>/InRelease, Release or
	// Release.gpg: a revalidated object (§4.2).
	classRelease
	// classIndex is any other path under <root>dists/<suite>/ outside its
	// pool/: an immutable file named by the hash its InRelease gives (§4.3).
	classIndex
	// classPackage is a binary or source package file: an immutable file
	// verified through a held index (§4.4).
	classPackage
	// classOther is everything else whose name has an extension, a signing
	// key or a README.txt: a revalidated object, as raw (§4.5).
	classOther
)

func (c class) String() string {
	switch c {
	case classListing:
		return "listing"
	case classRelease:
		return "release"
	case classIndex:
		return "index"
	case classPackage:
		return "package"
	}
	return "other"
}

// The three release files of a suite (§4.2).
const (
	inRelease  = "InRelease"
	release    = "Release"
	releaseGPG = "Release.gpg"
)

// location is a path of the repo split the way the classes need it. Every
// field is a decoded path: the upstream URL is built from them, never from
// the request's spelling (spec §4, raw's rule).
type location struct {
	path  string // the whole path below the repo prefix, without the leading "/"
	class class
	// root is everything before the first "dists" segment: "" or a path that
	// ends in "/". suite is the one segment after "dists", and rel what
	// follows "dists/<suite>/". All three are empty when the path has no
	// "dists/<suite>/<rel>" part.
	root, suite, rel string
}

// classify sorts a path into its class, in the order of §4.1: listing,
// release, index, package, other.
//
// A listing is not only a path that ends in "/": the directories of an
// archive asked without it — <root>dists, <root>dists/<suite>, pool and
// anything under a pool segment that is not a package file — are too, and so
// is any other path whose last segment has no ".": a repo root such as
// microsoft's debian/12/prod, a PPA's <owner>/<ppa>/ubuntu or docker-ce's
// debian. The upstream answers them with a redirect and an HTML page, which
// stored would sit at a key that is the parent of every key below it, and
// the store could then hold none of them. The rule costs the files named
// without an extension outside dists/: a README, and docker-ce's key
// (<distro>/gpg), are proxied and not kept; the keys of the other presets
// (.asc, .gpg, .key) are kept.
//
// Under dists/<suite>/, a package file is one under the suite's own pool/:
// that is Docker's layout, which keeps its packages there. Any other file of
// the suite is an index file, whatever its name: the AppStream icons
// (main/dep11/icons-48x48.tar.gz) and the installer's images
// (main/installer-amd64/.../netboot.tar.gz) are listed in the release file
// like the Packages indexes, and verified the same way. A package name there
// that the release file does not list (a flat repository keeping its .deb
// files beside its indexes) is handed to the package path by serveIndex.
func classify(p string) location {
	l := location{path: p}
	if p == "" || strings.HasSuffix(p, "/") {
		l.class = classListing
		return l
	}
	segs := strings.Split(p, "/")
	name := segs[len(segs)-1]
	// The first "dists" segment decides.
	if i := slices.Index(segs, "dists"); i >= 0 {
		if i+2 >= len(segs) {
			// <root>dists or <root>dists/<suite>: a directory.
			l.class = classListing
			return l
		}
		l.root = strings.Join(segs[:i], "/")
		if l.root != "" {
			l.root += "/"
		}
		l.suite = segs[i+1]
		l.rel = strings.Join(segs[i+2:], "/")
		switch {
		case l.rel == inRelease || l.rel == release || l.rel == releaseGPG:
			l.class = classRelease
		case l.rel == "pool" || strings.HasPrefix(l.rel, "pool/"):
			l.class = classListing
			if isPackageFile(name) {
				l.class = classPackage
			}
		default:
			l.class = classIndex
		}
		return l
	}
	switch {
	case isPackageFile(name):
		l.class = classPackage
	case slices.Contains(segs, "pool") || !strings.Contains(name, "."):
		l.class = classListing
	default:
		l.class = classOther
	}
	return l
}

// isPackageFile reports whether a file name is a binary or source package
// file (§4.1): .deb, .udeb, .ddeb, .dsc, .diff.gz, or a name that contains
// ".tar." (orig and debian tarballs, whatever their compression).
func isPackageFile(name string) bool {
	for _, ext := range []string{".deb", ".udeb", ".ddeb", ".dsc", ".diff.gz"} {
		if strings.HasSuffix(name, ext) {
			return true
		}
	}
	return strings.Contains(name, ".tar.")
}

// isBinaryPackage reports whether a package file is a binary package, which
// a Packages index lists; the others are source files, which Sources lists.
func isBinaryPackage(name string) bool {
	return strings.HasSuffix(name, ".deb") || strings.HasSuffix(name, ".udeb") || strings.HasSuffix(name, ".ddeb")
}

// packageArch is the architecture a binary package's file name ends with:
// "amd64" for hello_2.10-3_amd64.deb, "all" for an architecture-independent
// one, "" when the name does not follow the <name>_<version>_<arch> rule.
func packageArch(name string) string {
	i := strings.LastIndexByte(name, '.')
	j := strings.LastIndexByte(name, '_')
	if i < 0 || j < 0 || j > i {
		return ""
	}
	return name[j+1 : i]
}

// byHash splits a path relative to dists/<suite>/ of the form
// <dir>/by-hash/<algo>/<hex>. dir is "" for a by-hash directory at the top
// of the suite.
func byHash(rel string) (dir, algo, hex string, ok bool) {
	segs := strings.Split(rel, "/")
	n := len(segs)
	if n < 3 || segs[n-3] != "by-hash" {
		return "", "", "", false
	}
	return strings.Join(segs[:n-3], "/"), segs[n-2], segs[n-1], true
}

// indexKey is the store key of an index file (§4.1, brief §C): the by-hash
// name of its sha256 in the directory the file is listed in, so that a plain
// path and its by-hash name are one stored object.
func indexKey(root, suite, dir, hex string) string {
	k := root + "dists/" + suite + "/"
	if dir != "" {
		k += dir + "/"
	}
	return k + "by-hash/SHA256/" + hex
}

// dirOf is the directory of a path relative to dists/<suite>/, "" at the
// top of the suite.
func dirOf(rel string) string {
	if i := strings.LastIndexByte(rel, '/'); i >= 0 {
		return rel[:i]
	}
	return ""
}

// lastSegment is the file name of a path.
func lastSegment(p string) string {
	if i := strings.LastIndexByte(p, '/'); i >= 0 {
		return p[i+1:]
	}
	return p
}

// escapePath is the escaped form of a decoded path: "/" stays a separator,
// and a space, a '#' or a '?' in a name is escaped, so that the upstream is
// asked for the one object the key names (raw's rule, spec §4).
func escapePath(p string) string { return (&url.URL{Path: p}).EscapedPath() }

// isSHA256Hex reports whether s is a sha256 in lowercase hex, which is how
// every archive writes it and how the store keys by-hash names.
func isSHA256Hex(s string) bool { return len(s) == 64 && isLowerHex(s) }

// isSHA512Hex is isSHA256Hex for a sha512.
func isSHA512Hex(s string) bool { return len(s) == 128 && isLowerHex(s) }

func isLowerHex(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// engineHash is the sha256 as the engine's Resolve takes it: "<algo>:<hex>",
// the algorithm named, the hex in lower case (npm spec §4.4). It is the one
// place that says so (brief §C).
func engineHash(hex string) string { return "sha256:" + hex }

// Content types, used when the upstream sends none (brief §C).
const (
	textPlainUTF8 = "text/plain; charset=utf-8"
	debPackage    = "application/vnd.debian.binary-package"
	octetStream   = "application/octet-stream"
)

// contentType is what an object of a class is labelled with when the
// upstream says nothing (deb.debian.org sends no Content-Type on by-hash
// names), from its file name. A by-hash name says nothing of what it holds:
// it is application/octet-stream here, and serveIndex labels it from the
// path the release file gives its hash, when a table held gives one. The
// label is stored with the object, so it is also what the plain path served
// from the same object goes out with.
func contentType(l location) string {
	name := lastSegment(l.path)
	switch l.class {
	case classRelease:
		if name == releaseGPG {
			return "application/pgp-signature"
		}
		return textPlainUTF8
	case classIndex:
		if _, _, _, ok := byHash(l.rel); ok {
			return octetStream
		}
		return compressionType(name)
	case classPackage:
		if isBinaryPackage(name) {
			return debPackage
		}
	}
	return octetStream
}

// compressionType is the content type of an index file by its extension.
func compressionType(name string) string {
	switch {
	case strings.HasSuffix(name, ".xz"):
		return "application/x-xz"
	case strings.HasSuffix(name, ".gz"):
		return "application/gzip"
	case strings.HasSuffix(name, ".bz2"):
		return "application/x-bzip2"
	case strings.HasSuffix(name, ".zst"):
		return "application/zstd"
	case strings.HasSuffix(name, ".lzma"):
		return "application/x-lzma"
	}
	return "text/plain"
}
