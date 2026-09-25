package cache

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/store"
)

// ociManifestType is the Content-Type of a manifest whose upstream sent none.
const ociManifestType = "application/vnd.oci.image.manifest.v1+json"

// ManifestRequest names an image manifest or index by its digest (OCI spec
// §6.2).
type ManifestRequest struct {
	Repo     *config.Repo
	Upstream *config.Upstream
	Name     string
	Hex      string
	Platform string // "" when unknown; stored in Meta.Platform when set
	Accept   string // the client's Accept, forwarded (spec §6.3)
	URL      string // <upstream url>v2/<name>/manifests/sha256:<hex>

	// Result and Started describe the request this manifest answers when it
	// is more than the manifest: a tag request, whose result is the tag
	// lookup's (TagInfo.Result) and whose duration starts before ResolveTag
	// (review 1, F4). Empty, the request is the manifest's own.
	Result  Result
	Started time.Time
}

// ServeManifest is ServeBlob for the key manifests/<name>/-/sha256/<hex>,
// kind manifest (OCI spec §6.2). The bytes are stored as received with the
// upstream's Content-Type, which is part of what a client needs back
// ("application/vnd.oci.image.manifest.v1+json" when the upstream sends
// none), and served with it.
//
// The client's Accept is forwarded, because the digest fixes the bytes and
// only the upstream's negotiation could fail (OCI spec §6.3); a client that
// sends none is given the complete list, for the same reason. A manifest the
// upstream does not have is remembered for not_found_ttl (OCI spec §5.2), a
// negative entry per manifest key, but only when it was asked for with the
// complete list: a 404 for the client's own Accept can mean that the
// manifest exists in a media type that client did not list, and would then
// answer every other client too (review 1, F7). A fresh entry answers any
// Accept. A manifest is never looked for under another reference: its bytes
// are one image's, not shared like a layer.
//
// With q.Result set, Record sees the request as a whole: the duration from
// q.Started, and q.Result as its result when the manifest was served, from
// the store or by a fill. A manifest that was not served (a 404, a 502, a
// pass-through, a client that left) is what the request ended with, and
// keeps its own result. q.Result set also says that the manifest answers a
// tag URL, which moves: it goes out with Cache-Control no-cache instead of
// the immutable header of a manifest by digest, and keeps
// Docker-Content-Digest (OCI spec §6.2, §6.3).
func (e *Engine) ServeManifest(w http.ResponseWriter, r *http.Request, q ManifestRequest) (out Outcome) {
	start := time.Now()
	if q.Result != "" && !q.Started.IsZero() {
		start = q.Started
	}
	defer e.finish(r, q.Repo.Name, &out, start)
	if q.Result != "" {
		// Registered after finish, so that it runs before it.
		defer func() {
			if out.Result == Hit || out.Result == Miss {
				out.Result = q.Result
			}
		}()
	}
	key := manifestKey(q.Name, q.Hex)
	// The format has checked the digest and the name; a hand-made request
	// must not reach the store with a key it would refuse all the same.
	if !isDigestHex(q.Hex) || store.ValidateKey(key) != nil {
		return Fail(w, http.StatusBadRequest, "", "", "invalid digest or name")
	}
	accept := q.Accept
	if accept == "" {
		accept = AcceptManifests
	}
	platform := q.Platform
	if !validPlatform(platform) {
		platform = "" // unknown is better than a sidecar the store refuses
	}
	// A request with a Result is a tag's: the manifest is answered under a
	// URL that moves, no-cache rather than immutable (setCaching).
	at := ownURL
	if q.Result != "" {
		at = tagURL
	}
	return e.serveFile(w, r, FileRequest{
		Repo: q.Repo, Upstream: q.Upstream, Key: key, Kind: store.KindManifest,
		Package: q.Name, ContentType: ociManifestType,
		Resolve:  func(context.Context) (string, string, error) { return q.URL, "sha256:" + q.Hex, nil },
		header:   http.Header{"Accept": {accept}},
		negative: key,
		narrow:   accept != AcceptManifests,
		platform: platform,
		at:       at,
	})
}

// manifestKey is the key of a manifest by digest (OCI spec §6.2, review 1,
// F6): manifests/<name>/-/sha256/<hex>. The "-" segment ends the name, which
// no name segment can be, so that the key of one image is never a directory
// on the way to the key of a longer name: org/app and org/app/sha256/<hex>
// would otherwise need one path as a file and as a directory.
func manifestKey(name, hex string) string { return "manifests/" + name + "/-/sha256/" + hex }

// validPlatform reports whether p is a platform the store records (OCI spec
// §8): lower-case "<os>/<arch>" or "<os>/<arch>/<variant>", each part letters
// and digits, as an index names them ("linux/arm64", "linux/arm/v7").
func validPlatform(p string) bool {
	parts := strings.Split(p, "/")
	if len(parts) != 2 && len(parts) != 3 {
		return false
	}
	for _, part := range parts {
		if part == "" {
			return false
		}
		for i := 0; i < len(part); i++ {
			if (part[i] < 'a' || part[i] > 'z') && (part[i] < '0' || part[i] > '9') {
				return false
			}
		}
	}
	return true
}
