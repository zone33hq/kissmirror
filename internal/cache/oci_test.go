package cache

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/metrics"
	"github.com/zone33hq/kissmirror/internal/store"
)

// The front routes of the OCI tests, shaped like what the oci format asks of
// the engine (OCI spec §4.3):
//
//	/blob/<repo>/<upstream>/<hex>?name=     ServeBlob
//	/manifest/<repo>/<upstream>/<hex>?name=&platform=   ServeManifest, the client's Accept
//	/tag/<repo>/<tag>?name=                 ResolveTag, then ServeManifest
//
// name defaults to library/app.
func init() {
	testRoutes["/blob/"] = func(g *rig, w http.ResponseWriter, r *http.Request, rest string) {
		repo, upName, hex := split3(rest)
		up, name := g.upstream(upName), imageName(r)
		g.eng.ServeBlob(w, r, BlobRequest{
			Repo: g.repoNamed(repo), Upstream: up, Name: name, Hex: hex,
			URL: up.URL + "v2/" + name + "/blobs/sha256:" + hex,
		})
	}
	testRoutes["/manifest/"] = func(g *rig, w http.ResponseWriter, r *http.Request, rest string) {
		repo, upName, hex := split3(rest)
		up, name := g.upstream(upName), imageName(r)
		g.eng.ServeManifest(w, r, ManifestRequest{
			Repo: g.repoNamed(repo), Upstream: up, Name: name, Hex: hex,
			Platform: r.URL.Query().Get("platform"), Accept: r.Header.Get("Accept"),
			URL: up.URL + "v2/" + name + "/manifests/sha256:" + hex,
		})
	}
	testRoutes["/tag/"] = func(g *rig, w http.ResponseWriter, r *http.Request, rest string) {
		repo, tag, _ := strings.Cut(rest, "/")
		name := imageName(r)
		started := time.Now()
		info, err := g.eng.ResolveTag(r.Context(), tagRequest(g.repoNamed(repo), name, tag))
		if err != nil {
			var out Outcome
			switch {
			case errors.Is(err, ErrNotFound):
				out = Fail(w, http.StatusNotFound, NotFound, "", "manifest unknown")
			case errors.Is(err, ErrDenied):
				out = Fail(w, http.StatusForbidden, Refused, "", "denied")
			default:
				out = Fail(w, http.StatusBadGateway, Failed, "", "the upstream failed")
			}
			g.eng.Record(r, repo, out, time.Millisecond)
			return
		}
		g.eng.ServeManifest(w, r, ManifestRequest{
			Repo: g.repoNamed(repo), Upstream: info.Upstream, Name: name, Hex: info.Hex,
			Accept: r.Header.Get("Accept"),
			URL:    info.Upstream.URL + "v2/" + name + "/manifests/sha256:" + info.Hex,
			Result: info.Result, Started: started,
		})
	}
}

func split3(s string) (a, b, c string) {
	a, rest, _ := strings.Cut(s, "/")
	b, c, _ = strings.Cut(rest, "/")
	return a, b, c
}

func imageName(r *http.Request) string {
	if n := r.URL.Query().Get("name"); n != "" {
		return n
	}
	return "library/app"
}

func tagRequest(repo *config.Repo, name, tag string) TagRequest {
	return TagRequest{Repo: repo, Name: name, Tag: tag, URL: func(up *config.Upstream) string {
		return up.URL + "v2/" + name + "/manifests/" + tag
	}}
}

func (g *rig) repoNamed(name string) *config.Repo {
	for _, repo := range g.repos {
		if repo.Name == name {
			return repo
		}
	}
	g.t.Fatalf("no repo %q", name)
	return nil
}

// countsOf is counts for another repo than "tools".
func (g *rig) countsOf(repo string, n int64) metrics.Counts {
	g.t.Helper()
	eventually(g.t, "the requests to be counted", func() bool { return g.tallies.Snapshot()[repo].ClientRequests >= n })
	return g.tallies.Snapshot()[repo]
}

func blobPath(name, hex string) string     { return "/v2/" + name + "/blobs/sha256:" + hex }
func manifestPath(name, ref string) string { return "/v2/" + name + "/manifests/" + ref }

func blobID(repo, up, hex string) store.ID {
	return store.ID{Repo: repo, Upstream: up, Key: "blobs/sha256/" + hex}
}

func manifestID(repo, up, name, hex string) store.ID {
	return store.ID{Repo: repo, Upstream: up, Key: "manifests/" + name + "/-/sha256/" + hex}
}

// serveBlob answers GET, HEAD and Range for a blob of the image, as a
// registry does, and returns its hex digest.
func (u *fakeUpstream) serveBlob(name, body string) string {
	hex := sum(body)
	u.handle(blobPath(name, hex), func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Docker-Content-Digest", "sha256:"+hex)
		http.ServeContent(w, r, "", time.Time{}, strings.NewReader(body))
	})
	return hex
}

// serveManifest answers a manifest reference, a tag or "sha256:<hex>", with
// body, its media type ("" sends no Content-Type at all) and its digest.
func (u *fakeUpstream) serveManifest(name, ref, mediaType, body string) {
	u.handle(manifestPath(name, ref), func(w http.ResponseWriter, r *http.Request) {
		w.Header()["Content-Type"] = nil // no sniffing: the media type is the test's
		if mediaType != "" {
			w.Header().Set("Content-Type", mediaType)
		}
		w.Header().Set("Docker-Content-Digest", "sha256:"+sum(body))
		http.ServeContent(w, r, "", time.Time{}, strings.NewReader(body))
	})
}

// requestsOf counts the requests of one method the upstream received for a
// path.
func (u *fakeUpstream) requestsOf(method, path string) int {
	u.mu.Lock()
	defer u.mu.Unlock()
	n := 0
	for _, r := range u.seen {
		if r.Method == method && r.URL.Path == path {
			n++
		}
	}
	return n
}

const (
	ociIndex    = "application/vnd.oci.image.index.v1+json"
	ociManifest = "application/vnd.oci.image.manifest.v1+json"
)

