package oci

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/hosted"
)

// A new tag past an image's bound is 400 DENIED, in words the client
// prints (Plan S ruling S84, review 1 I4).
func TestTooManyTagsIsDenied(t *testing.T) {
	g := newHostedRig(t)
	h := g.f.Handler(g.repo).(*hostedHandler)
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPut, "/v2/app/manifests/t", nil)
	h.hostedFail(w, r, fmt.Errorf("%w: app holds 10000 tags", hosted.ErrOCITooManyTags))
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `"DENIED"`) || strings.Contains(w.Body.String(), "hosted:") {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
}

// The referrers API answers pages of about 4 MiB, a Link naming the next
// by ?last= (Plan S rulings S82, S100; review 1 I2): 300 signatures of 15
// KiB of annotations take two pages, which list each once.
func TestHostedReferrersPage(t *testing.T) {
	g := newHostedRig(t)
	img := g.image("app", "img", 1)
	subject := g.mustPut("app", "v1", img)
	emptyD := g.pushBlob("app", "{}")
	for i := 0; i < 300; i++ {
		sig := manifestDoc{SchemaVersion: 2, MediaType: MediaTypeImageManifest, ArtifactType: "application/vnd.example.sig",
			Config:      &descriptor{MediaType: "application/vnd.oci.empty.v1+json", Digest: emptyD, Size: 2},
			Layers:      []descriptor{{MediaType: "application/vnd.oci.empty.v1+json", Digest: emptyD, Size: 2}},
			Subject:     &descriptor{MediaType: MediaTypeImageManifest, Digest: subject, Size: int64(len(img.bytes()))},
			Annotations: map[string]string{"n": strconv.Itoa(i), "note": strings.Repeat("x", 15<<10)}}
		g.mustPut("app", digestOf(sig.bytes()), sig)
	}
	seen := map[string]bool{}
	path := "/v2/apps/app/referrers/" + subject + "?artifactType=application/vnd.example.sig"
	for pages := 1; ; pages++ {
		resp, text := g.do(http.MethodGet, path, nil)
		g.want(resp, text, http.StatusOK, "")
		var idx struct{ Manifests []descriptor }
		if err := json.Unmarshal([]byte(text), &idx); err != nil || len(text) > 5<<20 {
			t.Fatalf("page %d: %d bytes %v", pages, len(text), err)
		}
		for _, m := range idx.Manifests {
			if seen[m.Digest] {
				t.Fatalf("%s twice", m.Digest)
			}
			seen[m.Digest] = true
		}
		link := resp.Header.Get("Link")
		if link == "" {
			if pages != 2 {
				t.Fatalf("%d pages", pages)
			}
			break
		}
		next, ok := strings.CutPrefix(strings.TrimSuffix(link, `>; rel="next"`), "</v2/apps/app/referrers/"+subject+"?")
		if !ok || !strings.Contains(next, "artifactType=application%2Fvnd.example.sig") || !strings.Contains(next, "last=sha256%3A") {
			t.Fatalf("Link %q", link)
		}
		path = "/v2/apps/app/referrers/" + subject + "?" + next
	}
	if len(seen) != 300 {
		t.Fatalf("%d referrers", len(seen))
	}
	resp, text := g.do(http.MethodGet, "/v2/apps/app/referrers/"+subject+"?last=nope", nil)
	g.want(resp, text, http.StatusBadRequest, CodeUnsupported)
}

// An image name with a part of 251 to 255 bytes is NAME_INVALID at every
// endpoint, the write refused and audited, never a 500 or the store's words
// (Plan S ruling S83, review 1 I3).
func TestALongNamePartIsNameInvalid(t *testing.T) {
	g := newHostedRig(t)
	img := g.image("app", "img", 1)
	g.audit.take()
	long := strings.Repeat("a", 251)
	for _, c := range []struct{ method, path string }{
		{http.MethodPut, "/v2/apps/" + long + "/manifests/v1"},
		{http.MethodPost, "/v2/apps/" + long + "/blobs/uploads/"},
		{http.MethodDelete, "/v2/apps/" + long + "/manifests/v1"},
		{http.MethodGet, "/v2/apps/" + long + "/manifests/v1"},
		{http.MethodGet, "/v2/apps/x/" + long + "/tags/list"},
	} {
		resp, text := g.do(c.method, c.path, bytes.NewReader(img.bytes()), "Content-Type", MediaTypeImageManifest)
		g.want(resp, text, http.StatusBadRequest, CodeNameInvalid)
		if strings.Contains(text, "store") || strings.Contains(text, "hosted:") {
			t.Fatalf("%s %s: %s", c.method, c.path, text)
		}
	}
	if got := g.audit.take(); len(got) != 3 {
		t.Fatalf("audit %q", got)
	}
}

