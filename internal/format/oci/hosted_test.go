package oci

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/hosted"
	"github.com/zone33hq/kissmirror/internal/store"
)

// A docker push and pull (hosted spec §8.4, survey §6): each layer HEADed
// (404), then POST, one streamed PATCH and the PUT with its digest; the
// manifest PUT by tag, answered 201 with its Location and digest; then the
// pull: the manifest by tag (no-cache) and by digest (immutable), a HEAD
// of each blob with its real Content-Length, the blobs' bytes.
func TestHostedPushAndPull(t *testing.T) {
	g := newHostedRig(t)
	layer := "the one layer"
	resp, text := g.do(http.MethodHead, "/v2/apps/team/app/blobs/"+digestOf([]byte(layer)), nil)
	g.want(resp, text, http.StatusNotFound, "")
	m := g.image("team/app", "v1", 2)
	body := m.bytes()
	resp, text = g.putManifest("team/app", "v1", m)
	g.want(resp, text, http.StatusCreated, "")
	d := digestOf(body)
	if resp.Header.Get("Docker-Content-Digest") != d || resp.Header.Get("Location") != "/v2/apps/team/app/manifests/"+d ||
		resp.Header.Get("OCI-Subject") != "" || resp.Header.Get(apiVersionHeader) != apiVersion {
		t.Fatalf("the PUT's headers: %v", resp.Header)
	}

	resp, text = g.do(http.MethodGet, "/v2/apps/team/app/manifests/v1", nil, "Accept", MediaTypeImageManifest)
	g.want(resp, text, http.StatusOK, "")
	if text != string(body) || resp.Header.Get("Content-Type") != MediaTypeImageManifest || resp.Header.Get("Docker-Content-Digest") != d ||
		resp.Header.Get("Cache-Control") != "no-cache" || resp.Header.Get("Content-Security-Policy") == "" {
		t.Fatalf("by tag: %v %q", resp.Header, text)
	}
	resp, text = g.do(http.MethodGet, "/v2/apps/team/app/manifests/"+d, nil)
	g.want(resp, text, http.StatusOK, "")
	if text != string(body) || !strings.Contains(resp.Header.Get("Cache-Control"), "immutable") {
		t.Fatalf("by digest: %v", resp.Header)
	}
	resp, _ = g.do(http.MethodHead, "/v2/apps/team/app/manifests/v1", nil)
	if resp.StatusCode != http.StatusOK || resp.ContentLength != int64(len(body)) || resp.Header.Get("Docker-Content-Digest") != d {
		t.Fatalf("HEAD by tag: %d %d %v", resp.StatusCode, resp.ContentLength, resp.Header)
	}
	for _, desc := range append([]descriptor{*m.Config}, m.Layers...) {
		resp, _ := g.do(http.MethodHead, "/v2/apps/team/app/blobs/"+desc.Digest, nil)
		if resp.StatusCode != http.StatusOK || resp.ContentLength != desc.Size || resp.Header.Get("Docker-Content-Digest") != desc.Digest {
			t.Fatalf("HEAD %s: %d %d", desc.Digest, resp.StatusCode, resp.ContentLength)
		}
		resp, text := g.do(http.MethodGet, "/v2/apps/team/app/blobs/"+desc.Digest, nil)
		if resp.StatusCode != http.StatusOK || digestOf([]byte(text)) != desc.Digest {
			t.Fatalf("GET %s: %d", desc.Digest, resp.StatusCode)
		}
	}
	// A layer is the repo's, whatever image pushed it (Plan S ruling S1):
	// another image of the repo sees it; another repo does not.
	resp, _ = g.do(http.MethodHead, "/v2/apps/other/blobs/"+m.Layers[0].Digest, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("another image of the repo: %d", resp.StatusCode)
	}
	resp, text = g.do(http.MethodGet, "/v2/secret/app/blobs/"+m.Layers[0].Digest, nil)
	g.want(resp, text, http.StatusNotFound, CodeBlobUnknown)
	// The image is as reachable bare, as the default repo (Plan S ruling
	// S22), and its Locations then carry no repo.
	resp, text = g.do(http.MethodGet, "/bare/v2/team/app/manifests/v1", nil)
	g.want(resp, text, http.StatusOK, "")
	resp, _ = g.do(http.MethodPost, "/bare/v2/team/app/blobs/uploads/", nil)
	if !strings.HasPrefix(resp.Header.Get("Location"), "/v2/team/app/blobs/uploads/") {
		t.Fatalf("a bare Location: %q", resp.Header.Get("Location"))
	}
	g.wantAudit(
		"publish ok blobs/sha256/"+strings.TrimPrefix(m.Config.Digest, "sha256:"),
		"publish ok blobs/sha256/"+strings.TrimPrefix(m.Layers[0].Digest, "sha256:"),
		"publish ok blobs/sha256/"+strings.TrimPrefix(m.Layers[1].Digest, "sha256:"),
		"publish ok manifests/team/app/-/sha256/"+strings.TrimPrefix(d, "sha256:"),
		"tag.set ok team/app",
	)
	if n := g.uploads("published"); n != 4 {
		t.Fatalf("%d published", n)
	}
}

