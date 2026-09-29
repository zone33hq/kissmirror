package oci

import (
	"strconv"
	"strings"

	"github.com/jonhicks/kissmirror/internal/store"
)

// The checks of what a client pushes to a hosted oci repo (hosted spec
// §8.4): the image name, digests and the Content-Range of a chunk. Each
// refusal is an *Error the handler answers as it is.

// ParseDigest returns the hex of a digest a push names: in a URL
// (manifests/<digest>, ?digest=, ?mount=), in a manifest's descriptor or
// as its subject. The only spelling accepted is the canonical one,
// "sha256:" and 64 lower-case hex digits (Plan S rulings S1 and S24):
//
//   - another algorithm (sha512, or any other the OCI grammar allows) is
//     refused with DIGEST_INVALID "only sha256 digests are supported": the
//     store keys blobs and manifests by sha256 alone;
//   - anything else, upper-case hex or algorithm included, is refused with
//     DIGEST_INVALID "invalid digest".
//
// Nothing is canonicalised: "SHA256:AB..." names other bytes to a client
// that verifies, and a respelling accepted here would reach the key, the
// exists check or an immutable tag's comparison as a digest the client did
// not send (Plan Q's lesson on respelled names).
func ParseDigest(s string) (string, error) {
	hex, err := parseDigest(s)
	switch err {
	case nil:
		return hex, nil
	case errAlgorithm:
		return "", &Error{Code: CodeDigestInvalid, Message: "only sha256 digests are supported"}
	}
	return "", &Error{Code: CodeDigestInvalid, Message: "invalid digest"}
}

// CheckPushName checks the image name of a push, the part of the path
// after the repo (Plan S ruling S9). It is the proxy's grammar (validName:
// lower-case segments of the distribution spec, at most maxName bytes, no
// empty segment, so no "//" and no trailing "/"), with two differences:
//
//   - nothing is normalised: a hosted repo has no upstream, so no
//     library/ prefix, and the name is the store's as the client wrote it;
//   - a segment ending in ".json" is refused. A tag is the record
//     records/<repo>/tags/<image>/<tag>.json (store.PointerKey), so the
//     tag b of the image a and every tag of the image a/b.json would share
//     the path records/<repo>/tags/a/b.json, one as a file and one as a
//     directory (Plan S survey §1.7).
//
// A segment is at most store.MaxSegment (250) bytes, not the name's 255:
// it is a segment of the image's store keys (manifests/<image>/-/...,
// records/<repo>/tags/<image>/...), which the store would refuse later
// with a 500 (Plan S ruling S83); the hosted service's own check says the
// same. No segment can start with "_", so the repo-wide lock name "_gc"
// (ruling S5) is never an image. Every refusal is NAME_INVALID.
func CheckPushName(name string) error {
	if !validName(name) {
		return &Error{Code: CodeNameInvalid, Message: "invalid image name"}
	}
	for _, seg := range strings.Split(name, "/") {
		if len(seg) > store.MaxSegment {
			return &Error{Code: CodeNameInvalid, Message: "invalid image name: each part is at most " + strconv.Itoa(store.MaxSegment) + " bytes"}
		}
		if strings.HasSuffix(seg, ".json") {
			return &Error{Code: CodeNameInvalid, Message: "invalid image name: no part of it may end in .json"}
		}
	}
	return nil
}

// maxContentRange is the longest Content-Range header read: two numbers of
// at most 19 digits and a dash (survey §5).
const maxContentRange = 64

// ContentRange is the Content-Range of a chunk of a blob upload: the
// offsets of its first and last bytes, both included (OCI distribution
// spec, "Pushing a blob in chunks").
type ContentRange struct {
	Start, End int64
}

// Len is the number of bytes of the chunk.
func (r ContentRange) Len() int64 { return r.End - r.Start + 1 }

// ParseContentRange reads the Content-Range of a PATCH: "<start>-<end>",
// decimal, with no "bytes " prefix and no spaces, as the distribution spec
// writes it and its conformance suite sends it (survey §7), start at most
// end, and end short of the largest int64 so that Len cannot overflow.
// Anything else is refused: 416 with BLOB_UPLOAD_INVALID, the status the
// spec gives a chunk out of order, so that a client that sends a range it
// cannot mean restarts its upload rather than retries the same request.
func ParseContentRange(h string) (ContentRange, error) {
	bad := func() (ContentRange, error) {
		return ContentRange{}, &Error{Status: 416, Code: CodeBlobUploadInvalid, Message: "invalid Content-Range: want <start>-<end>"}
	}
	if len(h) > maxContentRange {
		return bad()
	}
	a, b, ok := strings.Cut(h, "-")
	if !ok || !digits(a) || !digits(b) {
		return bad()
	}
	start, err1 := strconv.ParseInt(a, 10, 64)
	end, err2 := strconv.ParseInt(b, 10, 64)
	if err1 != nil || err2 != nil || start > end || end == 1<<63-1 {
		return bad()
	}
	return ContentRange{Start: start, End: end}, nil
}

// digits reports whether s is one or more ASCII digits: strconv would
// also take a sign.
func digits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// UploadRange is the Range header of an upload session holding size bytes:
// "0-<size-1>", the last byte held. A session that holds nothing answers
// "0-0", as the reference registry does and as clients read it.
func UploadRange(size int64) string {
	return "0-" + strconv.FormatInt(max(size-1, 0), 10)
}
