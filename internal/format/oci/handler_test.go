package oci

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/format"
	"github.com/jonhicks/kissmirror/internal/store"
)

var hexA = strings.Repeat("a1", 32)

func TestFormatIsAFormat(t *testing.T) {
	var _ format.Format = New(format.Deps{})
	if got := New(format.Deps{}).Name(); got != config.FormatOCI {
		t.Errorf("Name = %q", got)
	}
}

// PackageName gives the image of a manifest or a tag, and nothing for a
// blob, which belongs to no one image (OCI spec §6.1). The "-" segment ends
// the name in both layouts (§6.3): no name segment can be "-", so the image
// org/app/v1 and the tag v1 of org/app stay apart.
func TestPackageName(t *testing.T) {
	f := New(format.Deps{})
	for key, want := range map[string]string{
		"manifests/library/nginx/-/sha256/" + hexA: "library/nginx",
		"manifests/a/b/c/-/sha256/" + hexA:         "a/b/c",
		"manifests/org/app/v1/-/sha256/" + hexA:    "org/app/v1",
		"tags/library/nginx/-/latest":              "library/nginx",
		"tags/owner/app/-/v1.2":                    "owner/app",
		"tags/org/app/-/v1":                        "org/app",
		"tags/org/app/v1/-/x":                      "org/app/v1",
		"blobs/sha256/" + hexA:                     "",
		// The layouts without the "-" segment are not this format's keys.
		"manifests/library/nginx/sha256/" + hexA: "",
		"tags/library/nginx/latest":              "",
		"manifests/nginx":                        "",
		"manifests/-/sha256/" + hexA:             "",
		"manifests/sha256/" + hexA:               "",
		"tags/-/latest":                          "",
		"tags/latest":                            "",
		"":                                       "",
		"simple/requests/page":                   "",
	} {
		if got := f.PackageName(key); got != want {
			t.Errorf("PackageName(%q) = %q, want %q", key, got, want)
		}
	}
}

// /v2/ is how a client probes a registry (OCI spec §4.1).
func TestProbe(t *testing.T) {
	g := newRig(t, ociRepo("docker", hubUpstream()))
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		rec := g.do(method, "/v2/")
		if rec.Code != http.StatusOK || rec.Header().Get("Docker-Distribution-API-Version") != "registry/2.0" {
			t.Fatalf("%s /v2/: %d, headers %v", method, rec.Code, rec.Header())
		}
		if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
			t.Errorf("content type %q", ct)
		}
		want := "{}"
		if method == http.MethodHead {
			want = ""
		}
		if rec.Body.String() != want {
			t.Errorf("%s body %q", method, rec.Body.String())
		}
	}
	// The probe is a request of the repo, with no cache result.
	for _, r := range g.eng.records() {
		if r.repo != "docker" || r.out.Result != "" || r.out.Status != http.StatusOK {
			t.Errorf("recorded %+v", r)
		}
	}
	if n := len(g.eng.records()); n != 2 {
		t.Errorf("%d records for 2 probes", n)
	}
}

// A push is refused with the body and the header of OCI spec §4.3, wherever
// under /v2/ it is aimed.
func TestPushIs405(t *testing.T) {
	g := newRig(t, ociRepo("docker", hubUpstream()))
	paths := []string{"/v2/", "/v2/library/nginx/blobs/uploads/", "/v2/library/nginx/manifests/latest",
		"/v2/library/nginx/blobs/sha256:" + hexA, "/v2/nonsense"}
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		for _, path := range paths {
			rec := g.do(method, path)
			if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "GET, HEAD" {
				t.Errorf("%s %s: %d, Allow %q", method, path, rec.Code, rec.Header().Get("Allow"))
			}
			if got := rec.Body.String(); got != "KissMirror is a pull-through cache; it accepts no push\n" {
				t.Errorf("%s %s: body %q", method, path, got)
			}
		}
	}
	for _, r := range g.eng.records() {
		if r.out.Result != "" || r.out.Status != http.StatusMethodNotAllowed {
			t.Errorf("a refused push was recorded as %+v", r.out)
		}
	}
	if len(g.eng.manifests)+len(g.eng.blobs)+len(g.eng.tags) != 0 {
		t.Error("a push reached the engine")
	}
}