// A monolithic push (POST ?digest= with the bytes, as oras, helm, crane and
// BuildKit send a layer after their POST, and the conformance suite in
// one): 201; the same bytes again, 201, identical; other bytes under the
// digest, DIGEST_INVALID, audited; a sha512 digest, DIGEST_INVALID (Plan S
// ruling S29).
func TestHostedMonolithicPush(t *testing.T) {
	g := newHostedRig(t)
	body := "a whole blob"
	d := digestOf([]byte(body))
	for range 2 {
		resp, text := g.do(http.MethodPost, "/v2/apps/app/blobs/uploads/?digest="+d, strings.NewReader(body), "Content-Type", "application/octet-stream")
		g.want(resp, text, http.StatusCreated, "")
		if resp.Header.Get("Location") != "/v2/apps/app/blobs/"+d || resp.Header.Get("Docker-Content-Digest") != d {
			t.Fatalf("%v", resp.Header)
		}
	}
	resp, text := g.do(http.MethodPost, "/v2/apps/app/blobs/uploads/?digest="+d, strings.NewReader("other bytes"))
	g.want(resp, text, http.StatusBadRequest, CodeDigestInvalid)
	resp, text = g.do(http.MethodPost, "/v2/apps/app/blobs/uploads/?digest=sha512:"+strings.Repeat("ab", 64), strings.NewReader(body))
	g.want(resp, text, http.StatusBadRequest, CodeDigestInvalid)
	if !strings.Contains(text, "only sha256") {
		t.Fatalf("sha512: %s", text)
	}
	if g.uploads("identical") != 1 || g.uploads("refused") != 2 {
		t.Fatalf("identical %d refused %d", g.uploads("identical"), g.uploads("refused"))
	}
}

// A session in chunks (the conformance suite's): each PATCH at the offset
// its Content-Range says, answered 202 with the Range held; a chunk out of
// order or sent again, 416 with that Range; the session's status on its
// first Location, 204 with its Range; the final PUT with the last chunk.
func TestHostedChunkedUpload(t *testing.T) {
	g := newHostedRig(t)
	resp, text := g.do(http.MethodPost, "/v2/apps/app/blobs/uploads/", nil)
	g.want(resp, text, http.StatusAccepted, "")
	first := resp.Header.Get("Location")
	id := resp.Header.Get("Docker-Upload-UUID")
	if resp.Header.Get("Range") != "0-0" || !strings.HasSuffix(first, "/"+id) {
		t.Fatalf("POST: %v", resp.Header)
	}
	patch := func(loc, rng, body string) (*http.Response, string) {
		return g.do(http.MethodPatch, loc, strings.NewReader(body), "Content-Range", rng, "Content-Type", "application/octet-stream")
	}
	resp, text = patch(first, "0-4", "01234")
	g.want(resp, text, http.StatusAccepted, "")
	if resp.Header.Get("Range") != "0-4" {
		t.Fatalf("Range %q", resp.Header.Get("Range"))
	}
	for _, c := range []struct{ rng, body string }{{"0-4", "01234"}, {"6-9", "6789"}, {"bytes=5-9", "56789"}} {
		resp, text = patch(first, c.rng, c.body)
		g.want(resp, text, http.StatusRequestedRangeNotSatisfiable, CodeBlobUploadInvalid)
	}
	if resp.Header.Get("Range") != "" {
		// the malformed one names no Range
		t.Fatalf("Range on a malformed Content-Range: %q", resp.Header.Get("Range"))
	}
	resp, text = patch(first, "6-9", "6789")
	g.want(resp, text, http.StatusRequestedRangeNotSatisfiable, CodeBlobUploadInvalid)
	if resp.Header.Get("Range") != "0-4" {
		t.Fatalf("the 416's Range %q", resp.Header.Get("Range"))
	}
	resp, text = g.do(http.MethodGet, first, nil)
	g.want(resp, text, http.StatusNoContent, "")
	if resp.Header.Get("Range") != "0-4" || resp.Header.Get("Docker-Upload-UUID") != id {
		t.Fatalf("status: %v", resp.Header)
	}
	resp, text = g.do(http.MethodPatch, first, strings.NewReader("567"), "Content-Range", "5-8")
	g.want(resp, text, http.StatusBadRequest, CodeBlobUploadInvalid)
	all := "0123456789"
	resp, text = g.do(http.MethodPut, first+"?digest="+digestOf([]byte(all)), strings.NewReader("56789"), "Content-Range", "5-9")
	g.want(resp, text, http.StatusCreated, "")
	resp, text = g.do(http.MethodGet, "/v2/apps/app/blobs/"+digestOf([]byte(all)), nil)
	if text != all {
		t.Fatalf("the blob: %q", text)
	}
	resp, text = g.do(http.MethodGet, first, nil)
	g.want(resp, text, http.StatusNotFound, CodeBlobUploadUnknown)
}

