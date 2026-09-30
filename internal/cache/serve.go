package cache

import (
	"net/http"
	"strings"
	"time"

	"github.com/zone33hq/kissmirror/internal/store"
)

const (
	// CacheHeader says how a request was answered; the formats set it on the
	// documents they render themselves.
	CacheHeader    = "X-KissMirror-Cache"
	immutableCache = "public, max-age=31536000, immutable"
	octetStream    = "application/octet-stream"
)

// clientClosedRequest is the status recorded for a client that went away
// before it was answered. Nothing is sent: there is nobody to send it to.
const clientClosedRequest = 499

// immutable reports whether objects of that kind never change once fetched
// (spec §6.2): pypi files and their metadata, and what a registry names by
// digest (OCI spec §6.1, §6.2).
func immutable(k store.Kind) bool {
	return k == store.KindFile || k == store.KindMetadata || byDigest(k)
}

// byDigest reports whether objects of that kind are named by their sha256
// digest, which a registry client checks against Docker-Content-Digest (OCI
// spec §6.1, §6.2).
func byDigest(k store.Kind) bool { return k == store.KindBlob || k == store.KindManifest }

// setDigest sets the headers of an object named by its digest: the digest
// itself, and the ETag a registry gives, which is the digest quoted.
func setDigest(h http.Header, hex string) {
	h.Set("Docker-Content-Digest", "sha256:"+hex)
	h.Set("ETag", `"sha256:`+hex+`"`)
}

// under is the URL an object is answered under, which decides what the
// answer tells the caches in front of the mirror (OCI spec §6.2, §6.3), and
// what the format asks of the answer (FileRequest.ETag, FileRequest.Mutable).
type under struct {
	tag     bool   // a manifest asked for by tag
	mutable bool   // FileRequest.Mutable: no-cache, pass-throughs included
	etag    string // FileRequest.ETag: the ETag in place of the sha256, "" for none
}

var (
	// ownURL is the object's own URL: a page, a file, a blob, a manifest
	// by digest. What it names never changes when the object is immutable.
	ownURL = under{}
	// tagURL is a manifest asked for by tag (manifests/<tag>): the manifest
	// the tag names today, which may be another one after the next
	// revalidation.
	tagURL = under{tag: true}
)

// setCaching sets the Cache-Control of an answer from the store or from a
// fill, and reports whether it set one. An immutable object under its own
// URL may be kept for a year. A manifest under a tag URL, and a file the
// format says is under a URL that moves (FileRequest.Mutable), is no-cache: a
// caching proxy or a CDN in front of the mirror (the guides recommend TLS
// in front) would otherwise pin the tag for a year while the mirror
// revalidates it every ttl. It keeps Docker-Content-Digest and its ETag,
// the digest, so that such a cache revalidates it with If-None-Match and
// is answered 304 while the tag has not moved.
func setCaching(h http.Header, k store.Kind, at under) bool {
	switch {
	case at.tag || at.mutable:
		h.Set("Cache-Control", "no-cache")
	case immutable(k):
		h.Set("Cache-Control", immutableCache)
	default:
		return false
	}
	return true
}

// serveObject answers a request from the store (spec §6.7): Range support,
// the sha256 as ETag, conditional requests honoured. obj is handed to
// http.ServeContent as it is, an *os.File for the filesystem store, so that
// the bytes go out through sendfile. at is the URL the request was for.
func (e *Engine) serveObject(w http.ResponseWriter, r *http.Request, id store.ID, obj store.Object, m *store.Meta, res Result, at under) Outcome {
	defer obj.Close()
	h := w.Header()
	h.Set("Content-Type", contentType(m.ContentType))
	if byDigest(m.Kind) {
		setDigest(h, m.SHA256)
	} else {
		h.Set("ETag", `"`+m.SHA256+`"`)
	}
	if at.etag != "" {
		h.Set("ETag", at.etag) // before ServeContent, which evaluates the conditions against it
	}
	h.Set(CacheHeader, string(res))
	var modified time.Time
	if !setCaching(h, m.Kind, at) {
		if t, err := http.ParseTime(m.LastModified); err == nil {
			modified = t // raw objects carry the upstream's Last-Modified and no Cache-Control
		}
	}
	cw := &countingWriter{ResponseWriter: w}
	http.ServeContent(cw, r, "", modified, obj)
	e.stamps.Record(id, e.now())
	// http.ServeContent returns nothing, so a copy that failed halfway would
	// otherwise be recorded as a 200 with a short body — and the connection
	// kept alive, with the next response reading as the rest of this one. A
	// write that failed says so, and a 200 that sent fewer bytes than the
	// object holds is the same thing seen from the other side (a HEAD sends
	// none and is complete; a 206 sends the range it promised, and its own
	// short write is caught by the error).
	short := cw.status == http.StatusOK && r.Method != http.MethodHead && cw.n < m.Size
	return Outcome{
		Result: res, Status: cw.status, Upstream: id.Upstream, Bytes: cw.n,
		abort: cw.err != nil || short,
	}
}

// serveHeld answers from the store. ok is false when the object is not
// there after all.
func (e *Engine) serveHeld(w http.ResponseWriter, r *http.Request, id store.ID, res Result, at under) (Outcome, bool) {
	obj, m, err := e.store.Open(r.Context(), id)
	if err != nil {
		return Outcome{}, false
	}
	return e.serveObject(w, r, id, obj, m, res, at), true
}

func contentType(ct string) string {
	if ct == "" {
		return octetStream
	}
	return ct
}

// Fail answers with an error status and a one-line body. The formats use it
// for the answers they write themselves, so that every answer carries the
// cache header and is counted the same way.
func Fail(w http.ResponseWriter, status int, res Result, upstream, msg string) Outcome {
	if res != "" { // an answer with no result (a 400, a 405) carries no cache header
		w.Header().Set(CacheHeader, string(res))
	}
	http.Error(w, msg, status)
	return Outcome{Result: res, Status: status, Upstream: upstream}
}

// refuseMethod answers 405 to anything but a GET or a HEAD, before the
// request reaches the store or an upstream. A refused method has no result:
// it is counted as a request and leaves the hit ratio alone.
func refuseMethod(w http.ResponseWriter, r *http.Request) (Outcome, bool) {
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		return Outcome{}, true
	}
	w.Header().Set("Allow", "GET, HEAD")
	http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	return Outcome{Status: http.StatusMethodNotAllowed}, false
}

// strongETag reports whether s is a quoted strong entity tag (RFC 9110
// §8.8.3): what FileRequest.ETag must be, since http.ServeContent compares
// it with the client's conditions as it is written.
func strongETag(s string) bool {
	if len(s) < 2 || s[0] != '"' || s[len(s)-1] != '"' {
		return false
	}
	for i := 1; i < len(s)-1; i++ {
		if c := s[i]; c == '"' || c < 0x21 || c == 0x7f {
			return false
		}
	}
	return true
}

// lastSegment is the file name of a key, what the deny list matches for a
// file (spec §6.5).
func lastSegment(key string) string {
	if i := strings.LastIndexByte(key, '/'); i >= 0 {
		return key[i+1:]
	}
	return key
}