func TestCatalogAndUnknownRoutesAre404(t *testing.T) {
	g := newRig(t, ociRepo("docker", hubUpstream()))
	for _, path := range []string{"/v2/_catalog", "/v2/nginx", "/v2/nginx/tags/other", "/v2/nginx/blobs/uploads/x", "/elsewhere"} {
		if rec := g.do(http.MethodGet, path); rec.Code != http.StatusNotFound {
			t.Errorf("GET %s: %d, want 404", path, rec.Code)
		}
	}
	if n := len(g.eng.records()); n != 5 {
		t.Errorf("%d records for 5 requests", n)
	}
}

// A name, a tag or a digest that breaks the grammar is a malformed request:
// 400, with no result, and nothing reaches the engine (OCI spec §4.2).
func TestMalformedRequestsAre400(t *testing.T) {
	g := newRig(t, ociRepo("docker", hubUpstream()))
	for path, want := range map[string]string{
		"/v2/Nginx/manifests/latest":                                "invalid image name",
		"/v2/a..b/manifests/latest":                                 "invalid image name",
		"/v2/" + strings.Repeat("a", 256) + "/manifests/latest":     "invalid image name",
		"/v2/nginx/manifests/.latest":                               "invalid tag or digest",
		"/v2/nginx/manifests/sha256:" + strings.ToUpper(hexA):       "invalid tag or digest",
		"/v2/nginx/manifests/sha512:" + hexA + hexA:                 "unsupported digest algorithm",
		"/v2/nginx/blobs/latest":                                    "invalid digest",
		"/v2/nginx/blobs/sha512:" + hexA + hexA:                     "unsupported digest algorithm",
		"/v2/nginx/referrers/latest":                                "invalid digest",
		"/v2/nginx/tags/list?n=" + url.QueryEscape("1;DROP"):        "invalid tags/list query",
		"/v2/nginx/tags/list?last=" + url.QueryEscape("../../etc"):  "invalid tags/list query",
		"/v2/nginx/referrers/sha256:" + hexA + "?artifactType=a%20": "invalid referrers query",
	} {
		rec := g.do(http.MethodGet, path)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), want) {
			t.Errorf("GET %s: %d %q, want 400 %q", path, rec.Code, rec.Body.String(), want)
		}
	}
	if len(g.eng.manifests)+len(g.eng.blobs)+len(g.eng.tags)+len(g.eng.passthrough) != 0 {
		t.Error("a malformed request reached the engine")
	}
	for _, r := range g.eng.records() {
		if r.out.Result != "" {
			t.Errorf("a 400 was recorded with result %q", r.out.Result)
		}
	}
}

// A blob is asked from the chosen upstream, under the name that upstream
// knows: Docker Hub's official images get library/ (OCI spec §4.2).
func TestBlob(t *testing.T) {
	g := newRig(t, ociRepo("docker", hubUpstream()))
	rec := g.do(http.MethodGet, "/v2/nginx/blobs/sha256:"+hexA)
	if rec.Code != http.StatusOK || rec.Body.String() != "blob" {
		t.Fatalf("%d %q", rec.Code, rec.Body.String())
	}
	q := g.eng.lastBlob(t)
	if q.Repo != g.repo || q.Upstream.Name != "docker.io" || q.Name != "library/nginx" || q.Hex != hexA ||
		q.URL != "https://registry-1.docker.io/v2/library/nginx/blobs/sha256:"+hexA {
		t.Errorf("blob request %+v", q)
	}
	if rec.Header().Get("Docker-Distribution-API-Version") != "registry/2.0" {
		t.Error("an answer of the registry API carries its version header")
	}
	// HEAD goes the same way: the engine answers it from the sidecar.
	g.do(http.MethodHead, "/v2/library/nginx/blobs/sha256:"+hexA)
	if q := g.eng.lastBlob(t); q.Name != "library/nginx" || q.URL != "https://registry-1.docker.io/v2/library/nginx/blobs/sha256:"+hexA {
		t.Errorf("HEAD blob request %+v", q)
	}
	// Each request was recorded once, by the engine.
	if n := len(g.eng.records()); n != 2 {
		t.Errorf("%d records for 2 requests", n)
	}
}