// A session is its owner's (Plan S ruling S4): another principal, even one
// that may write, is told it does not exist; a DELETE cancels it (204) and
// its Location is then unknown. Ids that could not be one are unknown.
func TestHostedUploadSessionsAreOwned(t *testing.T) {
	g := newHostedRig(t)
	resp, _ := g.do(http.MethodPost, "/v2/apps/app/blobs/uploads/", nil)
	loc := resp.Header.Get("Location")
	for _, m := range []string{http.MethodGet, http.MethodPatch, http.MethodPut, http.MethodDelete} {
		resp, text := g.do(m, loc+"?digest="+digestOf(nil), strings.NewReader("x"), "X-Test-Caller", "writer")
		g.want(resp, text, http.StatusNotFound, CodeBlobUploadUnknown)
	}
	resp, text := g.do(http.MethodDelete, loc, nil)
	g.want(resp, text, http.StatusNoContent, "")
	resp, text = g.do(http.MethodGet, loc, nil)
	g.want(resp, text, http.StatusNotFound, CodeBlobUploadUnknown)
	for _, id := range []string{"ZZZ", strings.Repeat("a", 65), "..", "x.y"} {
		resp, text := g.do(http.MethodGet, "/v2/apps/app/blobs/uploads/"+id, nil)
		g.want(resp, text, http.StatusNotFound, CodeBlobUploadUnknown)
	}
	// Sessions go when their files go.
	left, _ := os.ReadDir(filepath.Join(g.fs.Root(), "tmp"))
	if len(left) != 0 {
		t.Fatalf("tmp/ holds %d files", len(left))
	}
}

// A mount (hosted spec §8.4): from a repo the caller may read that holds
// the layer, 201 without a copy; from one it may not read, or that does not
// hold it, 202 and a session, which the client then uploads through; no
// from, 202 (nothing is mounted automatically). A mount of a layer the
// repo holds already is 201.
func TestHostedCrossRepoMount(t *testing.T) {
	g := newHostedRig(t)
	layer := "a layer of secret"
	d := digestOf([]byte(layer))
	resp, text := g.do(http.MethodPost, "/v2/secret/app/blobs/uploads/?digest="+d, strings.NewReader(layer))
	g.want(resp, text, http.StatusCreated, "")
	resp, text = g.do(http.MethodPost, "/v2/apps/app/blobs/uploads/?mount="+d+"&from=secret/app", nil, "X-Test-Caller", "writer")
	g.want(resp, text, http.StatusAccepted, "")
	if resp.Header.Get("Docker-Upload-UUID") == "" {
		t.Fatal("no session after a refused mount")
	}
	resp, text = g.do(http.MethodPost, "/v2/apps/app/blobs/uploads/?mount="+d, nil)
	g.want(resp, text, http.StatusAccepted, "")
	resp, text = g.do(http.MethodPost, "/v2/apps/app/blobs/uploads/?mount="+digestOf([]byte("nothing"))+"&from=secret/app", nil)
	g.want(resp, text, http.StatusAccepted, "")
	g.audit.take()
	resp, text = g.do(http.MethodPost, "/v2/apps/app/blobs/uploads/?mount="+d+"&from=secret/app", nil)
	g.want(resp, text, http.StatusCreated, "")
	if resp.Header.Get("Location") != "/v2/apps/app/blobs/"+d {
		t.Fatalf("Location %q", resp.Header.Get("Location"))
	}
	g.wantAudit("publish ok blobs/sha256/" + strings.TrimPrefix(d, "sha256:"))
	resp, text = g.do(http.MethodPost, "/v2/apps/other/blobs/uploads/?mount="+d+"&from=apps/app", nil)
	g.want(resp, text, http.StatusCreated, "")
	resp, text = g.do(http.MethodPost, "/v2/apps/app/blobs/uploads/?mount=sha256:nothex&from=secret/app", nil)
	g.want(resp, text, http.StatusBadRequest, CodeDigestInvalid)
}

