package admin

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/index"
	"github.com/zone33hq/kissmirror/internal/store"
)

// putBlob commits one reference to the blob of body and indexes it, the way
// a fill of the oci format does (OCI spec §6.1). It returns the digest.
func (g *rig) putBlob(repo, upstream, body string) string {
	g.t.Helper()
	sum := sha256.Sum256([]byte(body))
	digest := hex.EncodeToString(sum[:])
	tmp, err := g.st.TempFile()
	if err != nil {
		g.t.Fatal(err)
	}
	tmp.WriteString(body)
	m := &store.Meta{
		Kind: store.KindBlob, Name: "library/nginx", URL: "https://up.example/v2/library/nginx/blobs/sha256:" + digest,
		Size: int64(len(body)), SHA256: digest, ContentType: "application/octet-stream",
		FetchedAt: time.Now(), CheckedAt: time.Now(),
	}
	id := store.ID{Repo: repo, Upstream: upstream, Key: "blobs/sha256/" + digest}
	if err := g.st.Commit(ctx, id, tmp, m); err != nil {
		g.t.Fatal(err)
	}
	if err := g.ix.Upsert(index.RowFromMeta(m, time.Now())); err != nil {
		g.t.Fatal(err)
	}
	return digest
}

// seedBlobs is one layer two upstreams serve and one only the first does,
// beside an ordinary file that is no blob at all. It returns the two digests
// in the order the API lists them, which is the digests' own.
func seedBlobs(g *rig) (first, second string) {
	g.t.Helper()
	shared := g.putBlob("tools", "up", "a layer two upstreams serve")
	g.putBlob("tools", "mirror", "a layer two upstreams serve")
	single := g.putBlob("tools", "up", "a layer only one upstream serves")
	g.put(store.ID{Repo: "tools", Upstream: "up", Key: "dist/a.tgz"}, store.KindRaw, "", "not a blob")
	if single < shared {
		return single, shared
	}
	return shared, single
}

func TestBlobsListsEachBlobWithItsReferences(t *testing.T) {
	g := newRig(t)
	first, second := seedBlobs(g)
	var res BlobsResult
	g.decode(g.call(http.MethodGet, PathBlobs, nil), &res)
	if res.Source != "index" || res.Count != 2 || len(res.Blobs) != 2 {
		t.Fatalf("%+v", res)
	}
	if res.Blobs[0].Hex != first || res.Blobs[1].Hex != second {
		t.Fatalf("the blobs are listed by digest: %+v", res.Blobs)
	}
	refs := map[int64]int{}
	for _, b := range res.Blobs {
		refs[b.References]++
		if b.Size == 0 || b.LastAccess == nil {
			t.Errorf("blob %+v: the index knows its size and its last access", b)
		}
	}
	if refs[2] != 1 || refs[1] != 1 {
		t.Errorf("references = %v, want one blob with two and one with one", refs)
	}
}

// `admin blobs` pages by digest, like the index query under it.
func TestBlobsPagesByDigest(t *testing.T) {
	g := newRig(t)
	first, second := seedBlobs(g)
	var page BlobsResult
	g.decode(g.call(http.MethodGet, PathBlobs+"?limit=1", nil), &page)
	if page.Count != 1 || page.Blobs[0].Hex != first {
		t.Fatalf("first page: %+v", page)
	}
	g.decode(g.call(http.MethodGet, PathBlobs+"?limit=1&after="+first, nil), &page)
	if page.Count != 1 || page.Blobs[0].Hex != second {
		t.Fatalf("second page: %+v", page)
	}
	g.decode(g.call(http.MethodGet, PathBlobs+"?after="+second, nil), &page)
	if page.Count != 0 || page.Blobs == nil {
		t.Fatalf("after the last blob: %+v, want an empty list and not null", page)
	}
}