// Without library_prefix a single-segment name stays as it is.
func TestNoLibraryPrefix(t *testing.T) {
	g := newRig(t, ociRepo("ghcr", &config.Upstream{Name: "ghcr.io", URL: "https://ghcr.io/"}))
	g.do(http.MethodGet, "/v2/nginx/blobs/sha256:"+hexA)
	if q := g.eng.lastBlob(t); q.Name != "nginx" || q.URL != "https://ghcr.io/v2/nginx/blobs/sha256:"+hexA {
		t.Errorf("blob request %+v", q)
	}
}

// A manifest by digest forwards the client's Accept, because its bytes are
// fixed by the digest and only the upstream's negotiation could fail (OCI
// spec §6.3).
func TestManifestByDigestForwardsAccept(t *testing.T) {
	g := newRig(t, ociRepo("docker", hubUpstream()))
	accept := "application/vnd.oci.image.manifest.v1+json, application/vnd.docker.distribution.manifest.v2+json"
	rec := g.do(http.MethodGet, "/v2/nginx/manifests/sha256:"+hexA, "Accept", accept)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	q := g.eng.lastManifest(t)
	if q.Name != "library/nginx" || q.Hex != hexA || q.Accept != accept || q.Upstream.Name != "docker.io" ||
		q.URL != "https://registry-1.docker.io/v2/library/nginx/manifests/sha256:"+hexA || q.Platform != "" {
		t.Errorf("manifest request %+v", q)
	}
	if len(g.eng.tags) != 0 {
		t.Error("a manifest by digest resolved a tag")
	}
}

// The joined Accept is bounded: past maxAccept, a client's list is replaced
// by the four manifest types, so that no client makes a fill carry a header
// the upstream refuses (431) to every client that joins it.
func TestManifestAcceptIsBounded(t *testing.T) {
	g := newRig(t, ociRepo("docker", hubUpstream()))
	send := func(lines []string) string {
		req := httptest.NewRequest(http.MethodGet, "/v2/nginx/manifests/sha256:"+hexA, nil)
		for _, l := range lines {
			req.Header.Add("Accept", l)
		}
		rec := httptest.NewRecorder()
		g.h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status %d", rec.Code)
		}
		return g.eng.lastManifest(t).Accept
	}
	line := "application/vnd.example." + strings.Repeat("x", 64-len("application/vnd.example.")-len("+json")) + "+json"
	var many []string
	for range 200 {
		many = append(many, line)
	}
	if got := send(many); got != cache.AcceptManifests {
		t.Errorf("200 lines of 64 bytes forwarded %d bytes, want the four manifest types", len(got))
	}
	// Up to the bound, the list is the client's.
	fit := many[:maxAccept/(len(line)+2)]
	if got := send(fit); got != strings.Join(fit, ", ") || len(got) > maxAccept {
		t.Errorf("%d lines forwarded %d bytes, not the client's list", len(fit), len(got))
	}
}