// A manifest refers to what the repo holds (Plan S rulings S8, S43): a
// config or layer it does not hold is MANIFEST_BLOB_UNKNOWN, a child
// manifest the image does not hold MANIFEST_UNKNOWN, both 400 and audited;
// a body that is no manifest MANIFEST_INVALID; one past 4 MiB 413 before it
// is read; a PUT by digest of other bytes DIGEST_INVALID.
func TestHostedManifestRefusals(t *testing.T) {
	g := newHostedRig(t)
	m := g.image("app", "a", 1)
	missing := m
	missing.Layers = append([]descriptor{}, m.Layers...)
	missing.Layers = append(missing.Layers, descriptor{MediaType: "application/vnd.oci.image.layer.v1.tar+gzip", Digest: digestOf([]byte("absent")), Size: 6})
	g.audit.take()
	resp, text := g.putManifest("app", "v1", missing)
	g.want(resp, text, http.StatusBadRequest, CodeManifestBlobUnknown)
	child := manifestDoc{SchemaVersion: 2, MediaType: MediaTypeImageIndex, Manifests: []descriptor{
		{MediaType: MediaTypeImageManifest, Digest: digestOf(m.bytes()), Size: int64(len(m.bytes())), Platform: map[string]string{"os": "linux", "architecture": "amd64"}}}}
	resp, text = g.putManifest("app", "v1", child)
	g.want(resp, text, http.StatusBadRequest, CodeManifestUnknown)
	resp, text = g.do(http.MethodPut, "/v2/apps/app/manifests/v1", strings.NewReader("{not json"), "Content-Type", MediaTypeImageManifest)
	g.want(resp, text, http.StatusBadRequest, CodeManifestInvalid)
	resp, text = g.do(http.MethodPut, "/v2/apps/app/manifests/v1", io.LimitReader(zeros{}, MaxManifest+1), "Content-Type", MediaTypeImageManifest)
	g.want(resp, text, http.StatusRequestEntityTooLarge, CodeManifestInvalid)
	resp, text = g.putManifest("app", digestOf([]byte("other")), m)
	g.want(resp, text, http.StatusBadRequest, CodeDigestInvalid)
	resp, text = g.putManifest("app", "-bad", m)
	g.want(resp, text, http.StatusBadRequest, CodeManifestInvalid)
	resp, text = g.putManifest("App", "v1", m)
	g.want(resp, text, http.StatusBadRequest, CodeNameInvalid)
	got := g.audit.take()
	if len(got) != 7 {
		t.Fatalf("%d refusals audited:\n%s", len(got), strings.Join(got, "\n"))
	}
	for _, line := range got {
		if !strings.HasPrefix(line, "publish refused ") {
			t.Fatalf("%q", line)
		}
	}
	// The index once its child is there; by digest first, as buildx and
	// skopeo push.
	g.mustPut("app", digestOf(m.bytes()), m)
	g.mustPut("app", "v1", child)
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = ' '
	}
	return len(p), nil
}

// An immutable tag (hosted spec §8.4, Plan S ruling S10): moved to another
// digest, 409 DENIED "tag v1 is immutable", audited; the same digest again,
// 201 (docker, helm and skopeo PUT it again); deleted by a client, 409
// (ruling S27).
func TestHostedImmutableTags(t *testing.T) {
	g := newHostedRig(t, func(r *config.Repo) {
		r.ImmutableTags = &config.Pattern{Source: "v[0-9]+", RE: regexp.MustCompile(`^v[0-9]+$`)}
	})
	m1 := g.image("app", "one", 1)
	m2 := g.image("app", "two", 1)
	g.mustPut("app", "v1", m1)
	g.mustPut("app", "v1", m1)
	resp, text := g.putManifest("app", "v1", m2)
	g.want(resp, text, http.StatusConflict, CodeDenied)
	if !strings.Contains(text, "tag v1 is immutable (immutable_tags)") {
		t.Fatalf("%s", text)
	}
	g.mustPut("app", "latest", m2)
	g.mustPut("app", "latest", m1)
	resp, text = g.do(http.MethodDelete, "/v2/apps/app/manifests/v1", nil)
	g.want(resp, text, http.StatusConflict, CodeDenied)
}