// A blob is filled once, verified, stored with kind blob, and served with the
// headers a registry client checks: Docker-Content-Digest, the digest as
// ETag, immutable caching; Range and HEAD are answered from the store.
func TestBlobMissThenHit(t *testing.T) {
	g := newRigOf(t, repoSpec{name: "docker", ups: []upstreamSpec{{name: "hub"}}})
	body := strings.Repeat("layer bytes ", 5000)
	hex := g.ups["hub"].serveBlob("library/nginx", body)
	path := "/blob/docker/hub/" + hex + "?name=library/nginx"
	id := blobID("docker", "hub", hex)

	check := func(what string, resp *http.Response, cache string) {
		t.Helper()
		h := resp.Header
		if h.Get(CacheHeader) != cache || h.Get("Docker-Content-Digest") != "sha256:"+hex ||
			h.Get("ETag") != `"sha256:`+hex+`"` || h.Get("Cache-Control") != immutableCache ||
			h.Get("Content-Type") != "application/octet-stream" {
			t.Errorf("%s: headers %v", what, h)
		}
	}
	resp, got := g.prime(path, id)
	if resp.StatusCode != 200 || got != body || resp.ContentLength != int64(len(body)) {
		t.Fatalf("miss: %d, %d bytes", resp.StatusCode, len(got))
	}
	check("miss", resp, "miss")
	if g.ups["hub"].lastRequest().Header.Get("Accept-Encoding") != "identity" {
		t.Error("a blob is fetched as it is stored upstream")
	}

	resp, got = g.mustGet(path)
	if got != body {
		t.Fatalf("hit: %d bytes", len(got))
	}
	check("hit", resp, "hit")
	resp, got = g.mustGet(path, "Range", "bytes=0-4")
	if resp.StatusCode != http.StatusPartialContent || got != "layer" {
		t.Errorf("range: %d %q", resp.StatusCode, got)
	}
	resp, got, err := g.do(http.MethodHead, path)
	if err != nil || resp.StatusCode != 200 || got != "" || resp.ContentLength != int64(len(body)) {
		t.Fatalf("head: %v %v %q", resp, err, got)
	}
	check("head", resp, "hit")
	if n := g.ups["hub"].totalHits(); n != 1 {
		t.Errorf("the upstream was asked %d times", n)
	}

	m, err := g.st.Stat(ctx, id)
	if err != nil || m.Kind != store.KindBlob || m.Name != "library/nginx" || m.SHA256 != hex || m.Size != int64(len(body)) ||
		m.Verified != "sha256" || !strings.HasSuffix(m.URL, blobPath("library/nginx", hex)) {
		t.Fatalf("sidecar %+v, %v", m, err)
	}
	if row, ok, _ := g.ix.Get("docker", "hub", id.Key); !ok || row.Size != int64(len(body)) {
		t.Errorf("index row %+v %v", row, ok)
	}
	if c := g.countsOf("docker", 4); c.Hits != 3 || c.Misses != 1 || c.BytesFetched != int64(len(body)) {
		t.Errorf("tallies %+v", c)
	}
}

// A blob whose bytes do not match its digest is never handed to a client
// whole, even when the upstream declared its length: the last byte is held
// back until the digest is checked (OCI spec §6.1). Nothing is stored.
func TestABlobThatDoesNotMatchItsDigestIsNeverServedWhole(t *testing.T) {
	g := newRigOf(t, repoSpec{name: "docker", ups: []upstreamSpec{{name: "hub"}}})
	want := sum(strings.Repeat("the real layer ", 1000))
	sent := strings.Repeat("a tampered one ", 1000)
	g.ups["hub"].handle(blobPath("library/app", want), func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", formatInt(int64(len(sent))))
		io.WriteString(w, sent)
	})
	resp, body, err := g.getOnce("/blob/docker/hub/" + want)
	switch {
	case err != nil: // a broken transfer: the client had all but the last byte
	case resp.StatusCode == http.StatusBadGateway && body != sent:
	default:
		t.Fatalf("status %d, %d bytes, err %v", resp.StatusCode, len(body), err)
	}
	eventually(t, "the fill to end", func() bool { return len(g.events.Recent()) > 0 })
	g.settle()
	if g.held(blobID("docker", "hub", want)) {
		t.Fatal("a blob with the wrong digest must never enter the cache")
	}
	if !g.tmpIsEmpty() {
		t.Error("tmp/ is not empty")
	}
	if g.eng.m.hashMismatch.Value("docker", "hub") != 1 {
		t.Error("the mismatch is counted")
	}
}

// linkingStore gives the store of these tests the LinkBlob of the blobs tree
// (OCI spec §6.1), as far as the engine can tell: when another reference of
// the configuration holds the blob, the reference asked for is described
// with its bytes. It records every Meta it was handed, before it fills in
// the size.
type linkingStore struct {
	store.Store
	repos []*config.Repo
	mu    sync.Mutex
	calls []store.Meta
	err   error // returned instead, when set
}

func (s *linkingStore) LinkBlob(ctx context.Context, id store.ID, m *store.Meta) error {
	s.mu.Lock()
	s.calls = append(s.calls, *m)
	err := s.err
	s.mu.Unlock()
	if err != nil {
		return err
	}
	for _, repo := range s.repos {
		for _, up := range repo.Upstreams {
			other := store.ID{Repo: repo.Name, Upstream: up.Name, Key: id.Key}
			if other == id {
				continue
			}
			obj, om, err := s.Store.Open(ctx, other)
			if err != nil {
				continue
			}
			tmp, err := s.Store.TempFile()
			if err != nil {
				obj.Close()
				return err
			}
			_, err = io.Copy(tmp, obj)
			obj.Close()
			if err != nil || om.Kind != store.KindBlob || om.SHA256 != m.SHA256 {
				store.Discard(tmp)
				continue
			}
			if m.Size == 0 {
				m.Size = om.Size // "size 0: the store takes it from another reference"
			}
			return s.Store.Commit(ctx, id, tmp, m)
		}
	}
	return store.ErrNotFound
}

func (s *linkingStore) linkCalls() []store.Meta {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]store.Meta(nil), s.calls...)
}