// A tag is resolved first, then served as the manifest it names, from the
// upstream that resolved it and with the client's Accept (OCI spec §6.3).
func TestTag(t *testing.T) {
	g := newRig(t, ociRepo("docker", hubUpstream(), mirrorUpstream()))
	rec := g.do(http.MethodGet, "/v2/nginx/manifests/1.27", "Accept", "application/vnd.oci.image.index.v1+json")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	if len(g.eng.tags) != 1 {
		t.Fatalf("%d tag resolutions", len(g.eng.tags))
	}
	tq := g.eng.tags[0]
	if tq.Repo != g.repo || tq.Name != "library/nginx" || tq.Tag != "1.27" {
		t.Errorf("tag request %+v", tq)
	}
	// Each upstream is asked for the name as it spells it.
	if got := tq.URL(hubUpstream()); got != "https://registry-1.docker.io/v2/library/nginx/manifests/1.27" {
		t.Errorf("URL(docker.io) = %q", got)
	}
	if got := tq.URL(mirrorUpstream()); got != "https://mirror.example/v2/nginx/manifests/1.27" {
		t.Errorf("URL(mirror) = %q", got)
	}
	q := g.eng.lastManifest(t)
	if q.Upstream.Name != "docker.io" || q.Hex != tagHex || q.Name != "library/nginx" ||
		q.Accept != "application/vnd.oci.image.index.v1+json" ||
		q.URL != "https://registry-1.docker.io/v2/library/nginx/manifests/sha256:"+tagHex {
		t.Errorf("manifest request %+v", q)
	}
	// One request, one record: the engine's, for the manifest it served.
	if n := len(g.eng.records()); n != 1 {
		t.Errorf("%d records for one request", n)
	}
}

// A tag request is one request whose result is the tag's (OCI spec §6.3,
// step-1 spec §6.8): a tag filled from the upstream is a miss even when the
// manifest it names was held, and its duration runs from before the tag was
// resolved. The format hands both to the engine, which records the request.
func TestTagRequestCarriesTheTagsResult(t *testing.T) {
	g := newRig(t, ociRepo("docker", hubUpstream()))
	g.eng.tag = func(q cache.TagRequest) (cache.TagInfo, error) {
		return cache.TagInfo{Upstream: q.Repo.Upstreams[0], Hex: tagHex, Result: cache.Miss}, nil
	}
	before := time.Now()
	g.do(http.MethodGet, "/v2/nginx/manifests/latest")
	after := time.Now()
	q := g.eng.lastManifest(t)
	if q.Result != cache.Miss || q.Started.Before(before) || q.Started.After(after) {
		t.Errorf("tag manifest request: result %q, started %v (request between %v and %v)", q.Result, q.Started, before, after)
	}
	// A manifest by digest has no tag: the engine's own result stands.
	g.do(http.MethodGet, "/v2/nginx/manifests/sha256:"+hexA)
	if q := g.eng.lastManifest(t); q.Result != "" || !q.Started.IsZero() {
		t.Errorf("digest manifest request: result %q, started %v", q.Result, q.Started)
	}
}

// When a tag was resolved by a later upstream, the manifests and blobs of
// that image are asked from the same one: they live where the tag does.
func TestDigestsFollowTheUpstreamThatResolvedTheTag(t *testing.T) {
	g := newRig(t, ociRepo("docker", hubUpstream(), mirrorUpstream()))
	g.eng.tag = func(q cache.TagRequest) (cache.TagInfo, error) {
		return cache.TagInfo{Upstream: q.Repo.Upstreams[1], Hex: tagHex, Result: cache.Miss}, nil
	}
	g.do(http.MethodGet, "/v2/nginx/manifests/latest")
	if q := g.eng.lastManifest(t); q.Upstream.Name != "mirror" || q.URL != "https://mirror.example/v2/nginx/manifests/sha256:"+tagHex {
		t.Errorf("the tag's manifest: %+v", q)
	}
	g.do(http.MethodGet, "/v2/nginx/blobs/sha256:"+hexA)
	if q := g.eng.lastBlob(t); q.Upstream.Name != "mirror" || q.Name != "library/nginx" || q.URL != "https://mirror.example/v2/nginx/blobs/sha256:"+hexA {
		t.Errorf("a blob of the image: %+v", q)
	}
	g.do(http.MethodGet, "/v2/nginx/manifests/sha256:"+hexA)
	if q := g.eng.lastManifest(t); q.Upstream.Name != "mirror" {
		t.Errorf("a manifest of the image: %+v", q)
	}
	// Another image still starts with the first candidate.
	g.do(http.MethodGet, "/v2/redis/blobs/sha256:"+hexA)
	if q := g.eng.lastBlob(t); q.Upstream.Name != "docker.io" {
		t.Errorf("another image: %+v", q)
	}
}

