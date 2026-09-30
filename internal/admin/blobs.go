package admin

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/zone33hq/kissmirror/internal/index"
	"github.com/zone33hq/kissmirror/internal/store"
)

// Blob is one blob of the shared tree as the API reports it (OCI spec §9):
// what `admin blobs` prints for the operator who asks what dedup bought.
// LastAccess is absent when the answer came from a walk of the store, for the
// same reason as an Object's.
type Blob struct {
	Hex        string     `json:"hex"`
	Size       int64      `json:"size"`
	References int64      `json:"references"`
	LastAccess *time.Time `json:"last_access,omitempty"`
}

// BlobsResult is the answer of /blobs. It pages by digest: the caller passes
// the last Hex it received as after, and a page shorter than its limit is the
// last one.
type BlobsResult struct {
	Source string `json:"source"`
	Count  int    `json:"count"`
	Blobs  []Blob `json:"blobs"`
}

// afterRE is a paging cursor: a digest, or the start of one. Anything else
// is a mistake the caller should hear about rather than a query that
// silently starts somewhere.
var afterRE = regexp.MustCompile(`^[0-9a-f]{0,64}$`)

// Blobs lists the blobs of the shared tree with their reference counts, one
// page at a time by digest, from the index, or from a walk of the store's
// sidecars when the index cannot be believed and the caller accepted the cost
// (ruling 2).
func (o *Operations) Blobs(ctx context.Context, after string, limit int, walk bool) (BlobsResult, error) {
	if !afterRE.MatchString(after) {
		return BlobsResult{}, invalid("after %.80q is not a sha256 digest in lower-case hexadecimal", after)
	}
	if err := checkLimit(limit); err != nil {
		return BlobsResult{}, err
	}
	if walk {
		rows, err := o.walkBlobs(ctx, after, limit)
		if err != nil {
			return BlobsResult{}, err
		}
		return blobsResult("store", rows), nil
	}
	if !o.Ready() {
		return BlobsResult{}, ErrIndexNotReady
	}
	rows, err := o.d.Index.Blobs(after, limit)
	if err != nil {
		return BlobsResult{}, err
	}
	return blobsResult("index", rows), nil
}

// blobs is GET /blobs: Service.Blobs.
func (a api) blobs(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, err := limitOf(q.Get("limit"))
	if err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	res, err := a.svc.Blobs(r.Context(), q.Get("after"), limit, walkAsked(r))
	if err != nil {
		failErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// walkBlobs counts the references of every blob by walking the sidecars,
// which is the truth the index's figures are a cache of. Unlike the other
// walks it cannot stop at limit: a blob's count is only known once every
// sidecar has been read. What it holds is one entry per blob, not per file.
func (o *Operations) walkBlobs(ctx context.Context, after string, limit int) ([]index.BlobRow, error) {
	if o.d.Store == nil {
		return nil, errors.New("admin: this instance has no store")
	}
	byHex := map[string]*index.BlobRow{}
	err := o.d.Store.Walk(ctx, func(m *store.Meta) error {
		hex, ok := store.IsBlobKey(m.Key)
		if m.Kind != store.KindBlob || !ok || hex <= after {
			return nil
		}
		b := byHex[hex]
		if b == nil {
			b = &index.BlobRow{Hex: hex, Size: m.Size}
			byHex[hex] = b
		}
		b.References++
		return nil
	})
	if err != nil {
		return nil, err
	}
	out := make([]index.BlobRow, 0, len(byHex))
	for _, b := range byHex {
		out = append(out, *b)
	}
	slices.SortFunc(out, func(a, b index.BlobRow) int { return strings.Compare(a.Hex, b.Hex) })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func blobsResult(source string, rows []index.BlobRow) BlobsResult {
	res := BlobsResult{Source: source, Count: len(rows), Blobs: make([]Blob, 0, len(rows))}
	for _, r := range rows {
		b := Blob{Hex: r.Hex, Size: r.Size, References: r.References}
		if !r.LastAccess.IsZero() {
			at := r.LastAccess.UTC()
			b.LastAccess = &at
		}
		res.Blobs = append(res.Blobs, b)
	}
	return res
}