// A blob the store holds under another repo is linked, not downloaded (OCI
// spec §6.1), once the asking repo's own registry has said with a HEAD that
// it has the digest (auth spec §16, amendment C1): the bytes cross the
// network once, and a repo never serves a blob its registry does not have.
// The reference is indexed like a commit, and served as a hit, a HEAD
// included.
func TestABlobHeldThroughAnotherRepoIsLinked(t *testing.T) {
	g := newRigOf(t,
		repoSpec{name: "docker", ups: []upstreamSpec{{name: "hub"}}},
		repoSpec{name: "ghcr", ups: []upstreamSpec{{name: "gh"}}},
		repoSpec{name: "quay", ups: []upstreamSpec{{name: "qy"}}},
	)
	linker := &linkingStore{Store: g.eng.store, repos: g.repos}
	g.eng.store = linker
	body := strings.Repeat("shared base layer ", 3000)
	hex := g.ups["hub"].serveBlob("library/debian", body)
	g.ups["gh"].serveBlob("owner/app", body)
	g.ups["qy"].serveBlob("library/app", body)
	g.prime("/blob/docker/hub/"+hex+"?name=library/debian", blobID("docker", "hub", hex))
	if n := g.ups["hub"].requestsOf(http.MethodHead, blobPath("library/debian", hex)); n != 0 {
		t.Errorf("a blob held nowhere is fetched without a HEAD first: %d", n)
	}

	resp, got := g.mustGet("/blob/ghcr/gh/" + hex + "?name=owner/app")
	if got != body || resp.Header.Get(CacheHeader) != "hit" || resp.Header.Get("Docker-Content-Digest") != "sha256:"+hex {
		t.Fatalf("%d bytes, headers %v", len(got), resp.Header)
	}
	ghPath := blobPath("owner/app", hex)
	if heads, gets := g.ups["gh"].requestsOf(http.MethodHead, ghPath), g.ups["gh"].requestsOf(http.MethodGet, ghPath); heads != 1 || gets != 0 {
		t.Errorf("ghcr's registry saw %d HEAD and %d GET, want one HEAD and no download", heads, gets)
	}
	calls := linker.linkCalls()
	if len(calls) != 1 { // the prime's miss held nothing, and asked nothing
		t.Fatalf("%d LinkBlob calls", len(calls))
	}
	want := store.Meta{
		Kind: store.KindBlob, Name: "owner/app", URL: g.upstream("gh").URL + "v2/owner/app/blobs/sha256:" + hex,
		SHA256: hex, ContentType: octetStream, FetchedAt: g.clock.now(), CheckedAt: g.clock.now(),
	}
	if calls[0] != want {
		t.Errorf("LinkBlob got %+v\nwant          %+v", calls[0], want)
	}
	ghID := blobID("ghcr", "gh", hex)
	m, err := g.st.Stat(ctx, ghID)
	if err != nil || m.Kind != store.KindBlob || m.Name != "owner/app" || m.SHA256 != hex || m.Size != int64(len(body)) {
		t.Fatalf("sidecar %+v, %v", m, err)
	}
	if row, ok, _ := g.ix.Get("ghcr", "gh", ghID.Key); !ok || row.Size != int64(len(body)) {
		t.Errorf("the reference is indexed: %+v %v", row, ok)
	}
	resp, got = g.mustGet("/blob/ghcr/gh/" + hex + "?name=owner/app")
	if got != body || resp.Header.Get(CacheHeader) != "hit" || len(linker.linkCalls()) != 1 || g.ups["gh"].totalHits() != 1 {
		t.Errorf("the reference serves by itself: %s", resp.Header.Get(CacheHeader))
	}

	resp, _, err = g.do(http.MethodHead, "/blob/quay/qy/"+hex)
	if err != nil || resp.StatusCode != 200 || resp.ContentLength != int64(len(body)) || resp.Header.Get(CacheHeader) != "hit" {
		t.Fatalf("head through a third repo: %v %v", resp, err)
	}
	if !g.held(blobID("quay", "qy", hex)) {
		t.Error("a HEAD links the reference too: it costs a sidecar, not a download")
	}
	if n := g.ups["qy"].requestsOf(http.MethodGet, blobPath("library/app", hex)); n != 0 {
		t.Errorf("quay's registry was asked for the bytes %d times", n)
	}
	if c := g.countsOf("ghcr", 2); c.Hits != 2 || c.Misses != 0 || c.BytesFromCache != int64(2*len(body)) {
		t.Errorf("tallies %+v", c)
	}
}

// A blob the store holds for another repo is not this repo's until its own
// registry says so (auth spec §16, amendment C1): a reader of one repo must
// not get, by digest, a layer only a closed repo brought in. A registry that
// answers 404, 410 or 403 to the HEAD makes the blob not found here, with no
// download and no reference; one that fails is asked again the ordinary
// way, by the fill, which fails as it would for any miss. A 401 is no answer
// (auth spec §18): TestARegistryThatRefusesEveryHEADStillServesItsBlobs.
func TestABlobHeldThroughAnotherRepoIsNotLinkedWithoutItsRegistry(t *testing.T) {
	g := newRigOf(t,
		repoSpec{name: "closed", ups: []upstreamSpec{{name: "private"}}},
		repoSpec{name: "open", ups: []upstreamSpec{{name: "public"}}},
	)
	linker := &linkingStore{Store: g.eng.store, repos: g.repos}
	g.eng.store = linker
	body := strings.Repeat("a private layer ", 3000)
	hex := g.ups["private"].serveBlob("corp/secret", body)
	g.prime("/blob/closed/private/"+hex+"?name=corp/secret", blobID("closed", "private", hex))
	path := blobPath("corp/app", hex)
	openID := blobID("open", "public", hex)

	for _, status := range []int{http.StatusNotFound, http.StatusGone, http.StatusForbidden} {
		g.ups["public"].handle(path, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(status) })
		resp, got := g.mustGet("/blob/open/public/" + hex + "?name=corp/app")
		if resp.StatusCode != http.StatusNotFound || got == body {
			t.Errorf("registry %d: status %d, %d bytes", status, resp.StatusCode, len(got))
		}
		if g.held(openID) {
			t.Fatalf("registry %d: the reference was linked", status)
		}
	}
	if heads, gets := g.ups["public"].requestsOf(http.MethodHead, path), g.ups["public"].requestsOf(http.MethodGet, path); heads != 3 || gets != 0 {
		t.Errorf("the open repo's registry saw %d HEAD and %d GET, want three HEAD", heads, gets)
	}
	if resp, _, err := g.do(http.MethodHead, "/blob/open/public/"+hex+"?name=corp/app"); err != nil || resp.StatusCode != http.StatusNotFound {
		t.Errorf("a client's HEAD: %v %v", resp, err)
	}

	g.ups["public"].setDown(true)
	if resp, got := g.mustGet("/blob/open/public/" + hex + "?name=corp/app"); resp.StatusCode != http.StatusBadGateway || got == body {
		t.Errorf("registry down: status %d, %d bytes", resp.StatusCode, len(got))
	}
	if g.held(openID) || len(linker.linkCalls()) != 0 {
		t.Errorf("a registry that failed confirmed nothing: held %v, %d links", g.held(openID), len(linker.linkCalls()))
	}
}