// The errors of a tag resolution map like those of a file's (step-1 spec
// §6.8), and each is recorded once, by the format.
func TestTagErrors(t *testing.T) {
	cases := []struct {
		err    error
		status int
		result cache.Result
	}{
		{cache.ErrNotFound, http.StatusNotFound, cache.NotFound},
		{cache.ErrDenied, http.StatusForbidden, cache.Refused},
		{cache.ErrClosed, http.StatusServiceUnavailable, cache.Failed},
		{cache.ErrUpstream, http.StatusBadGateway, cache.Failed},
		{errors.New("something else"), http.StatusBadGateway, cache.Failed},
		// A name or a tag the store refuses is a malformed request.
		{fmt.Errorf("cache: tag: %w", store.ErrInvalidKey), http.StatusBadRequest, ""},
	}
	for _, c := range cases {
		g := newRig(t, ociRepo("docker", hubUpstream()))
		g.eng.tag = func(cache.TagRequest) (cache.TagInfo, error) { return cache.TagInfo{}, c.err }
		rec := g.do(http.MethodGet, "/v2/nginx/manifests/latest")
		if rec.Code != c.status || rec.Header().Get(cache.CacheHeader) != string(c.result) {
			t.Errorf("%v: %d %q", c.err, rec.Code, rec.Header().Get(cache.CacheHeader))
		}
		recs := g.eng.records()
		if len(recs) != 1 || recs[0].out.Status != c.status || recs[0].out.Result != c.result || recs[0].repo != "docker" {
			t.Errorf("%v: recorded %+v", c.err, recs)
		}
		if len(g.eng.manifests) != 0 {
			t.Errorf("%v: a manifest was served after a failed resolution", c.err)
		}
	}
}

// A client that leaves during the resolution has nothing sent to it: the
// request is recorded with no result, as the engine records one.
func TestTagClientGone(t *testing.T) {
	g := newRig(t, ociRepo("docker", hubUpstream()))
	ctx, cancel := context.WithCancel(context.Background())
	g.eng.tag = func(cache.TagRequest) (cache.TagInfo, error) {
		cancel()
		return cache.TagInfo{}, context.Canceled
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "/v2/nginx/manifests/latest", nil)
	rec := newRecorder()
	g.h.ServeHTTP(rec, req)
	recs := g.eng.records()
	if len(recs) != 1 || recs[0].out.Result != "" || recs[0].out.Status != statusClientClosed || rec.wrote {
		t.Errorf("recorded %+v, wrote %v", recs, rec.wrote)
	}
}

// A pinned name is only ever asked from its upstream, and a name nobody may
// answer for is a 404 (OCI spec §5.3).
func TestPins(t *testing.T) {
	g := newRig(t, ociRepo("docker", nexusUpstream(), hubUpstream()))
	g.do(http.MethodGet, "/v2/myco/app/blobs/sha256:"+hexA)
	if q := g.eng.lastBlob(t); q.Upstream.Name != "nexus" || q.URL != "https://nexus.corp:8083/v2/myco/app/blobs/sha256:"+hexA {
		t.Errorf("pinned blob: %+v", q)
	}
	g.do(http.MethodGet, "/v2/nginx/blobs/sha256:"+hexA)
	if q := g.eng.lastBlob(t); q.Upstream.Name != "docker.io" || q.Name != "library/nginx" {
		t.Errorf("open blob: %+v", q)
	}

	private := newRig(t, ociRepo("private", nexusUpstream()))
	for _, path := range []string{"/v2/nginx/blobs/sha256:" + hexA, "/v2/nginx/manifests/latest", "/v2/nginx/tags/list"} {
		if rec := private.do(http.MethodGet, path); rec.Code != http.StatusNotFound {
			t.Errorf("GET %s in an all-pinned repo: %d, want 404", path, rec.Code)
		}
	}
	if len(private.eng.blobs)+len(private.eng.tags)+len(private.eng.passthrough) != 0 {
		t.Error("a name no upstream serves reached the engine")
	}
}