// Referrers (OCI 1.1, Plan S ruling S15): a manifest with a subject is
// answered with OCI-Subject, and listed under its subject's digest with its
// artifactType, size and annotations; ?artifactType= filters, and says so;
// a digest nothing refers to is an empty index; a subject need not be in
// the image.
func TestHostedReferrers(t *testing.T) {
	g := newHostedRig(t)
	img := g.image("app", "img", 1)
	subject := g.mustPut("app", "v1", img)
	empty := "{}"
	emptyD := g.pushBlob("app", empty)
	sig := manifestDoc{SchemaVersion: 2, MediaType: MediaTypeImageManifest, ArtifactType: "application/vnd.dev.sigstore.bundle.v0.3+json",
		Config:      &descriptor{MediaType: "application/vnd.oci.empty.v1+json", Digest: emptyD, Size: 2},
		Layers:      []descriptor{{MediaType: "application/vnd.oci.empty.v1+json", Digest: emptyD, Size: 2}},
		Subject:     &descriptor{MediaType: MediaTypeImageManifest, Digest: subject, Size: int64(len(img.bytes()))},
		Annotations: map[string]string{"org.opencontainers.image.created": "2026-09-28T00:00:00Z"}}
	resp, text := g.putManifest("app", digestOf(sig.bytes()), sig)
	g.want(resp, text, http.StatusCreated, "")
	if resp.Header.Get("OCI-Subject") != subject {
		t.Fatalf("OCI-Subject %q", resp.Header.Get("OCI-Subject"))
	}
	sbom := sig
	sbom.ArtifactType = "application/spdx+json"
	g.mustPut("app", digestOf(sbom.bytes()), sbom)

	var idx struct {
		SchemaVersion int
		MediaType     string
		Manifests     []descriptor
	}
	resp, text = g.do(http.MethodGet, "/v2/apps/app/referrers/"+subject, nil)
	g.want(resp, text, http.StatusOK, "")
	if err := json.Unmarshal([]byte(text), &idx); err != nil || len(idx.Manifests) != 2 || idx.MediaType != MediaTypeImageIndex ||
		resp.Header.Get("Content-Type") != MediaTypeImageIndex || resp.Header.Get("OCI-Filters-Applied") != "" {
		t.Fatalf("%v %s", resp.Header, text)
	}
	resp, text = g.do(http.MethodGet, "/v2/apps/app/referrers/"+subject+"?artifactType=application/spdx%2Bjson", nil)
	g.want(resp, text, http.StatusOK, "")
	idx.Manifests = nil
	_ = json.Unmarshal([]byte(text), &idx)
	if len(idx.Manifests) != 1 || idx.Manifests[0].ArtifactType != "application/spdx+json" || idx.Manifests[0].Digest != digestOf(sbom.bytes()) ||
		idx.Manifests[0].Size != int64(len(sbom.bytes())) || idx.Manifests[0].Annotations["org.opencontainers.image.created"] == "" ||
		resp.Header.Get("OCI-Filters-Applied") != "artifactType" {
		t.Fatalf("filtered: %v %s", resp.Header, text)
	}
	resp, text = g.do(http.MethodGet, "/v2/apps/nothing/referrers/"+digestOf([]byte("x")), nil)
	g.want(resp, text, http.StatusOK, "")
	if !strings.Contains(text, `"manifests":[]`) {
		t.Fatalf("empty: %s", text)
	}
	resp, text = g.do(http.MethodGet, "/v2/apps/app/referrers/sha256:XYZ", nil)
	g.want(resp, text, http.StatusBadRequest, CodeDigestInvalid)
	resp, text = g.do(http.MethodGet, "/v2/apps/app/referrers/"+subject+"?artifactType=%3Cscript%3E", nil)
	g.want(resp, text, http.StatusBadRequest, CodeUnsupported)
}

// tags/list (Plan S ruling S16): every tag in byte order without n; n and
// last page it, with a Link to the next page on the path the client used;
// an image with nothing is NAME_UNKNOWN. _catalog lists the repo's images
// on its own listener (here, the bare route).
func TestHostedTagsList(t *testing.T) {
	g := newHostedRig(t)
	m := g.image("team/app", "x", 1)
	for _, tag := range []string{"b", "a", "C", "c10", "c9"} {
		g.mustPut("team/app", tag, m)
	}
	list := func(q string) ([]string, *http.Response) {
		t.Helper()
		resp, text := g.do(http.MethodGet, "/v2/apps/team/app/tags/list"+q, nil)
		g.want(resp, text, http.StatusOK, "")
		var doc struct {
			Name string
			Tags []string
		}
		if err := json.Unmarshal([]byte(text), &doc); err != nil || doc.Name != "apps/team/app" || doc.Tags == nil {
			t.Fatalf("%s: %v", text, err)
		}
		return doc.Tags, resp
	}
	if tags, resp := list(""); strings.Join(tags, ",") != "C,a,b,c10,c9" || resp.Header.Get("Link") != "" {
		t.Fatalf("all: %v", tags)
	}
	tags, resp := list("?n=2")
	if strings.Join(tags, ",") != "C,a" || resp.Header.Get("Link") != `</v2/apps/team/app/tags/list?last=a&n=2>; rel="next"` {
		t.Fatalf("n=2: %v %q", tags, resp.Header.Get("Link"))
	}
	if tags, resp := list("?n=2&last=b"); strings.Join(tags, ",") != "c10,c9" || resp.Header.Get("Link") != "" {
		t.Fatalf("the last page: %v %q", tags, resp.Header.Get("Link"))
	}
	if tags, _ := list("?n=0"); len(tags) != 0 {
		t.Fatalf("n=0: %v", tags)
	}
	resp, text := g.do(http.MethodGet, "/v2/apps/nothing/tags/list", nil)
	g.want(resp, text, http.StatusNotFound, CodeNameUnknown)
	resp, text = g.do(http.MethodGet, "/v2/apps/team/app/tags/list?n=x", nil)
	g.want(resp, text, http.StatusBadRequest, CodeUnsupported)

	g.mustPut("zzz", "v1", g.image("zzz", "y", 1))
	resp, text = g.do(http.MethodGet, "/bare/v2/_catalog", nil)
	g.want(resp, text, http.StatusOK, "")
	if text != `{"repositories":["team/app","zzz"]}` {
		t.Fatalf("catalog %s", text)
	}
	resp, text = g.do(http.MethodGet, "/bare/v2/_catalog?n=1", nil)
	if text != `{"repositories":["team/app"]}` || resp.Header.Get("Link") != `</v2/_catalog?last=team%2Fapp&n=1>; rel="next"` {
		t.Fatalf("catalog page: %s %q", text, resp.Header.Get("Link"))
	}
}