// ECR Public answers 401 to every HEAD on a blob, with or without a token,
// and serves the GET (seen on 2026-12-09). Its 401 to the confirmation is no
// answer, not a refusal (auth spec §18): the blob is downloaded the ordinary
// way, so an image another registry already brought in is still served. The
// download meets the same registry with the same credentials, so a registry
// that refuses the GET too still gets nothing served: the closed repo's
// layer stays out of reach.
func TestARegistryThatRefusesEveryHEADStillServesItsBlobs(t *testing.T) {
	g := newRigOf(t,
		repoSpec{name: "docker", ups: []upstreamSpec{{name: "hub"}}},
		repoSpec{name: "ecr", ups: []upstreamSpec{{name: "ecrpublic"}}},
	)
	body := strings.Repeat("python base layer ", 3000)
	hex := g.ups["hub"].serveBlob("library/python", body)
	g.prime("/blob/docker/hub/"+hex+"?name=library/python", blobID("docker", "hub", hex))
	path := blobPath("docker/library/python", hex)
	refuseHEAD := func(get http.HandlerFunc) {
		g.ups["ecrpublic"].handle(path, func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodHead {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			get(w, r)
		})
	}

	refuseHEAD(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusUnauthorized) })
	if resp, got := g.mustGet("/blob/ecr/ecrpublic/" + hex + "?name=docker/library/python"); resp.StatusCode == http.StatusOK || got == body {
		t.Errorf("a registry that refuses the GET too: status %d, %d bytes", resp.StatusCode, len(got))
	}
	if g.held(blobID("ecr", "ecrpublic", hex)) {
		t.Fatal("a registry that refuses the GET too: the reference was linked")
	}

	refuseHEAD(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Docker-Content-Digest", "sha256:"+hex)
		http.ServeContent(w, r, "", time.Time{}, strings.NewReader(body))
	})
	// prime waits for the fill to commit, and fails unless the reference is held.
	resp, got := g.prime("/blob/ecr/ecrpublic/"+hex+"?name=docker/library/python", blobID("ecr", "ecrpublic", hex))
	if resp.StatusCode != http.StatusOK || got != body {
		t.Fatalf("status %d, %d bytes, want the blob", resp.StatusCode, len(got))
	}
	if gets := g.ups["ecrpublic"].requestsOf(http.MethodGet, path); gets != 2 {
		t.Errorf("the registry saw %d GET, want one per request: its 401 to the HEAD is no answer", gets)
	}
}

// A store that cannot link for a reason other than "no such blob" is logged
// and the blob is downloaded, as if nothing were held.
func TestALinkThatFailsFallsBackToADownload(t *testing.T) {
	g := newRigOf(t, repoSpec{name: "docker", ups: []upstreamSpec{{name: "hub"}}})
	g.eng.store = &linkingStore{Store: g.eng.store, repos: g.repos, err: errors.New("store: link: disk on fire")}
	hex := g.ups["hub"].serveBlob("library/app", "layer")
	resp, got := g.prime("/blob/docker/hub/"+hex, blobID("docker", "hub", hex))
	if got != "layer" || resp.Header.Get(CacheHeader) != "miss" {
		t.Errorf("%q %s", got, resp.Header.Get(CacheHeader))
	}
}

// Fifty concurrent requests for one uncached blob through two repos: one
// download per registry at most, every client served whole, one reference
// per repo. A request of one repo that comes once the other repo's fill has
// committed the bytes asks its registry to confirm them (confirmBlob): at
// most one HEAD per registry, shared by every such request.
func TestConcurrentBlobRequestsThroughTwoRepos(t *testing.T) {
	g := newRigOf(t,
		repoSpec{name: "docker", ups: []upstreamSpec{{name: "hub"}}},
		repoSpec{name: "mirror", ups: []upstreamSpec{{name: "other"}}},
	)
	body := strings.Repeat("x", 256<<10)
	hex := sum(body)
	release := make(chan struct{})
	for _, up := range []string{"hub", "other"} {
		g.ups[up].handle(blobPath("library/app", hex), func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", formatInt(int64(len(body))))
			if r.Method == http.MethodHead {
				return // a confirmation waits for no download
			}
			io.WriteString(w, body[:1024])
			w.(http.Flusher).Flush()
			<-release
			io.WriteString(w, body[1024:])
		})
	}
	var wg sync.WaitGroup
	var failures atomic.Int32
	for i := 0; i < 50; i++ {
		repo, up := "docker", "hub"
		if i%2 == 1 {
			repo, up = "mirror", "other"
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, err := http.Get(g.front.URL + "/blob/" + repo + "/" + up + "/" + hex)
			if err != nil {
				failures.Add(1)
				return
			}
			defer resp.Body.Close()
			b, err := io.ReadAll(resp.Body)
			if err != nil || string(b) != body {
				failures.Add(1)
			}
		}()
	}
	path := blobPath("library/app", hex)
	eventually(t, "both downloads to start", func() bool {
		return g.ups["hub"].requestsOf(http.MethodGet, path) == 1 && g.ups["other"].requestsOf(http.MethodGet, path) == 1
	})
	close(release)
	wg.Wait()
	if failures.Load() != 0 {
		t.Fatalf("%d clients failed", failures.Load())
	}
	for _, up := range []string{"hub", "other"} {
		if gets, heads := g.ups[up].requestsOf(http.MethodGet, path), g.ups[up].requestsOf(http.MethodHead, path); gets != 1 || heads > 1 {
			t.Errorf("%s: %d downloads and %d confirmations, want one download and at most one confirmation", up, gets, heads)
		}
	}
	g.settle()
	if !g.held(blobID("docker", "hub", hex)) || !g.held(blobID("mirror", "other", hex)) {
		t.Error("each repo holds its reference")
	}
}

// Concurrent requests of one repo for a blob the store holds through another
// share one confirmation, as they share a download (step-1 spec §6.6, OCI
// spec acceptance 3): a single HEAD to the repo's registry, whose answer
// every request gets, and no download.
func TestConcurrentConfirmationsOfAHeldBlobShareOneHEAD(t *testing.T) {
	g := newRigOf(t,
		repoSpec{name: "docker", ups: []upstreamSpec{{name: "hub"}}},
		repoSpec{name: "mirror", ups: []upstreamSpec{{name: "other"}}},
	)
	body := strings.Repeat("a shared layer ", 3000)
	hex := g.ups["hub"].serveBlob("library/app", body)
	g.prime("/blob/docker/hub/"+hex, blobID("docker", "hub", hex))
	path := blobPath("library/app", hex)
	release := make(chan struct{})
	g.ups["other"].handle(path, func(w http.ResponseWriter, r *http.Request) {
		<-release
		w.Header().Set("Docker-Content-Digest", "sha256:"+hex)
		http.ServeContent(w, r, "", time.Time{}, strings.NewReader(body))
	})

	const callers = 25
	var wg sync.WaitGroup
	var failures atomic.Int32
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, err := http.Get(g.front.URL + "/blob/mirror/other/" + hex)
			if err != nil {
				failures.Add(1)
				return
			}
			defer resp.Body.Close()
			b, err := io.ReadAll(resp.Body)
			if err != nil || resp.StatusCode != http.StatusOK || string(b) != body {
				failures.Add(1)
			}
		}()
	}
	// Every caller has either sent its HEAD or joined the one in progress.
	eventually(t, "the callers to ask or to join", func() bool {
		return g.ups["other"].requestsOf(http.MethodHead, path)+int(g.eng.m.coalesced.Value("mirror")) == callers
	})
	close(release)
	wg.Wait()
	if failures.Load() != 0 {
		t.Fatalf("%d clients failed", failures.Load())
	}
	if heads, gets := g.ups["other"].requestsOf(http.MethodHead, path), g.ups["other"].requestsOf(http.MethodGet, path); heads != 1 || gets != 0 {
		t.Errorf("the mirror's registry saw %d HEAD and %d GET, want one HEAD", heads, gets)
	}
	g.settle()
	if !g.held(blobID("mirror", "other", hex)) {
		t.Error("the mirror holds its reference")
	}
}