// tags/list and referrers pass through, uncached, over the candidates of the
// name, each asked for the name as it spells it; only the query parameters
// the distribution API defines are forwarded (OCI spec §4.3).
func TestPassthrough(t *testing.T) {
	g := newRig(t, ociRepo("docker", nexusUpstream(), hubUpstream(), mirrorUpstream()))
	rec := g.do(http.MethodGet, "/v2/nginx/tags/list?n=50&last=1.25&junk=x")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	q := g.eng.passthrough[0]
	if q.Repo.Name != "docker" || len(q.Repo.Upstreams) != 2 ||
		q.Repo.Upstreams[0].Name != "docker.io" || q.Repo.Upstreams[1].Name != "mirror" {
		t.Fatalf("the candidates of tags/list: %+v", q.Repo.Upstreams)
	}
	if got := q.URL(q.Repo.Upstreams[0]); got != "https://registry-1.docker.io/v2/library/nginx/tags/list?last=1.25&n=50" {
		t.Errorf("URL(docker.io) = %q", got)
	}
	if got := q.URL(q.Repo.Upstreams[1]); got != "https://mirror.example/v2/nginx/tags/list?last=1.25&n=50" {
		t.Errorf("URL(mirror) = %q", got)
	}
	// The engine sees every candidate as able to answer, so that it neither
	// skips one nor applies a pin of the name to a key that is not a name.
	for _, up := range q.Repo.Upstreams {
		if len(up.Names) != 0 {
			t.Errorf("%s keeps its names in the pass-through view", up.Name)
		}
	}
	if q.Name == "library/nginx" || q.Name == "" {
		t.Errorf("the pass-through's negative-cache name %q would shadow the image's own lookups", q.Name)
	}

	g.do(http.MethodGet, "/v2/myco/app/referrers/sha256:"+hexA+"?artifactType=application%2Fvnd.dev.cosign.artifact.sig.v1%2Bjson")
	q = g.eng.passthrough[1]
	if len(q.Repo.Upstreams) != 1 || q.Repo.Upstreams[0].Name != "nexus" {
		t.Fatalf("the candidates of a pinned referrers: %+v", q.Repo.Upstreams)
	}
	want := "https://nexus.corp:8083/v2/myco/app/referrers/sha256:" + hexA + "?artifactType=application%2Fvnd.dev.cosign.artifact.sig.v1%2Bjson"
	if got := q.URL(q.Repo.Upstreams[0]); got != want {
		t.Errorf("referrers URL = %q, want %q", got, want)
	}
	// The pass-through view never changes the configured upstreams.
	if len(nexusUpstream().Names) == 0 || len(g.repo.Upstreams[0].Names) == 0 {
		t.Error("the repo's own upstream lost its names")
	}
}

