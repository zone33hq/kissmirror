package cache

import (
	"context"
	"net/http"
	"time"

	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/store"
)

// BlobRequest names a layer or config blob of an image (OCI spec §6.1).
type BlobRequest struct {
	Repo     *config.Repo
	Upstream *config.Upstream // the candidate the format chose (pins applied by the format via Candidate)
	Name     string           // the image name, for pins, the deny list and Meta.Name
	Hex      string           // the sha256 hex
	URL      string           // <upstream url>v2/<name>/blobs/sha256:<hex>
}

// ServeBlob answers a GET or a HEAD for an immutable blob: from the store,
// else through a fill by FetchBlob verified against Hex and committed with
// kind blob (OCI spec §6.1). It is ServeFile for a key named by the digest,
// so the deny list, the pin check, the readers of one download, max_downloads,
// the breaker and the pass-through of step 1 all apply as they are; the
// answer carries Docker-Content-Digest, the digest as ETag and the immutable
// Cache-Control, and Range and HEAD are served from the sidecar.
//
// Any repo and upstream may have committed the blob: when this reference is
// not held but the store holds the bytes, and this repo's registry confirms
// the digest with a HEAD, the reference is linked to them and nothing is
// downloaded (confirmBlob and linkBlob, OCI spec §6.1 as amended by auth spec
// §16, C1). A registry that says no makes the blob not found here.
func (e *Engine) ServeBlob(w http.ResponseWriter, r *http.Request, q BlobRequest) (out Outcome) {
	defer e.finish(r, q.Repo.Name, &out, time.Now())
	if !isDigestHex(q.Hex) {
		return Fail(w, http.StatusBadRequest, "", "", "invalid digest")
	}
	return e.serveFile(w, r, FileRequest{
		Repo: q.Repo, Upstream: q.Upstream, Key: blobKey(q.Hex), Kind: store.KindBlob,
		Package: q.Name, ContentType: octetStream,
		Resolve: func(context.Context) (string, string, error) { return q.URL, "sha256:" + q.Hex, nil },
		blob:    true,
	})
}

// blobKey is the key of a blob reference (the brief's layout of OCI spec §6).
func blobKey(hex string) string { return "blobs/sha256/" + hex }

// isDigestHex reports whether s is the hex of a sha256 digest: 64 lower-case
// hexadecimal digits, which is how the store records it. sha256 is the only
// algorithm of this step (the brief's amendment to OCI spec §6.1).
func isDigestHex(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if (s[i] < '0' || s[i] > '9') && (s[i] < 'a' || s[i] > 'f') {
			return false
		}
	}
	return true
}