// Blob downloads follow a redirect to any https host (OCI spec §7.2), and
// never one from https to plain http: that fill fails and nothing is stored.
// A Range on a blob that is not held is passed through with the same rule.
func TestBlobRedirects(t *testing.T) {
	g := newRigOf(t, repoSpec{name: "docker", ups: []upstreamSpec{{name: "hub", tls: true}}})
	body := strings.Repeat("from the cdn ", 2000)
	hex := sum(body)
	var cdnHits atomic.Int32
	cdn := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cdnHits.Add(1)
		if r.Header.Get("Authorization") != "" {
			http.Error(w, "no credentials here", http.StatusBadRequest)
			return
		}
		http.ServeContent(w, r, "", time.Time{}, strings.NewReader(body))
	}))
	defer cdn.Close()
	var plainHits atomic.Int32
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		plainHits.Add(1)
		io.WriteString(w, body)
	}))
	defer plain.Close()
	target := plain.URL
	var mu sync.Mutex
	g.ups["hub"].handle(blobPath("library/app", hex), func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		to := target
		mu.Unlock()
		http.Redirect(w, r, to+"/signed?sig=abc", http.StatusTemporaryRedirect)
	})

	resp, _, err := g.getOnce("/blob/docker/hub/" + hex)
	if err != nil || resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("a downgrade to plain http: %v %v", resp, err)
	}
	if plainHits.Load() != 0 {
		t.Error("the plain http host was asked")
	}
	g.settle()
	if g.held(blobID("docker", "hub", hex)) {
		t.Fatal("nothing may be stored")
	}

	mu.Lock()
	target = cdn.URL
	mu.Unlock()
	resp, got, err := g.get("/blob/docker/hub/"+hex, "Range", "bytes=5-7")
	if err != nil || resp.StatusCode != http.StatusPartialContent || got != "the" || resp.Header.Get(CacheHeader) != "passthrough" {
		t.Fatalf("range on a miss: %v %q %v", resp, got, err)
	}
	resp, got = g.prime("/blob/docker/hub/"+hex, blobID("docker", "hub", hex))
	if got != body || resp.Header.Get(CacheHeader) != "miss" {
		t.Fatalf("a redirect to another https host: %s, %d bytes", resp.Header.Get(CacheHeader), len(got))
	}
	if cdnHits.Load() != 2 {
		t.Errorf("%d requests reached the CDN", cdnHits.Load())
	}
}

// A HEAD of a blob that is not held is passed to the upstream, with the
// registry's digest header relayed, and stores nothing.
func TestAHeadOfABlobNotHeldIsPassedThrough(t *testing.T) {
	g := newRigOf(t, repoSpec{name: "docker", ups: []upstreamSpec{{name: "hub"}}})
	hex := g.ups["hub"].serveBlob("library/app", "config blob")
	resp, _, err := g.do(http.MethodHead, "/blob/docker/hub/"+hex)
	if err != nil || resp.StatusCode != 200 || resp.Header.Get(CacheHeader) != "passthrough" ||
		resp.Header.Get("Docker-Content-Digest") != "sha256:"+hex || resp.ContentLength != int64(len("config blob")) {
		t.Fatalf("%v %v", resp, err)
	}
	g.settle()
	if g.held(blobID("docker", "hub", hex)) {
		t.Error("a HEAD stores nothing")
	}
}

// A HEAD of a blob that is not held is relayed through FetchBlob (review 1,
// F10): the registry redirects it like the GET, and a redirect from https to
// plain http is refused for it too. Nothing reaches the plain http host, and
// the client gets a 502.
func TestAHeadOfABlobNotHeldFollowsTheBlobRedirectRule(t *testing.T) {
	g := newRigOf(t, repoSpec{name: "docker", ups: []upstreamSpec{{name: "hub", tls: true}}})
	hex := sum("config blob")
	var plainHits atomic.Int32
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		plainHits.Add(1)
		w.Header().Set("Content-Length", "11")
	}))
	defer plain.Close()
	g.ups["hub"].handle(blobPath("library/app", hex), func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, plain.URL+"/signed?sig=abc", http.StatusTemporaryRedirect)
	})
	resp, _, err := g.do(http.MethodHead, "/blob/docker/hub/"+hex)
	if err != nil || resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("a HEAD redirected to plain http: %v %v, want a 502", resp, err)
	}
	if plainHits.Load() != 0 {
		t.Error("the plain http host was asked")
	}
}

// The deny list and the pins apply to blobs and manifests by the image name,
// and a digest that is not 64 hexadecimal digits never reaches the store.
func TestBlobAndManifestChecks(t *testing.T) {
	g := newRigOf(t, repoSpec{name: "docker", ups: []upstreamSpec{{name: "private", names: []string{"myco/*"}}, {name: "hub"}}})
	g.repo.Deny = []string{"evil/*"}
	hex := sum("anything")
	for path, want := range map[string]int{
		"/blob/docker/hub/" + hex + "?name=evil/app":                 http.StatusForbidden,
		"/blob/docker/hub/" + hex + "?name=myco/app":                 http.StatusForbidden, // pinned to private
		"/blob/docker/private/" + hex + "?name=library/nginx":        http.StatusForbidden, // private serves myco/* only
		"/manifest/docker/hub/" + hex + "?name=evil/app":             http.StatusForbidden,
		"/manifest/docker/hub/" + hex + "?name=myco/app":             http.StatusForbidden,
		"/blob/docker/hub/" + strings.ToUpper(hex):                   http.StatusBadRequest,
		"/blob/docker/hub/" + hex[:10]:                               http.StatusBadRequest,
		"/manifest/docker/hub/../../etc?name=library/app":            http.StatusBadRequest,
		"/manifest/docker/hub/" + hex + "0?name=library/nginx&x=1":   http.StatusBadRequest,
		"/blob/docker/private/" + hex[:63] + "g?name=myco/something": http.StatusBadRequest,
	} {
		resp, _ := g.mustGet(path)
		if resp.StatusCode != want {
			t.Errorf("%s: %d, want %d", path, resp.StatusCode, want)
		}
	}
	if n := g.ups["hub"].totalHits() + g.ups["private"].totalHits(); n != 0 {
		t.Errorf("%d requests reached an upstream", n)
	}
	if c := g.countsOf("docker", 10); c.Denied != 5 {
		t.Errorf("tallies %+v", c)
	}
}

