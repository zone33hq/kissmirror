package oci

import (
	"errors"
	"regexp"
	"strings"

	"github.com/zone33hq/kissmirror/internal/cache"
	"github.com/zone33hq/kissmirror/internal/config"
)

// maxName is the longest image name, in bytes, after library/ normalisation
// (OCI spec §4.2).
const maxName = 255

var (
	// segmentRE is one path component of an image name, as the OCI
	// distribution spec defines it: alphanumeric runs joined by ".", "_",
	// "__" or any number of "-". The OCI spec §4.2 quotes the shorter
	// [._-] form; the distribution spec's own is used, because a registry
	// accepts names such as "a__b" and a pull of one must not be a 400 here.
	// Every name it accepts is also a valid store key: no empty segment, no
	// "." or "..", nothing but lower-case ASCII.
	segmentRE = regexp.MustCompile(`^[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*$`)
	// tagRE is a tag of the distribution spec.
	tagRE = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]{0,127}$`)
	// hexRE is the encoded part of a sha256 digest.
	hexRE = regexp.MustCompile(`^[a-f0-9]{64}$`)
)

// validName reports whether name is an image name of the grammar of §4.2:
// one or more segments, at most maxName bytes.
func validName(name string) bool {
	if name == "" || len(name) > maxName {
		return false
	}
	for _, seg := range strings.Split(name, "/") {
		if !segmentRE.MatchString(seg) {
			return false
		}
	}
	return true
}

// validTag reports whether ref is a tag rather than a digest.
func validTag(ref string) bool { return tagRE.MatchString(ref) }

// Errors of parseDigest. They are the bodies of the 400 answers.
var (
	errAlgorithm = errors.New("unsupported digest algorithm")
	errDigest    = errors.New("invalid digest")
)

// parseDigest returns the hex of a sha256 digest. Only sha256 is served
// (drafting brief, amendment to OCI spec §6.1): the OCI spec requires it and
// makes sha512 optional, and no public registry uses another. A digest with
// another algorithm is answered as unsupported rather than malformed, so that
// a client knows it named something real.
func parseDigest(ref string) (string, error) {
	algo, hex, ok := strings.Cut(ref, ":")
	switch {
	case !ok || algo == "" || hex == "":
		return "", errDigest
	case algo != "sha256":
		return "", errAlgorithm
	case !hexRE.MatchString(hex):
		return "", errDigest
	}
	return hex, nil
}

// Kinds of route, from the table of OCI spec §4.3.
type routeKind int

const (
	kindProbe routeKind = iota + 1
	kindCatalog
	kindManifest
	kindBlob
	kindTags
	kindReferrers
)

// route is one parsed request path. name is the image name as the client
// sent it, not yet checked against the grammar; ref is the tag or the digest.
type route struct {
	kind routeKind
	name string
	ref  string
}

// parseRoute reads a path under /v2/. The endpoint is read from the end,
// because the reference is always one segment and the name may be any
// number of them, one of which may well be called "manifests" or "blobs".
func parseRoute(path string) (route, bool) {
	rest, ok := strings.CutPrefix(path, "/v2/")
	switch {
	case !ok:
		return route{}, false
	case rest == "":
		return route{kind: kindProbe}, true
	case rest == "_catalog":
		return route{kind: kindCatalog}, true
	}
	segs := strings.Split(rest, "/")
	if len(segs) < 3 {
		return route{}, false
	}
	name := strings.Join(segs[:len(segs)-2], "/")
	endpoint, ref := segs[len(segs)-2], segs[len(segs)-1]
	if ref == "" {
		return route{}, false
	}
	switch endpoint {
	case "manifests":
		return route{kind: kindManifest, name: name, ref: ref}, true
	case "blobs":
		return route{kind: kindBlob, name: name, ref: ref}, true
	case "referrers":
		return route{kind: kindReferrers, name: name, ref: ref}, true
	case "tags":
		if ref == "list" {
			return route{kind: kindTags, name: name}, true
		}
	}
	return route{}, false
}

// nameFor is the name an upstream is asked for: Docker Hub keeps its
// official images under library/, and a client that sends nginx alone must
// reach library/nginx there (OCI spec §4.2).
func nameFor(up *config.Upstream, name string) string {
	if up.LibraryPrefix && !strings.Contains(name, "/") {
		return "library/" + name
	}
	return name
}

// canonicalName is the name the repo uses for the image: the one the store
// keys hold, the engine's pin check and the deny list match (OCI spec §5.3:
// "glob matching is on the full name after library/ normalisation"), and the
// request log shows.
//
// Normalisation belongs to an upstream and the pins decide the upstream, so
// the first upstream in the order of the configuration that may answer for
// the name, as that upstream spells it, decides. Checking each upstream with
// cache.Candidate against its own spelling is what keeps the engine, which
// runs the same check with the canonical name, in agreement: whichever
// upstream is chosen here is one of the engine's candidates for the result.
// ok is false when no upstream may answer, which is a 404. An upstream whose
// spelling of the name outgrows maxName cannot be asked for it and is passed
// over.
func canonicalName(repo *config.Repo, name string) (string, bool) {
	for _, up := range repo.Upstreams {
		n := nameFor(up, name)
		if len(n) > maxName {
			continue
		}
		if cache.Candidate(repo, up.Name, n) != nil {
			return n, true
		}
	}
	return "", false
}