// Pulls by tag and pushes work while the index is being built (Plan S
// ruling S7), from the records; what reads the index (tags/list, _catalog,
// referrers, a delete by digest) answers 503 with Retry-After.
func TestHostedWhileTheIndexIsNotReady(t *testing.T) {
	g := newHostedRig(t)
	m := g.image("app", "x", 1)
	d := g.mustPut("app", "v1", m)
	g.ix.unready.Store(true)
	resp, text := g.do(http.MethodGet, "/v2/apps/app/manifests/v1", nil)
	g.want(resp, text, http.StatusOK, "")
	g.mustPut("app", "v2", g.image("app", "y", 1))
	for _, p := range []string{"/v2/apps/app/tags/list", "/v2/apps/app/referrers/" + d, "/bare/v2/_catalog"} {
		resp, text := g.do(http.MethodGet, p, nil)
		g.want(resp, text, http.StatusServiceUnavailable, CodeUnavailable)
		if resp.Header.Get("Retry-After") == "" {
			t.Fatalf("%s: no Retry-After", p)
		}
	}
	resp, text = g.do(http.MethodDelete, "/v2/apps/app/manifests/"+d, nil)
	g.want(resp, text, http.StatusServiceUnavailable, CodeUnavailable)
}

// Deletes (Plan S rulings S14, S28): a tag, 202, and the manifest stays by
// digest; a manifest by digest, 202, with its tags, and it is gone; a tag
// or a manifest that is not there, 404 MANIFEST_UNKNOWN; a layer, 405
// UNSUPPORTED, audited.
func TestHostedDeletes(t *testing.T) {
	g := newHostedRig(t)
	m := g.image("app", "x", 1)
	d := g.mustPut("app", "v1", m)
	g.mustPut("app", "v2", m)
	g.audit.take()
	resp, text := g.do(http.MethodDelete, "/v2/apps/app/manifests/v1", nil)
	g.want(resp, text, http.StatusAccepted, "")
	resp, text = g.do(http.MethodGet, "/v2/apps/app/manifests/v1", nil)
	g.want(resp, text, http.StatusNotFound, CodeManifestUnknown)
	resp, text = g.do(http.MethodGet, "/v2/apps/app/manifests/"+d, nil)
	g.want(resp, text, http.StatusOK, "")
	resp, text = g.do(http.MethodDelete, "/v2/apps/app/manifests/v1", nil)
	g.want(resp, text, http.StatusNotFound, CodeManifestUnknown)
	resp, text = g.do(http.MethodDelete, "/v2/apps/app/manifests/"+d, nil)
	g.want(resp, text, http.StatusAccepted, "")
	for _, ref := range []string{d, "v2"} {
		resp, text = g.do(http.MethodGet, "/v2/apps/app/manifests/"+ref, nil)
		g.want(resp, text, http.StatusNotFound, CodeManifestUnknown)
	}
	resp, text = g.do(http.MethodDelete, "/v2/apps/app/manifests/"+d, nil)
	g.want(resp, text, http.StatusNotFound, CodeManifestUnknown)
	resp, text = g.do(http.MethodDelete, "/v2/apps/app/blobs/"+m.Layers[0].Digest, nil)
	g.want(resp, text, http.StatusMethodNotAllowed, CodeUnsupported)
	g.wantAudit("tag.delete ok app", "tag.delete ok app",
		"delete ok manifests/app/-/sha256/"+strings.TrimPrefix(d, "sha256:")+": delete",
		"delete refused blobs/sha256/"+strings.TrimPrefix(m.Layers[0].Digest, "sha256:")+": layer")
	// A manifest pushed again after its delete (no tombstone, ruling S2).
	g.mustPut("app", "v1", m)
}

// Writes need someone (hosted spec §6.1): anonymous is 401 with the Basic
// challenge, before the body. A read-only repo refuses every write 405
// UNSUPPORTED, audited; its reads go on.
func TestHostedWriteRefusals(t *testing.T) {
	g := newHostedRig(t)
	resp, text := g.do(http.MethodPost, "/v2/apps/app/blobs/uploads/", nil, "X-Test-Caller", "anonymous")
	g.want(resp, text, http.StatusUnauthorized, CodeUnauthorized)
	if resp.Header.Get("WWW-Authenticate") != `Basic realm="KissMirror"` {
		t.Fatalf("challenge %q", resp.Header.Get("WWW-Authenticate"))
	}
	d := g.mustPut("app", "v1", g.image("app", "x", 1))
	g.repo.ReadOnly = true
	g.audit.take()
	for _, c := range []struct{ method, path string }{
		{http.MethodPost, "/v2/apps/app/blobs/uploads/"},
		{http.MethodPut, "/v2/apps/app/manifests/v2"},
		{http.MethodDelete, "/v2/apps/app/manifests/v1"},
	} {
		resp, text := g.do(c.method, c.path, strings.NewReader("{}"), "Content-Type", MediaTypeImageManifest)
		g.want(resp, text, http.StatusMethodNotAllowed, CodeUnsupported)
	}
	if got := g.audit.take(); len(got) != 3 {
		t.Fatalf("audited %v", got)
	}
	resp, text = g.do(http.MethodGet, "/v2/apps/app/manifests/"+d, nil)
	g.want(resp, text, http.StatusOK, "")
}