// A manifest by digest forwards the client's Accept (OCI spec §6.3), keeps
// the upstream's Content-Type, which is part of what the client needs back,
// and records the platform it was asked for (OCI spec §8).
func TestManifestByDigest(t *testing.T) {
	g := newRigOf(t, repoSpec{name: "docker", ups: []upstreamSpec{{name: "hub"}}})
	body := `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json","layers":[]}`
	hex := sum(body)
	g.ups["hub"].serveManifest("library/nginx", "sha256:"+hex, ociManifest, body)
	path := "/manifest/docker/hub/" + hex + "?name=library/nginx&platform=linux/arm64"
	id := manifestID("docker", "hub", "library/nginx", hex)

	resp, got := g.mustGet(path, "Accept", ociManifest)
	if resp.StatusCode != 200 || got != body || resp.Header.Get(CacheHeader) != "miss" ||
		resp.Header.Get("Content-Type") != ociManifest || resp.Header.Get("Docker-Content-Digest") != "sha256:"+hex {
		t.Fatalf("miss: %d %v", resp.StatusCode, resp.Header)
	}
	if a := g.ups["hub"].lastRequest().Header.Get("Accept"); a != ociManifest {
		t.Errorf("the client's Accept is forwarded, got %q", a)
	}
	eventually(t, "the commit", func() bool { return g.held(id) })
	g.settle()
	resp, got = g.mustGet(path)
	if got != body || resp.Header.Get(CacheHeader) != "hit" || resp.Header.Get("Content-Type") != ociManifest ||
		resp.Header.Get("ETag") != `"sha256:`+hex+`"` || resp.Header.Get("Cache-Control") != immutableCache ||
		resp.Header.Get("Docker-Content-Digest") != "sha256:"+hex {
		t.Errorf("hit: %v", resp.Header)
	}
	resp, _, err := g.do(http.MethodHead, path)
	if err != nil || resp.StatusCode != 200 || resp.ContentLength != int64(len(body)) || resp.Header.Get("Content-Type") != ociManifest {
		t.Errorf("head: %v %v", resp, err)
	}
	m, err := g.st.Stat(ctx, id)
	if err != nil || m.Kind != store.KindManifest || m.Platform != "linux/arm64" || m.Name != "library/nginx" || m.ContentType != ociManifest {
		t.Fatalf("sidecar %+v, %v", m, err)
	}
	if n := g.ups["hub"].totalHits(); n != 1 {
		t.Errorf("%d upstream requests", n)
	}

	// No Accept from the client: the complete list, so that the upstream's
	// negotiation cannot fail. No Content-Type from the upstream: the OCI
	// manifest type.
	other := `{"schemaVersion":2,"config":{}}`
	g.ups["hub"].serveManifest("library/nginx", "sha256:"+sum(other), "", other)
	resp, got = g.mustGet("/manifest/docker/hub/" + sum(other) + "?name=library/nginx")
	if got != other || resp.Header.Get("Content-Type") != ociManifest {
		t.Errorf("default type: %v", resp.Header)
	}
	if a := g.ups["hub"].lastRequest().Header.Get("Accept"); a != AcceptManifests {
		t.Errorf("Accept %q, want the complete list", a)
	}
	oid := manifestID("docker", "hub", "library/nginx", sum(other))
	eventually(t, "the commit", func() bool { return g.held(oid) })
	if m, _ := g.st.Stat(ctx, oid); m.ContentType != ociManifest || m.Platform != "" {
		t.Errorf("sidecar %+v", m)
	}

	// A platform that is not lower-case os/arch[/variant] is not recorded:
	// the store would refuse the sidecar.
	for i, platform := range []string{"Linux/AMD64", "linux", "linux/arm/v7/x", "linux//arm64"} {
		body := `{"schemaVersion":2,"n":` + formatInt(int64(i)) + `}`
		g.ups["hub"].serveManifest("library/nginx", "sha256:"+sum(body), ociManifest, body)
		g.mustGet("/manifest/docker/hub/" + sum(body) + "?name=library/nginx&platform=" + url.QueryEscape(platform))
		id := manifestID("docker", "hub", "library/nginx", sum(body))
		eventually(t, "the commit", func() bool { return g.held(id) })
		if m, _ := g.st.Stat(ctx, id); m.Platform != "" {
			t.Errorf("platform %q stored as %q", platform, m.Platform)
		}
	}
	if !validPlatform("linux/arm/v7") || !validPlatform("windows/amd64") {
		t.Error("os/arch and os/arch/variant are platforms")
	}
}

// A manifest that does not match its digest is not stored, and neither is it
// served whole.
func TestAManifestThatDoesNotMatchItsDigestIsRefused(t *testing.T) {
	g := newRigOf(t, repoSpec{name: "docker", ups: []upstreamSpec{{name: "hub"}}})
	want := sum(`{"the":"real one"}`)
	g.ups["hub"].serveManifest("library/app", "sha256:"+want, ociManifest, `{"a":"forged one"}`)
	resp, body, err := g.getOnce("/manifest/docker/hub/" + want)
	if err == nil && !(resp.StatusCode == http.StatusBadGateway && !strings.Contains(body, "forged")) {
		t.Fatalf("status %d, body %q", resp.StatusCode, body)
	}
	eventually(t, "the fill to end", func() bool { return len(g.events.Recent()) > 0 })
	g.settle()
	if g.held(manifestID("docker", "hub", "library/app", want)) {
		t.Fatal("a manifest with the wrong digest must never enter the cache")
	}
}

// A manifest the upstream does not have is remembered for not_found_ttl
// (OCI spec §5.2): the second request is answered without asking.
func TestAManifestNotFoundIsRemembered(t *testing.T) {
	g := newRigOf(t, repoSpec{name: "docker", ups: []upstreamSpec{{name: "hub"}}})
	hex := sum("absent")
	path := "/manifest/docker/hub/" + hex
	for i := 0; i < 2; i++ {
		resp, _ := g.mustGet(path)
		if resp.StatusCode != http.StatusNotFound || resp.Header.Get(CacheHeader) != "notfound" {
			t.Fatalf("request %d: %d %v", i, resp.StatusCode, resp.Header)
		}
		g.settle()
	}
	if n := g.ups["hub"].totalHits(); n != 1 {
		t.Errorf("%d upstream requests, want 1", n)
	}
	g.advance(11 * time.Minute)
	g.mustGet(path)
	if n := g.ups["hub"].totalHits(); n != 2 {
		t.Errorf("after not_found_ttl the upstream is asked again: %d requests", n)
	}
}

