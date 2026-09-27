package maven

import (
	"net/url"
	"strings"
)

// class is what the format does with a path (maven spec §4.1).
type class int

const (
	// classListing is a path that ends in "/", the repo root among them,
	// or whose last segment names a directory (dirName), or that fits
	// neither the layout nor a name the format knows below the root:
	// proxied, never stored.
	classListing class = iota
	// classMetadata is <dir>/maven-metadata.xml: a revalidated object
	// (§4.2).
	classMetadata
	// classMetadataSum is <dir>/maven-metadata.xml.<algo>, or
	// .meta/prefixes.txt.<algo>: computed by the mirror from the file it
	// holds, never fetched (§4.2).
	classMetadataSum
	// classChecksum is the .sha1, .md5, .sha256, .sha512 or .asc of an
	// artifact, or a checksum of its .asc: an immutable file stored as the
	// upstream wrote it (§4.3).
	classChecksum
	// classArtifact is any other file below a version directory, a
	// timestamped snapshot's included: an immutable file verified through
	// its checksum file (§4.3).
	classArtifact
	// classSnapshot is a plain snapshot file, <artifactId>-<v>-SNAPSHOT.<ext>,
	// and its checksum and signature files: they change with every deploy,
	// so they are revalidated as raw (§4.1).
	classSnapshot
	// classOther is a file at the root or under a directory whose name
	// starts with ".": archetype-catalog.xml, robots.txt, .index/…,
	// .meta/prefixes.txt (a revalidated object, as raw).
	classOther
)

func (c class) String() string {
	switch c {
	case classListing:
		return "listing"
	case classMetadata:
		return "metadata"
	case classMetadataSum:
		return "metadata checksum"
	case classChecksum:
		return "artifact checksum"
	case classArtifact:
		return "artifact"
	case classSnapshot:
		return "snapshot"
	}
	return "other"
}

// metadataName is the file name of a directory's metadata.
const metadataName = "maven-metadata.xml"

// prefixesPath is the file Maven 4 asks a repository for first, the
// prefixes of the paths it holds: an other-class file whose checksum files
// are computed like the metadata's (§4.2), since Central publishes none
// beside it and sends its digests in X-Checksum-* headers that the mirror
// does not forward. Only a repo with one upstream and no pin serves it
// (repoHandler.prefixesServed).
const prefixesPath = ".meta/prefixes.txt"

// snapshotSuffix ends the version directory of a snapshot.
const snapshotSuffix = "-SNAPSHOT"

// sumAlgos are the checksum files Maven and Gradle ask for beside a file
// (§3, §4.2), without the ".".
var sumAlgos = []string{"sha1", "md5", "sha256", "sha512"}

// location is a path of the repo split the way the classes need it. Every
// field is a decoded path: the upstream URL is built from them, never from
// the request's spelling (step-1 spec §8.5, raw's rule).
type location struct {
	path  string // the whole path below the repo prefix, without the leading "/"
	class class

	// For an artifact path (classArtifact, classChecksum, classSnapshot):
	// the groupId (dotted), the artifactId, the version directory and the
	// file name, and whether the file is a timestamped snapshot.
	group, artifact, version, file string
	timestamped                    bool

	// algo is the suffix of a checksum path without its ".": "sha1",
	// "md5", "sha256", "sha512", "asc", or "asc.sha1" and the like for a
	// checksum of a signature. For a metadata checksum it is one of
	// sumAlgos. "" for any other path.
	algo string
}

// classify sorts a path into its class, in the order of §4.1: listing,
// metadata, metadata checksum, then the layout (checksum, snapshot,
// artifact), then other.
//
// A listing is not only a path that ends in "/": a path whose last segment
// names a directory (dirName) is one too, the apk rule (apk spec §12).
// Maven Central and the Plugin Portal answer a directory asked without the
// slash with a redirect to its listing, which the engine follows: stored,
// the listing would sit at a key that is the parent of every key below it,
// and the store could then hold none of them. The rule does not cover a
// directory whose name has letters after its last dot (the version
// 31.1-jre, the artifactId javax.inject, the version 1.0.0.Final), so a
// path below the root that fits neither the layout nor the metadata names
// is proxied as well. Nothing Maven, Gradle or sbt fetches is lost by
// that: they ask for artifacts, checksums and metadata, and the few other
// files they read (Maven 4's .meta/prefixes.txt, Central's
// archetype-catalog.xml) are at the root or under a directory whose name
// starts with ".", which the other class keeps.
func classify(p string) location {
	l := location{path: p}
	if p == "" || strings.HasSuffix(p, "/") {
		return l // classListing
	}
	segs := strings.Split(p, "/")
	name := segs[len(segs)-1]
	switch {
	case dirName(name):
		return l
	case name == metadataName:
		l.class = classMetadata
		return l
	case strings.HasPrefix(name, metadataName+"."):
		if algo := name[len(metadataName)+1:]; isSumAlgo(algo) {
			l.class, l.algo = classMetadataSum, algo
			return l
		}
	case strings.HasPrefix(p, prefixesPath+"."):
		if algo := p[len(prefixesPath)+1:]; isSumAlgo(algo) {
			l.class, l.algo = classMetadataSum, algo
			return l
		}
	}
	if len(segs) >= 4 && l.fitLayout(segs) {
		return l
	}
	if len(segs) == 1 || strings.HasPrefix(segs[0], ".") {
		l.class = classOther
	}
	return l
}