// Bounds (Plan S ruling S4): 64 sessions for one principal, then 429
// TOOMANYREQUESTS with Retry-After; a session held to max_upload, 413
// SIZE_INVALID, as a monolithic push is, before its body is read when it
// says its length.
func TestHostedUploadBounds(t *testing.T) {
	g := newHostedRig(t, func(r *config.Repo) { r.MaxUpload = 1000 })
	for range 64 {
		resp, text := g.do(http.MethodPost, "/v2/apps/app/blobs/uploads/", nil, "X-Test-Caller", "writer")
		g.want(resp, text, http.StatusAccepted, "")
	}
	resp, text := g.do(http.MethodPost, "/v2/apps/app/blobs/uploads/", nil, "X-Test-Caller", "writer")
	g.want(resp, text, http.StatusTooManyRequests, CodeTooManyRequests)
	if resp.Header.Get("Retry-After") == "" {
		t.Fatal("no Retry-After")
	}
	resp, _ = g.do(http.MethodPost, "/v2/apps/app/blobs/uploads/", nil)
	loc := resp.Header.Get("Location")
	resp, text = g.do(http.MethodPatch, loc, strings.NewReader(strings.Repeat("x", 600)))
	g.want(resp, text, http.StatusAccepted, "")
	resp, text = g.do(http.MethodPatch, loc, strings.NewReader(strings.Repeat("x", 600)))
	g.want(resp, text, http.StatusRequestEntityTooLarge, CodeSizeInvalid)
	resp, text = g.do(http.MethodGet, loc, nil)
	g.want(resp, text, http.StatusNotFound, CodeBlobUploadUnknown)
	big := strings.Repeat("y", 1001)
	resp, text = g.do(http.MethodPost, "/v2/apps/app/blobs/uploads/?digest="+digestOf([]byte(big)), strings.NewReader(big))
	g.want(resp, text, http.StatusRequestEntityTooLarge, CodeSizeInvalid)
}

// BuildKit's registry cache with image-manifest=false is an index of its
// layers and its cache config, none a manifest (Plan S ruling S43): each
// must be a blob of the repo, and the blob collection keeps them.
func TestHostedBuildKitCacheIndex(t *testing.T) {
	g := newHostedRig(t)
	cfg := g.pushBlob("cache", `{"layers":[]}`)
	layer := g.pushBlob("cache", "cached layer")
	idx := manifestDoc{SchemaVersion: 2, MediaType: MediaTypeImageIndex, Manifests: []descriptor{
		{MediaType: "application/vnd.oci.image.layer.v1.tar+gzip", Digest: layer, Size: 12},
		{MediaType: "application/vnd.buildkit.cacheconfig.v0", Digest: cfg, Size: 13},
	}}
	g.mustPut("cache", "buildcache", idx)
	missing := idx
	missing.Manifests = append([]descriptor{{MediaType: "application/vnd.oci.image.layer.v1.tar+gzip", Digest: digestOf([]byte("gone")), Size: 4}}, idx.Manifests...)
	resp, text := g.putManifest("cache", "buildcache2", missing)
	g.want(resp, text, http.StatusBadRequest, CodeManifestBlobUnknown)
}

// A pushed name is the distribution grammar's (Plan S ruling S9): the
// refusals are NAME_INVALID, audited for a write.
func TestHostedNames(t *testing.T) {
	g := newHostedRig(t)
	for _, name := range []string{"App", "a//b", "a/b.json", "-a"} {
		resp, text := g.do(http.MethodPost, "/v2/apps/"+name+"/blobs/uploads/", nil)
		g.want(resp, text, http.StatusBadRequest, CodeNameInvalid)
		resp, text = g.do(http.MethodGet, "/v2/apps/"+name+"/tags/list", nil)
		g.want(resp, text, http.StatusBadRequest, CodeNameInvalid)
	}
	if got := g.audit.take(); len(got) != 4 {
		t.Fatalf("%v", got)
	}
}

// The routes of a hosted repo read the upload endpoints from the end, as
// every other: an image may be called blobs or uploads.
func TestParseHostedRoute(t *testing.T) {
	for path, want := range map[string]route{
		"/v2/a/blobs/uploads/":                 {kind: kindUpload, name: "a"},
		"/v2/a/blobs/uploads":                  {kind: kindUpload, name: "a"},
		"/v2/a/b/blobs/uploads/123":            {kind: kindUpload, name: "a/b", ref: "123"},
		"/v2/blobs/uploads/blobs/uploads/x":    {kind: kindUpload, name: "blobs/uploads", ref: "x"},
		"/v2/uploads/blobs/sha256:ab":          {kind: kindBlob, name: "uploads", ref: "sha256:ab"},
		"/v2/a/blobs/uploads/manifests/latest": {kind: kindManifest, name: "a/blobs/uploads", ref: "latest"},
		"/v2/":                                 {kind: kindProbe},
		"/v2/_catalog":                         {kind: kindCatalog},
	} {
		got, ok := parseHostedRoute(path)
		if !ok || got != want {
			t.Errorf("%s: %+v %v, want %+v", path, got, ok, want)
		}
	}
	for _, path := range []string{"/v3/a/blobs/uploads/", "/v2/blobs/uploads/", "/v2/a/b"} {
		if got, ok := parseHostedRoute(path); ok && got.kind == kindUpload && got.name == "" {
			t.Errorf("%s: %+v", path, got)
		} else if ok && path == "/v2/a/b" {
			t.Errorf("%s: %+v", path, got)
		}
	}
}