// A manifest asked for with the client's own Accept can be missing only for
// that Accept: a registry answers 404 for a digest whose media type the
// client did not list. Such a 404 is not remembered (review 1, F7), since it
// would answer every other client for not_found_ttl; the one asked with the
// complete list is, and it answers the narrow requests too.
func TestAManifestNotFoundForTheClientsAcceptIsNotRemembered(t *testing.T) {
	g := newRigOf(t, repoSpec{name: "docker", ups: []upstreamSpec{{name: "hub"}}})
	path := "/manifest/docker/hub/" + sum("absent")
	for i := 0; i < 2; i++ {
		resp, _ := g.mustGet(path, "Accept", ociManifest)
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("request %d: %d", i, resp.StatusCode)
		}
		g.settle()
	}
	if n := g.ups["hub"].totalHits(); n != 2 {
		t.Fatalf("%d upstream requests, want one per narrow request", n)
	}
	g.mustGet(path)
	g.settle()
	resp, _ := g.mustGet(path, "Accept", ociManifest)
	if resp.StatusCode != http.StatusNotFound || resp.Header.Get(CacheHeader) != "notfound" {
		t.Fatalf("%d %v", resp.StatusCode, resp.Header)
	}
	if n := g.ups["hub"].totalHits(); n != 3 {
		t.Errorf("%d upstream requests, want the complete list's 404 remembered", n)
	}
}

// recorder captures what the engine records, as a request log would.
type recorder struct {
	mu   sync.Mutex
	outs []Outcome
	took []time.Duration
}

func (g *rig) record() *recorder {
	rec := &recorder{}
	g.eng.onRequest = func(_ *http.Request, _ string, o Outcome, took time.Duration) {
		rec.mu.Lock()
		rec.outs = append(rec.outs, o)
		rec.took = append(rec.took, took)
		rec.mu.Unlock()
	}
	return rec
}

func (rec *recorder) last(t *testing.T) (Outcome, time.Duration) {
	t.Helper()
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if len(rec.outs) == 0 {
		t.Fatal("nothing was recorded")
	}
	return rec.outs[len(rec.outs)-1], rec.took[len(rec.took)-1]
}

// A tag request is recorded with the tag's result, not the manifest's
// (review 1, F4): the first request fills the tag, which is a miss, even
// though the manifest it then serves was stored by that fill; the second
// finds the tag fresh, a hit. The tallies agree with the log.
func TestATagRequestIsRecordedWithTheTagsResult(t *testing.T) {
	g := newRigOf(t, repoSpec{name: "docker", ups: []upstreamSpec{{name: "hub"}}})
	rec := g.record()
	g.ups["hub"].serveManifest("library/nginx", "latest", ociIndex, nginxIndex)
	for i, want := range []Result{Miss, Hit} {
		resp, _ := g.mustGet("/tag/docker/latest?name=library/nginx")
		if resp.StatusCode != 200 {
			t.Fatalf("request %d: %d", i, resp.StatusCode)
		}
		eventually(t, "the request to be recorded", func() bool {
			rec.mu.Lock()
			defer rec.mu.Unlock()
			return len(rec.outs) == i+1
		})
		if o, _ := rec.last(t); o.Result != want {
			t.Errorf("request %d recorded %q, want %q", i, o.Result, want)
		}
		g.settle()
	}
	if c := g.countsOf("docker", 2); c.Misses != 1 || c.Hits != 1 {
		t.Errorf("tallies %+v", c)
	}
}

// ManifestRequest.Result and Started replace the result and the start of the
// request that Record sees when the manifest was served; a manifest that
// could not be served keeps its own result, since a 502 is not a hit; and
// without a Result nothing changes.
func TestManifestRequestResultAndStarted(t *testing.T) {
	g := newRigOf(t, repoSpec{name: "docker", ups: []upstreamSpec{{name: "hub"}}})
	rec := g.record()
	body := `{"schemaVersion":2}`
	hex := sum(body)
	g.ups["hub"].serveManifest("library/app", "sha256:"+hex, ociManifest, body)
	up := g.upstream("hub")
	serve := func(hex string, res Result, started time.Time) (Outcome, time.Duration) {
		t.Helper()
		w := httptest.NewRecorder()
		g.eng.ServeManifest(w, httptest.NewRequest(http.MethodGet, "/", nil), ManifestRequest{
			Repo: g.repo, Upstream: up, Name: "library/app", Hex: hex,
			URL:    up.URL + "v2/library/app/manifests/sha256:" + hex,
			Result: res, Started: started,
		})
		g.settle()
		return rec.last(t)
	}
	early := time.Now().Add(-time.Minute)
	if o, took := serve(hex, Stale, early); o.Result != Stale || o.Status != 200 || took < time.Minute {
		t.Errorf("a miss served under a stale tag: %q %d after %v, want stale after a minute", o.Result, o.Status, took)
	}
	if o, took := serve(hex, "", early); o.Result != Hit || took >= time.Minute {
		t.Errorf("no Result: %q after %v, want the manifest's hit and its own duration", o.Result, took)
	}
	g.ups["hub"].handle(manifestPath("library/app", "sha256:"+sum("gone")), func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	if o, took := serve(sum("gone"), Hit, early); o.Result != Failed || o.Status != http.StatusBadGateway || took < time.Minute {
		t.Errorf("a manifest that failed: %q %d after %v, want error after a minute", o.Result, o.Status, took)
	}
}

// Names that are prefixes of other names keep their keys apart (review 1,
// F6): the tag v1 of org/app and the image org/app/v1, the manifest of
// org/app and the image org/app/sha256/<its hex>, would otherwise each need
// one path as a file and as a directory.
func TestKeysKeepLongerNamesApart(t *testing.T) {
	g := dockerRig(t)
	g.ups["hub"].serveManifest("org/app", "v1", ociIndex, nginxIndex)
	h1 := sum(nginxIndex)
	other := strings.Replace(nginxIndex, `[]`, `[{"n":1}]`, 1)
	h2 := sum(other)
	for _, name := range []string{"org/app/v1", "org/app/sha256/" + h1} {
		g.ups["hub"].serveManifest(name, "x", ociIndex, other)
	}
	for _, ref := range [][2]string{{"org/app", "v1"}, {"org/app/v1", "x"}, {"org/app/sha256/" + h1, "x"}} {
		if _, err := g.resolveTag("docker", ref[0], ref[1]); err != nil {
			t.Fatalf("%s:%s: %v", ref[0], ref[1], err)
		}
	}
	for _, id := range []store.ID{
		tagID("docker", "hub", "org/app", "v1"),
		tagID("docker", "hub", "org/app/v1", "x"),
		tagID("docker", "hub", "org/app/sha256/"+h1, "x"),
		manifestID("docker", "hub", "org/app", h1),
		manifestID("docker", "hub", "org/app/v1", h2),
		manifestID("docker", "hub", "org/app/sha256/"+h1, h2),
	} {
		if !g.held(id) {
			t.Errorf("%s is not held", id)
		}
	}
	if tid := tagID("docker", "hub", "org/app", "v1"); tid.Key != "tags/org/app/-/v1" {
		t.Errorf("the tag key is %q", tid.Key)
	}
}

// The dashboard reads Docker Hub's pull budget from the engine's status.
func TestStatusCarriesTheRateLimit(t *testing.T) {
	g := newRigOf(t, repoSpec{name: "docker", ups: []upstreamSpec{{name: "hub"}}})
	body := `{"schemaVersion":2}`
	g.ups["hub"].handle(manifestPath("library/app", "sha256:"+sum(body)), func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("RateLimit-Limit", "100;w=21600")
		w.Header().Set("RateLimit-Remaining", "42;w=21600")
		io.WriteString(w, body)
	})
	g.mustGet("/manifest/docker/hub/" + sum(body))
	g.settle()
	us := g.eng.Status().Repos[0].Upstreams[0]
	if us.RateLimit != 100 || us.RateRemaining != 42 || !us.RateLimitAt.Equal(g.clock.now()) {
		t.Errorf("status %+v", us)
	}
}