// fitLayout reads <group segments>/<artifactId>/<version>/<file> (§4.1)
// into l, and sets its class, when the path fits: the file, once a checksum
// or signature suffix is cut, starts with <artifactId>-<version> and goes on
// with "." or "-" (a classifier) and something more. Under a -SNAPSHOT
// directory the version in the file is the directory's without SNAPSHOT
// followed by SNAPSHOT (a plain snapshot) or by a timestamp,
// <yyyyMMdd>.<HHmmss>-<build> (a timestamped one).
func (l *location) fitLayout(segs []string) bool {
	n := len(segs)
	artifact, version, file := segs[n-3], segs[n-2], segs[n-1]
	base, algo := cutSum(file)
	rest, ok := strings.CutPrefix(base, artifact+"-")
	if !ok {
		return false
	}
	plain, timestamped := false, false
	if v, snap := strings.CutSuffix(version, snapshotSuffix); snap && v != "" {
		if rest, ok = strings.CutPrefix(rest, v+"-"); !ok {
			return false
		}
		switch {
		case strings.HasPrefix(rest, "SNAPSHOT"):
			rest, plain = rest[len("SNAPSHOT"):], true
		case timestampLen(rest) > 0:
			rest, timestamped = rest[timestampLen(rest):], true
		default:
			return false
		}
	} else if rest, ok = strings.CutPrefix(rest, version); !ok {
		return false
	}
	if !fileTail(rest) {
		return false
	}
	l.group = strings.Join(segs[:n-3], ".")
	l.artifact, l.version, l.file, l.timestamped, l.algo = artifact, version, file, timestamped, algo
	switch {
	case plain:
		l.class = classSnapshot
	case algo != "":
		l.class = classChecksum
	default:
		l.class = classArtifact
	}
	return true
}

// cutSum cuts a checksum or signature suffix off a file name: .sha1, .md5,
// .sha256, .sha512, .asc, and a checksum of an .asc (.asc.sha1). algo is
// what was cut, without the first ".", "" for none.
func cutSum(file string) (base, algo string) {
	for _, a := range sumAlgos {
		if b, ok := strings.CutSuffix(file, ".asc."+a); ok {
			return b, "asc." + a
		}
		if b, ok := strings.CutSuffix(file, "."+a); ok {
			return b, a
		}
	}
	if b, ok := strings.CutSuffix(file, ".asc"); ok {
		return b, "asc"
	}
	return file, ""
}

// isSumAlgo reports whether s is one of sumAlgos.
func isSumAlgo(s string) bool {
	for _, a := range sumAlgos {
		if s == a {
			return true
		}
	}
	return false
}

// timestampLen is the length of the snapshot timestamp s starts with,
// <yyyyMMdd>.<HHmmss>-<build>, or 0 when it starts with none.
func timestampLen(s string) int {
	const fixed = len("20260926.101500-")
	if len(s) <= fixed || s[8] != '.' || s[15] != '-' || !digits(s[:8]) || !digits(s[9:15]) {
		return 0
	}
	i := fixed
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	if i == fixed {
		return 0
	}
	return i
}

// fileTail reports whether what follows <artifactId>-<version> in a file
// name ends a file of the layout: ".<ext>", or "-<classifier>.<ext>", with
// something on both sides of the ".".
func fileTail(rest string) bool {
	switch {
	case len(rest) < 2:
		return false
	case rest[0] == '.':
		return true
	case rest[0] == '-':
		i := strings.IndexByte(rest[1:], '.')
		return i > 0 && 1+i+1 < len(rest)
	}
	return false
}

// digits reports whether s is made of ASCII digits alone (and is not empty).
func digits(s string) bool {
	return s != "" && strings.Trim(s, "0123456789") == ""
}

// dirName reports whether a last segment names a directory rather than a
// file: it has no ".", or what follows its last "." is digits alone, a
// version rather than an extension (commons-lang3, 3.17.0). It is the apk
// rule (apk spec §4.1, §12).
func dirName(name string) bool {
	i := strings.LastIndexByte(name, '.')
	if i < 0 {
		return true
	}
	return digits(name[i+1:])
}

// escapePath is the escaped form of a decoded path: "/" stays a separator,
// and a space, a '#' or a '?' in a name is escaped, so that the upstream is
// asked for the one object the key names (raw's rule, step-1 spec §8.5).
func escapePath(p string) string { return (&url.URL{Path: p}).EscapedPath() }