// A DELETE of a manifest by a reference that is no tag and no digest is
// answered as a GET is, 404 MANIFEST_UNKNOWN, and not audited: no tag of
// that spelling can exist (Plan S ruling S90, review 1 m4).
func TestDeleteByAnInvalidTagIsUnknown(t *testing.T) {
	g := newHostedRig(t)
	g.mustPut("app", "v1", g.image("app", "img", 1))
	g.audit.take()
	resp, text := g.do(http.MethodDelete, "/v2/apps/app/manifests/-bad", nil)
	g.want(resp, text, http.StatusNotFound, CodeManifestUnknown)
	g.wantAudit()
}

// What a client reads of a refusal carries no internal prefix and no
// message of the store or the index (Plan S ruling S92, review 1 m6).
func TestClientTextsAreTheClients(t *testing.T) {
	for in, want := range map[string]string{
		"hosted: invalid request: invalid digest: \"x\"":                                            "invalid digest: \"x\"",
		"hosted: invalid request: invalid manifest: hosted: invalid request: invalid digest: \"y\"": "invalid manifest: invalid digest: \"y\"",
		"hosted: tags 0 of app: store: invalid record key: \"apps/tags/…\"":                         "tags 0 of app",
		"hosted: index: database is locked":                                                         "the request could not be served",
		"hosted: tag v1 is immutable (immutable_tags)":                                              "tag v1 is immutable (immutable_tags)",
	} {
		if got := clientText(errors.New(in)); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
	g := newHostedRig(t)
	resp, text := g.do(http.MethodPut, "/v2/apps/app/manifests/sha256:XYZ", strings.NewReader("{}"), "Content-Type", MediaTypeImageManifest)
	g.want(resp, text, http.StatusBadRequest, CodeDigestInvalid)
	h := g.f.Handler(g.repo).(*hostedHandler)
	w := httptest.NewRecorder()
	h.hostedFail(w, httptest.NewRequest(http.MethodGet, "/v2/app/tags/list", nil), fmt.Errorf("%w: %w", hosted.ErrInvalid, errors.New("store: invalid key: \"x\"")))
	if strings.Contains(w.Body.String(), "store") || strings.Contains(w.Body.String(), "invalid request") {
		t.Fatalf("%s", w.Body.String())
	}
}

// _catalog answers pages of at most catalogPage names, n or no n, a Link
// naming the next, and never a 500 however many images a repo holds (Plan
// S ruling S95, review 1 m9).
func TestTheCatalogPages(t *testing.T) {
	defer func(n int) { catalogPage = n }(catalogPage)
	catalogPage = 2
	g := newHostedRig(t)
	img := g.image("x", "img", 1)
	var want []string
	for _, name := range []string{"e", "a", "d/x", "c", "b"} {
		for _, d := range []descriptor{*img.Config, img.Layers[0]} {
			resp, text := g.do(http.MethodPost, "/v2/apps/"+name+"/blobs/uploads/?mount="+d.Digest+"&from=apps/x", nil)
			g.want(resp, text, http.StatusCreated, "")
		}
		g.mustPut(name, "v1", img)
		want = append(want, name)
	}
	slices.Sort(want) // x holds layers only: no image
	for _, first := range []string{"/v2/apps/_catalog", "/v2/apps/_catalog?n=5"} {
		var got []string
		path := first
		for pages := 0; path != ""; pages++ {
			resp, text := g.do(http.MethodGet, path, nil)
			g.want(resp, text, http.StatusOK, "")
			var doc struct{ Repositories []string }
			if err := json.Unmarshal([]byte(text), &doc); err != nil || len(doc.Repositories) > 2 || pages > 4 {
				t.Fatalf("%s: %s %v", path, text, err)
			}
			got = append(got, doc.Repositories...)
			path = ""
			if link := resp.Header.Get("Link"); link != "" {
				next := strings.TrimSuffix(strings.TrimPrefix(link, "</v2/_catalog?"), `>; rel="next"`)
				path = "/v2/apps/_catalog?" + next
			}
		}
		if !slices.Equal(got, want) {
			t.Fatalf("%s: %q, want %q", first, got, want)
		}
	}
}