// The oci format and the hosted package read a digest the same way (Plan S
// ruling S44): each refuses what the other refuses, over the conformance
// suite's digests and the respellings of Plan Q's lesson.
func TestDigestParsersAgree(t *testing.T) {
	hexd := strings.Repeat("ab", 32)
	for _, d := range []string{
		"sha256:" + hexd, "sha256:" + strings.ToUpper(hexd), "SHA256:" + hexd, "sha512:" + strings.Repeat("ab", 64),
		"sha256:" + hexd[:63], "sha256:" + hexd + "0", " sha256:" + hexd, "sha256:" + hexd + "\n", "sha256", "", ":" + hexd,
		"sha256+b64:" + hexd, "sha256:" + strings.Repeat("g", 64), "sha256::" + hexd, "blake3:" + hexd,
	} {
		_, e1 := ParseDigest(d)
		_, e2 := hosted.ParseOCIDigest(d)
		if (e1 == nil) != (e2 == nil) {
			t.Errorf("%q: oci %v, hosted %v", d, e1, e2)
		}
	}
}

// Every answer is counted once, with the repo's name.
func TestHostedAnswersAreRecorded(t *testing.T) {
	g := newHostedRig(t)
	g.pushBlob("app", "x")
	var b bytes.Buffer
	g.reg.WriteText(&b)
	if !strings.Contains(b.String(), `repo="apps"`) {
		t.Fatalf("nothing recorded for apps:\n%s", b.String())
	}
}

// The probe of a repo reached by its prefix (/v2/<repo>/) answers 200 {}.
func TestHostedProbe(t *testing.T) {
	g := newHostedRig(t)
	resp, text := g.do(http.MethodGet, "/v2/apps/", nil)
	if resp.StatusCode != http.StatusOK || text != "{}" || resp.Header.Get(apiVersionHeader) != apiVersion {
		t.Fatalf("%d %q", resp.StatusCode, text)
	}
}

// An unknown route is a 404 in the registry's words.
func TestHostedUnknownRoutes(t *testing.T) {
	g := newHostedRig(t)
	for _, p := range []string{"/v2/apps/a", "/v2/apps/a/tags/x", "/v2/apps/a/other/x"} {
		resp, text := g.do(http.MethodGet, p, nil)
		g.want(resp, text, http.StatusNotFound, CodeNameUnknown)
	}
	resp, text := g.do(http.MethodPost, "/v2/apps/a/manifests/v1", nil)
	g.want(resp, text, http.StatusMethodNotAllowed, CodeUnsupported)
	if resp.Header.Get("Allow") == "" {
		t.Fatal("no Allow")
	}
}

// A format built without the hosted service answers 503 for a hosted repo.
func TestHostedWithoutTheService(t *testing.T) {
	f := newFormat(&fakeEngine{})
	h := f.Handler(&config.Repo{Name: "apps", Type: config.TypeHosted, Format: config.FormatOCI})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v2/app/tags/list", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("%d", rec.Code)
	}
}

// A client told a layer is there keeps it from the blob collection (Plan S
// ruling S33): a HEAD stamps it as the engine stamps a GET, and so do the
// same bytes pushed again and a mount of a layer the repo holds already.
func TestHostedBlobUseIsStamped(t *testing.T) {
	g := newHostedRig(t)
	d := g.pushBlob("app", "a layer")
	id := store.ID{Repo: "apps", Upstream: store.HostedUpstream, Key: hosted.OCIBlobKey(strings.TrimPrefix(d, "sha256:"))}
	for _, c := range []struct {
		what         string
		method, path string
		body         string
		status       int
	}{
		{"a HEAD", http.MethodHead, "/v2/apps/other/blobs/" + d, "", http.StatusOK},
		{"the same bytes again", http.MethodPost, "/v2/apps/app/blobs/uploads/?digest=" + d, "a layer", http.StatusCreated},
		{"a mount of a layer held", http.MethodPost, "/v2/apps/app/blobs/uploads/?mount=" + d + "&from=apps/other", "", http.StatusCreated},
	} {
		g.eng.Stamps().Drain()
		resp, text := g.do(c.method, c.path, strings.NewReader(c.body))
		g.want(resp, text, c.status, "")
		if g.eng.Stamps().Peek(id).IsZero() {
			t.Errorf("%s left no access stamp", c.what)
		}
	}
}