// A client that leaves while its repo's registry is asked about a blob the
// store holds through another repo gets no answer, and nothing more happens:
// no download of bytes the store already has, on the engine's context, for
// nobody, and no reference (auth spec §16, C1; task review). The HEAD itself
// is a flight on the engine's context and runs to its end.
func TestAClientThatLeavesDuringAConfirmationStartsNoDownload(t *testing.T) {
	g := newRigOf(t,
		repoSpec{name: "docker", ups: []upstreamSpec{{name: "hub"}}},
		repoSpec{name: "mirror", ups: []upstreamSpec{{name: "other"}}},
	)
	body := strings.Repeat("a shared layer ", 3000)
	hex := g.ups["hub"].serveBlob("library/app", body)
	g.prime("/blob/docker/hub/"+hex, blobID("docker", "hub", hex))
	path := blobPath("library/app", hex)
	asked := make(chan struct{})
	here := sync.OnceFunc(func() { close(asked) })
	release := make(chan struct{})
	g.ups["other"].handle(path, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			here()
			<-release
		}
		w.Header().Set("Docker-Content-Digest", "sha256:"+hex)
		http.ServeContent(w, r, "", time.Time{}, strings.NewReader(body))
	})

	cctx, cancel := context.WithCancel(ctx)
	req, _ := http.NewRequestWithContext(cctx, http.MethodGet, g.front.URL+"/blob/mirror/other/"+hex, nil)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if resp, err := http.DefaultClient.Do(req); err == nil {
			resp.Body.Close()
		}
	}()
	<-asked
	cancel()
	<-done
	// The request is over, as the engine sees it, before the registry
	// answers: a 200 now confirms for nobody.
	eventually(t, "the request to be counted", func() bool { return g.tallies.Snapshot()["mirror"].ClientRequests == 1 })
	close(release)
	g.settle()

	if heads, gets := g.ups["other"].requestsOf(http.MethodHead, path), g.ups["other"].requestsOf(http.MethodGet, path); heads != 1 || gets != 0 {
		t.Errorf("the mirror's registry saw %d HEAD and %d GET, want one HEAD and no download", heads, gets)
	}
	if g.held(blobID("mirror", "other", hex)) {
		t.Error("the mirror holds a reference nobody asked for")
	}
	if c := g.tallies.Snapshot()["mirror"]; c.ClientRequests != 1 || c.Errors != 0 || c.Misses != 0 {
		t.Errorf("a client that left while the registry was asked is neither an error nor a miss: %+v", c)
	}
}

// A registry that redirects the HEAD of a blob to a storage back end whose
// signed URL answers 403 to a HEAD has not refused the blob: only its own
// host can (auth spec §16, C1; task review). The request goes the ordinary
// way, and the fill's GET, which the registry serves, decides. A 403 from the
// registry's own host still refuses (TestABlobHeldThroughAnotherRepoIsNot-
// LinkedWithoutItsRegistry).
func TestARedirectTargetCannotRefuseABlob(t *testing.T) {
	g := newRigOf(t,
		repoSpec{name: "docker", ups: []upstreamSpec{{name: "hub"}}},
		repoSpec{name: "mirror", ups: []upstreamSpec{{name: "other", tls: true}}},
	)
	body := strings.Repeat("a shared layer ", 3000)
	hex := g.ups["hub"].serveBlob("library/app", body)
	g.prime("/blob/docker/hub/"+hex, blobID("docker", "hub", hex))
	path := blobPath("library/app", hex)
	var storageHeads atomic.Int32
	storage := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			storageHeads.Add(1)
		}
		http.Error(w, "signature does not match", http.StatusForbidden)
	}))
	defer storage.Close()
	g.ups["other"].handle(path, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			http.Redirect(w, r, storage.URL+"/signed?sig=for-get-only", http.StatusTemporaryRedirect)
			return
		}
		w.Header().Set("Docker-Content-Digest", "sha256:"+hex)
		http.ServeContent(w, r, "", time.Time{}, strings.NewReader(body))
	})

	resp, got := g.mustGet("/blob/mirror/other/" + hex)
	if resp.StatusCode != http.StatusOK || got != body || resp.Header.Get(CacheHeader) != "miss" {
		t.Fatalf("a 403 from a redirect target: status %d, %s, %d bytes", resp.StatusCode, resp.Header.Get(CacheHeader), len(got))
	}
	if n := storageHeads.Load(); n != 1 {
		t.Errorf("the storage back end saw %d HEAD, want the confirmation's one", n)
	}
	if heads, gets := g.ups["other"].requestsOf(http.MethodHead, path), g.ups["other"].requestsOf(http.MethodGet, path); heads != 1 || gets != 1 {
		t.Errorf("the mirror's registry saw %d HEAD and %d GET, want one of each", heads, gets)
	}
	eventually(t, "the mirror's reference", func() bool { return g.held(blobID("mirror", "other", hex)) })
}