func TestBlobsRefusesABadCursor(t *testing.T) {
	g := newRig(t)
	for _, q := range []string{"?after=XYZ", "?after=" + strings.Repeat("a", 65), "?limit=-1", "?limit=many"} {
		if msg := g.errorOf(g.call(http.MethodGet, PathBlobs+q, nil), http.StatusBadRequest); msg == "" {
			t.Errorf("%s: no message", q)
		}
	}
	if w := g.call(http.MethodPost, PathBlobs, nil); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST %s: %d", PathBlobs, w.Code)
	}
}

// While the index is rebuilt, the answer it would give counts a fraction of
// the references. The operator gets ErrIndexNotReady's 503, or asks for the
// walk, which counts the reference sidecars themselves.
func TestBlobsWhileTheIndexIsRebuilding(t *testing.T) {
	g := newRig(t, func(d *Deps) { d.Index = notReadyIndex{d.Index} })
	first, second := seedBlobs(g)
	if msg := g.errorOf(g.call(http.MethodGet, PathBlobs, nil), http.StatusServiceUnavailable); !strings.Contains(msg, "walk=1") {
		t.Errorf("the 503 does not say how to get an answer: %q", msg)
	}
	var res BlobsResult
	g.decode(g.call(http.MethodGet, PathBlobs+"?walk=1", nil), &res)
	if res.Source != "store" || res.Count != 2 || res.Blobs[0].Hex != first || res.Blobs[1].Hex != second {
		t.Fatalf("%+v", res)
	}
	if res.Blobs[0].References+res.Blobs[1].References != 3 {
		t.Errorf("the walk counted %+v, want three references in all", res.Blobs)
	}
	for _, b := range res.Blobs {
		if b.LastAccess != nil {
			t.Errorf("a walk knows nothing about accesses: %+v", b)
		}
	}
	g.decode(g.call(http.MethodGet, PathBlobs+"?walk=1&limit=1&after="+first, nil), &res)
	if res.Count != 1 || res.Blobs[0].Hex != second {
		t.Errorf("the walk pages like the index: %+v", res)
	}
}

// A purge works on references like on any object; the blob goes with its
// last reference, and not before (OCI spec §6.4, §9).
func TestPurgeOfTheLastReferenceRemovesTheBlob(t *testing.T) {
	g := newRig(t)
	shared := g.putBlob("tools", "up", "a layer two upstreams serve")
	g.putBlob("tools", "mirror", "a layer two upstreams serve")
	blob := g.st.BlobPath(shared)

	var res PurgeResult
	g.decode(g.call(http.MethodPost, PathPurge, PurgeRequest{Repo: "tools", Glob: "blobs/*", Upstream: "up"}), &res)
	if res.Deleted != 1 {
		t.Fatalf("%+v", res)
	}
	if _, err := os.Stat(blob); err != nil {
		t.Fatalf("the blob went with a reference that was not its last: %v", err)
	}
	g.decode(g.call(http.MethodPost, PathPurge, PurgeRequest{Repo: "tools", Glob: "blobs/*", Upstream: "mirror"}), &res)
	if res.Deleted != 1 {
		t.Fatalf("%+v", res)
	}
	if _, err := os.Stat(blob); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the blob survived its last reference: %v", err)
	}
	var blobs BlobsResult
	g.decode(g.call(http.MethodGet, PathBlobs, nil), &blobs)
	if blobs.Count != 0 {
		t.Errorf("the index still lists %+v", blobs.Blobs)
	}
}

func TestClientBlobs(t *testing.T) {
	g := newRig(t)
	first, second := seedBlobs(g)
	c := g.serve()
	res, err := c.Blobs(ctx, "", 0, false)
	if err != nil || res.Count != 2 || res.Blobs[0].Hex != first {
		t.Fatalf("%+v, %v", res, err)
	}
	res, err = c.Blobs(ctx, first, 1, true)
	if err != nil || res.Source != "store" || res.Count != 1 || res.Blobs[0].Hex != second {
		t.Fatalf("%+v, %v", res, err)
	}
}