// The deny list applies to the image name on every route (step-1 spec §6.5,
// OCI spec §4.3); the pass-through checks it here, because its view of the
// repo matches the engine's check against another string.
func TestDenyOnPassthrough(t *testing.T) {
	repo := ociRepo("docker", hubUpstream())
	repo.Deny = []string{"library/bad*"}
	g := newRig(t, repo)
	for _, path := range []string{"/v2/badimage/tags/list", "/v2/library/badimage/referrers/sha256:" + hexA} {
		rec := g.do(http.MethodGet, path)
		if rec.Code != http.StatusForbidden || rec.Header().Get(cache.CacheHeader) != string(cache.Refused) {
			t.Errorf("GET %s: %d", path, rec.Code)
		}
	}
	if len(g.eng.passthrough) != 0 {
		t.Error("a denied name reached the engine")
	}
	// The other routes leave the deny list to the engine, with the canonical
	// name it matches.
	g.do(http.MethodGet, "/v2/badimage/blobs/sha256:"+hexA)
	if q := g.eng.lastBlob(t); q.Name != "library/badimage" {
		t.Errorf("blob request %+v", q)
	}
}

// tags/list pages with a Link header whose URL is the upstream's. The
// client must be sent to the next page through the mirror, under the path it
// used: its own spelling of the name, and the repo prefix of rule 1 when it
// came with one (OCI spec §4.1, §4.3).
func TestTagsListLinkStaysInTheMirror(t *testing.T) {
	cases := []struct {
		name, prefix, path, link, want string
	}{
		{"rule 1", "/v2/ghcr", "/v2/owner/app/tags/list?n=2",
			`</v2/owner/app/tags/list?last=v2&n=2>; rel="next"`,
			`</v2/ghcr/owner/app/tags/list?last=v2&n=2>; rel="next"`},
		{"rule 2 with library/", "", "/v2/nginx/tags/list?n=2",
			`</v2/library/nginx/tags/list?n=2&last=1.25>; rel="next"`,
			`</v2/nginx/tags/list?last=1.25&n=2>; rel="next"`},
		{"an absolute URL", "", "/v2/library/nginx/tags/list",
			`<https://registry-1.docker.io/v2/library/nginx/tags/list?last=1.25&n=100>; rel="next"`,
			`</v2/library/nginx/tags/list?last=1.25&n=100>; rel="next"`},
		{"a parameter the mirror drops", "/v2/docker", "/v2/nginx/tags/list",
			`</v2/library/nginx/tags/list?last=x&token=abc>; rel="next"`,
			`</v2/docker/nginx/tags/list?last=x>; rel="next"`},
		{"no Link", "", "/v2/nginx/tags/list", "", ""},
		{"a Link that is not a URL", "", "/v2/nginx/tags/list", `<%zz>; rel="next"`, ""},
	}
	for _, c := range cases {
		g := newRig(t, ociRepo("docker", hubUpstream()))
		g.eng.link = c.link
		req := httptest.NewRequest(http.MethodGet, c.path, nil)
		if c.prefix != "" {
			req = format.WithPrefix(req, c.prefix)
		}
		rec := httptest.NewRecorder()
		g.h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status %d", c.name, rec.Code)
		}
		if got := rec.Header().Get("Link"); got != c.want {
			t.Errorf("%s: Link %q, want %q", c.name, got, c.want)
		}
	}
}

// skopeo sends its Accept as one header line per media type, six of them
// (Plan S ruling S18, survey §6), and so does dockerd; nvcr.io answers a
// manifest by digest 404 unless the list it reads holds the manifest's own
// type (checked on 2026-09-28): every line is forwarded, not the first.
func TestManifestForwardsEveryAcceptLine(t *testing.T) {
	g := newRig(t, ociRepo("docker", hubUpstream()))
	req := httptest.NewRequest(http.MethodGet, "/v2/nginx/manifests/sha256:"+hexA, nil)
	req.Header.Add("Accept", "application/vnd.oci.image.manifest.v1+json")
	req.Header.Add("Accept", "application/vnd.docker.distribution.manifest.v2+json")
	g.h.ServeHTTP(httptest.NewRecorder(), req)
	if q := g.eng.lastManifest(t); q.Accept != "application/vnd.oci.image.manifest.v1+json, application/vnd.docker.distribution.manifest.v2+json" {
		t.Fatalf("Accept %q", q.Accept)
	}
}
