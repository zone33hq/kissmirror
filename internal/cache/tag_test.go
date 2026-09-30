package cache

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/store"
)

const nginxIndex = `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[]}`

func tagID(repo, up, name, tag string) store.ID {
	return store.ID{Repo: repo, Upstream: up, Key: "tags/" + name + "/-/" + tag}
}

func (g *rig) resolveTag(repo, name, tag string) (TagInfo, error) {
	g.t.Helper()
	info, err := g.eng.ResolveTag(ctx, tagRequest(g.repoNamed(repo), name, tag))
	g.settle()
	return info, err
}

// readTag returns the tag object the store holds.
func (g *rig) readTag(id store.ID) (tagBody, *store.Meta) {
	g.t.Helper()
	obj, m, err := g.st.Open(ctx, id)
	if err != nil {
		g.t.Fatalf("the tag object %s: %v", id, err)
	}
	defer obj.Close()
	var t tagBody
	if err := json.NewDecoder(obj).Decode(&t); err != nil {
		g.t.Fatal(err)
	}
	return t, m
}

// commitOrder records the keys the engine commits, in order.
type commitOrder struct {
	store.Store
	mu   sync.Mutex
	keys []string
}

func (c *commitOrder) Commit(ctx context.Context, id store.ID, tmp *os.File, m *store.Meta) error {
	c.mu.Lock()
	c.keys = append(c.keys, id.Key)
	c.mu.Unlock()
	return c.Store.Commit(ctx, id, tmp, m)
}

func dockerRig(t *testing.T) *rig {
	return newRigOf(t, repoSpec{name: "docker", ups: []upstreamSpec{{name: "hub"}}})
}

// The fill of a tag asks with the complete Accept list, verifies the body
// against Docker-Content-Digest, commits the manifest object and then the
// tag object, a small pointer to it (OCI spec §6.3). The manifest is then
// served from the store: the tag route costs one upstream request.
func TestATagIsFilledManifestFirst(t *testing.T) {
	g := dockerRig(t)
	order := &commitOrder{Store: g.eng.store}
	g.eng.store = order
	hex := sum(nginxIndex)
	g.ups["hub"].serveManifest("library/nginx", "latest", ociIndex, nginxIndex)

	info, err := g.resolveTag("docker", "library/nginx", "latest")
	if err != nil {
		t.Fatal(err)
	}
	if info.Upstream != g.upstream("hub") || info.Hex != hex || info.MediaType != ociIndex || info.Size != int64(len(nginxIndex)) || info.Result != Miss {
		t.Fatalf("info %+v", info)
	}
	if a := g.ups["hub"].lastRequest().Header.Get("Accept"); a != AcceptManifests {
		t.Errorf("Accept %q, want the fixed list", a)
	}
	mid, tid := manifestID("docker", "hub", "library/nginx", hex), tagID("docker", "hub", "library/nginx", "latest")
	if want := []string{mid.Key, tid.Key}; strings.Join(order.keys, " ") != strings.Join(want, " ") {
		t.Errorf("commits %q, want %q", order.keys, want)
	}
	m, err := g.st.Stat(ctx, mid)
	if err != nil || m.Kind != store.KindManifest || m.ContentType != ociIndex || m.SHA256 != hex || m.Name != "library/nginx" {
		t.Fatalf("manifest sidecar %+v, %v", m, err)
	}
	tag, tm := g.readTag(tid)
	if tag != (tagBody{Digest: "sha256:" + hex, MediaType: ociIndex, Size: int64(len(nginxIndex))}) {
		t.Errorf("tag object %+v", tag)
	}
	if tm.Kind != store.KindTag || tm.Name != "library/nginx" {
		t.Errorf("tag sidecar %+v", tm)
	}
	for _, id := range []store.ID{mid, tid} {
		if _, ok, _ := g.ix.Get(id.Repo, id.Upstream, id.Key); !ok {
			t.Errorf("%s is not indexed", id)
		}
	}

	resp, got := g.mustGet("/tag/docker/latest?name=library/nginx", "Accept", ociIndex)
	if got != nginxIndex || resp.Header.Get(CacheHeader) != "hit" || resp.Header.Get("Content-Type") != ociIndex ||
		resp.Header.Get("Docker-Content-Digest") != "sha256:"+hex {
		t.Errorf("the tag route: %v", resp.Header)
	}
	resp, _, err = g.do(http.MethodHead, "/tag/docker/latest?name=library/nginx")
	if err != nil || resp.StatusCode != 200 || resp.ContentLength != int64(len(nginxIndex)) || resp.Header.Get("Docker-Content-Digest") != "sha256:"+hex {
		t.Errorf("a HEAD of the tag: %v %v", resp, err)
	}
	if n := g.ups["hub"].totalHits(); n != 1 {
		t.Errorf("%d upstream requests, want the one fill", n)
	}
}

// A fresh tag is a hit that asks nothing. A stale one is revalidated by a
// HEAD with the fixed Accept list: an unchanged digest bumps checked_at and
// downloads nothing (OCI spec §6.3).
func TestATagIsRevalidatedWithAHead(t *testing.T) {
	g := dockerRig(t)
	g.ups["hub"].serveManifest("library/nginx", "latest", ociIndex, nginxIndex)
	path := manifestPath("library/nginx", "latest")
	if _, err := g.resolveTag("docker", "library/nginx", "latest"); err != nil {
		t.Fatal(err)
	}
	info, err := g.resolveTag("docker", "library/nginx", "latest")
	if err != nil || info.Result != Hit || info.Hex != sum(nginxIndex) {
		t.Fatalf("fresh: %+v %v", info, err)
	}
	if n := g.ups["hub"].totalHits(); n != 1 {
		t.Fatalf("a fresh tag asked the upstream: %d requests", n)
	}

	g.advance(2 * time.Hour)
	info, err = g.resolveTag("docker", "library/nginx", "latest")
	if err != nil || info.Result != Hit || info.Hex != sum(nginxIndex) || info.MediaType != ociIndex {
		t.Fatalf("revalidated: %+v %v", info, err)
	}
	if h, get := g.ups["hub"].requestsOf(http.MethodHead, path), g.ups["hub"].requestsOf(http.MethodGet, path); h != 1 || get != 1 {
		t.Errorf("%d HEAD and %d GET, want one HEAD after the first GET", h, get)
	}
	if a := g.ups["hub"].lastRequest().Header.Get("Accept"); a != AcceptManifests {
		t.Errorf("the HEAD's Accept %q", a)
	}
	if _, m := g.readTag(tagID("docker", "hub", "library/nginx", "latest")); !m.CheckedAt.Equal(g.clock.now().Truncate(time.Second)) {
		t.Errorf("checked_at %v, want %v", m.CheckedAt, g.clock.now())
	}
	if _, err := g.resolveTag("docker", "library/nginx", "latest"); err != nil || g.ups["hub"].totalHits() != 2 {
		t.Errorf("a revalidated tag is fresh again: %v, %d requests", err, g.ups["hub"].totalHits())
	}
}

// A tag that moved upstream is seen by the HEAD, fetched, and rewritten; the
// manifest it pointed to stays, for the clients that pinned it.
func TestAMovedTagIsFetchedAgain(t *testing.T) {
	g := dockerRig(t)
	g.ups["hub"].serveManifest("library/nginx", "latest", ociIndex, nginxIndex)
	if _, err := g.resolveTag("docker", "library/nginx", "latest"); err != nil {
		t.Fatal(err)
	}
	moved := strings.Replace(nginxIndex, `[]`, `[{"digest":"sha256:0"}]`, 1)
	g.ups["hub"].serveManifest("library/nginx", "latest", ociIndex, moved)
	g.advance(2 * time.Hour)
	info, err := g.resolveTag("docker", "library/nginx", "latest")
	if err != nil || info.Result != Miss || info.Hex != sum(moved) {
		t.Fatalf("%+v %v", info, err)
	}
	if tag, _ := g.readTag(tagID("docker", "hub", "library/nginx", "latest")); tag.Digest != "sha256:"+sum(moved) {
		t.Errorf("the tag object still says %s", tag.Digest)
	}
	for _, body := range []string{nginxIndex, moved} {
		if !g.held(manifestID("docker", "hub", "library/nginx", sum(body))) {
			t.Errorf("manifest %s is not held", sum(body)[:12])
		}
	}
}

// A HEAD that gives no digest cannot confirm anything: the tag is fetched.
func TestAHeadWithoutADigestFallsBackToAGet(t *testing.T) {
	g := dockerRig(t)
	g.ups["hub"].serveManifest("library/nginx", "latest", ociIndex, nginxIndex)
	if _, err := g.resolveTag("docker", "library/nginx", "latest"); err != nil {
		t.Fatal(err)
	}
	g.ups["hub"].handle(manifestPath("library/nginx", "latest"), func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", ociIndex)
		if r.Method == http.MethodGet {
			io.WriteString(w, nginxIndex)
		}
	})
	g.advance(2 * time.Hour)
	info, err := g.resolveTag("docker", "library/nginx", "latest")
	if err != nil || info.Hex != sum(nginxIndex) {
		t.Fatalf("%+v %v", info, err)
	}
	if n := g.ups["hub"].requestsOf(http.MethodGet, manifestPath("library/nginx", "latest")); n != 2 {
		t.Errorf("%d GET, want the fill and the one after the HEAD", n)
	}
}

// An upstream that fails leaves the last known tag in force: stale. A name
// pinned to an upstream whose breaker is open gets it too, without a request.
func TestAStaleTagWhileTheUpstreamFails(t *testing.T) {
	g := newRigOf(t, repoSpec{name: "docker", ups: []upstreamSpec{{name: "private", names: []string{"myco/*"}}, {name: "hub"}}})
	g.ups["private"].serveManifest("myco/app", "v1", ociManifest, `{"schemaVersion":2}`)
	if _, err := g.resolveTag("docker", "myco/app", "v1"); err != nil {
		t.Fatal(err)
	}
	g.ups["private"].setDown(true)
	g.advance(2 * time.Hour)
	for i := 0; i < 5; i++ { // five failures open the breaker
		info, err := g.resolveTag("docker", "myco/app", "v1")
		if err != nil || info.Result != Stale || info.Hex != sum(`{"schemaVersion":2}`) || info.Upstream.Name != "private" {
			t.Fatalf("attempt %d: %+v %v", i, info, err)
		}
	}
	if !g.eng.client("docker", g.upstream("private")).BreakerOpen() {
		t.Fatal("the breaker should be open")
	}
	before := g.ups["private"].totalHits()
	info, err := g.resolveTag("docker", "myco/app", "v1")
	if err != nil || info.Result != Stale {
		t.Fatalf("breaker open: %+v %v", info, err)
	}
	if g.ups["private"].totalHits() != before || g.ups["hub"].totalHits() != 0 {
		t.Error("an open breaker asks nothing, and a pinned name never reaches another upstream")
	}
	// Nothing held and the upstream failing: 502.
	if _, err := g.resolveTag("docker", "myco/other", "v1"); !errors.Is(err, ErrUpstream) {
		t.Errorf("got %v, want ErrUpstream", err)
	}
}

// A tag the upstream does not have is ErrNotFound, remembered per tag for
// not_found_ttl, and a held copy goes when the upstream says it is gone.
func TestATagNotFound(t *testing.T) {
	g := dockerRig(t)
	if _, err := g.resolveTag("docker", "library/nginx", "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("got %v, want ErrNotFound", err)
	}
	if _, err := g.resolveTag("docker", "library/nginx", "nope"); !errors.Is(err, ErrNotFound) || g.ups["hub"].totalHits() != 1 {
		t.Errorf("the second lookup is answered by the negative cache: %v, %d requests", err, g.ups["hub"].totalHits())
	}
	g.ups["hub"].serveManifest("library/nginx", "latest", ociIndex, nginxIndex)
	if _, err := g.resolveTag("docker", "library/nginx", "latest"); err != nil {
		t.Fatalf("another tag of the same image is its own entry: %v", err)
	}
	g.ups["hub"].remove(manifestPath("library/nginx", "latest"))
	g.advance(2 * time.Hour)
	if _, err := g.resolveTag("docker", "library/nginx", "latest"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("got %v, want ErrNotFound", err)
	}
	if g.held(tagID("docker", "hub", "library/nginx", "latest")) {
		t.Error("a tag the upstream no longer has is deleted")
	}
}

// Only a clean 404 moves to the next candidate (step-1 spec §6.1).
func TestATagFallsThroughToTheNextCandidate(t *testing.T) {
	g := newRigOf(t, repoSpec{name: "docker", ups: []upstreamSpec{{name: "first"}, {name: "second"}}})
	g.ups["second"].serveManifest("library/nginx", "latest", ociIndex, nginxIndex)
	info, err := g.resolveTag("docker", "library/nginx", "latest")
	if err != nil || info.Upstream.Name != "second" || info.Result != Miss {
		t.Fatalf("%+v %v", info, err)
	}
	if !g.held(manifestID("docker", "second", "library/nginx", sum(nginxIndex))) {
		t.Error("the manifest is held under the upstream that answered")
	}
}

// A registry that refuses an image even with a token it issued, as Docker
// Hub answers 401 for an image that does not exist or is private, or one that
// answers 403, is saying "not found" for that name (review 1, F2): the next
// candidate is asked, the answer is remembered for not_found_ttl, and a tag
// nobody has is a 404 recorded as not found, not a 502.
func TestARegistryThatRefusesTheImageMeansNotFound(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			g := newRigOf(t, repoSpec{name: "docker", ups: []upstreamSpec{{name: "first"}, {name: "second"}}})
			rec := g.record()
			first := g.ups["first"]
			first.handle("/token", func(w http.ResponseWriter, r *http.Request) {
				io.WriteString(w, `{"token":"issued"}`)
			})
			for _, tag := range []string{"latest", "gone"} {
				first.handle(manifestPath("myco/app", tag), func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("WWW-Authenticate", `Bearer realm="`+first.URL+`/token",service="registry.test",scope="repository:myco/app:pull",error="insufficient_scope"`)
					http.Error(w, `{"errors":[{"code":"UNAUTHORIZED"}]}`, status)
				})
			}
			g.ups["second"].serveManifest("myco/app", "latest", ociIndex, nginxIndex)

			info, err := g.resolveTag("docker", "myco/app", "latest")
			if err != nil || info.Upstream.Name != "second" {
				t.Fatalf("%+v %v, want the second candidate's tag", info, err)
			}
			path := manifestPath("myco/app", "gone")
			for i := 0; i < 2; i++ {
				resp, _, err := g.get("/tag/docker/gone?name=myco/app")
				if err != nil || resp.StatusCode != http.StatusNotFound {
					t.Fatalf("request %d: %v %v, want a 404", i, resp, err)
				}
				if o, _ := rec.last(t); o.Result != NotFound {
					t.Errorf("request %d recorded %q, want %q", i, o.Result, NotFound)
				}
				g.settle()
			}
			// One lookup reached the first registry: two requests for a 401
			// (the challenge, then the retry with the token), one for a 403.
			want := 1
			if status == http.StatusUnauthorized {
				want = 2
			}
			if n := first.hitsOf(path); n != want {
				t.Errorf("the first registry was asked %d times, want %d: the refusal is remembered", n, want)
			}
		})
	}
}

// A token realm that refuses the scope is the only place where some
// registries say "not found": ghcr.io's realm answers 403 for an unknown or
// private repository, and the registry is never asked with a token (OCI spec
// §7.1, §15). That refusal is a 404 recorded as not found, remembered as a
// negative entry, asked of the next candidate when there is one; it is
// neither retried nor an upstream failure.
func TestARealmThatRefusesTheScopeMeansNotFound(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			g := newRigOf(t,
				repoSpec{name: "ghcr", ups: []upstreamSpec{{name: "gh"}}},
				repoSpec{name: "docker", ups: []upstreamSpec{{name: "first"}, {name: "second"}}})
			rec := g.record()
			for _, name := range []string{"gh", "first"} {
				u := g.ups[name]
				u.handle("/token", func(w http.ResponseWriter, r *http.Request) {
					http.Error(w, `{"errors":[{"code":"DENIED","message":"requested access to the resource is denied"}]}`, status)
				})
				for _, image := range []string{"owner/typo", "myco/app"} {
					u.handle(manifestPath(image, "latest"), func(w http.ResponseWriter, r *http.Request) {
						w.Header().Set("WWW-Authenticate", `Bearer realm="`+u.URL+`/token",service="registry.test",scope="repository:`+image+`:pull"`)
						http.Error(w, `{"errors":[{"code":"UNAUTHORIZED"}]}`, http.StatusUnauthorized)
					})
				}
			}
			g.ups["second"].serveManifest("myco/app", "latest", ociIndex, nginxIndex)

			// One candidate: a 404, not found, remembered.
			path := manifestPath("owner/typo", "latest")
			for i := 0; i < 2; i++ {
				resp, _, err := g.get("/tag/ghcr/latest?name=owner/typo")
				if err != nil || resp.StatusCode != http.StatusNotFound || resp.Header.Get(CacheHeader) != "notfound" {
					t.Fatalf("request %d: %v %v, want a 404 not found", i, resp, err)
				}
				if o, _ := rec.last(t); o.Result != NotFound {
					t.Errorf("request %d recorded %q, want %q", i, o.Result, NotFound)
				}
				g.settle()
			}
			if n, m := g.ups["gh"].hitsOf(path), g.ups["gh"].hitsOf("/token"); n != 1 || m != 1 {
				t.Errorf("the registry was asked %d times and its realm %d, want once each: no retry, then the negative entry", n, m)
			}
			if c := g.countsOf("ghcr", 2); c.UpstreamErrors != 0 {
				t.Errorf("tallies %+v: a refused scope is not an upstream failure", c)
			}
			for _, ev := range g.events.Recent() {
				t.Errorf("event %+v", ev)
			}

			// Two candidates: the second one answers.
			info, err := g.resolveTag("docker", "myco/app", "latest")
			if err != nil || info.Upstream.Name != "second" {
				t.Fatalf("%+v %v, want the second candidate's tag", info, err)
			}
			if n := g.ups["first"].hitsOf(manifestPath("myco/app", "latest")); n != 1 {
				t.Errorf("the first registry was asked %d times, want once", n)
			}
		})
	}
}

// A 401 without a Bearer challenge is the Basic authentication of step 1
// refusing the configured credentials: a misconfiguration, not an answer
// about the image. It stays an upstream failure, so that it shows as one.
func TestABasicAuthRefusalIsAnUpstreamFailure(t *testing.T) {
	g := newRigOf(t, repoSpec{name: "docker", ups: []upstreamSpec{{name: "first"}, {name: "second"}}})
	g.ups["first"].handle(manifestPath("myco/app", "latest"), func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("WWW-Authenticate", `Basic realm="nexus"`)
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	})
	g.ups["second"].serveManifest("myco/app", "latest", ociIndex, nginxIndex)
	if _, err := g.resolveTag("docker", "myco/app", "latest"); !errors.Is(err, ErrUpstream) {
		t.Errorf("got %v, want ErrUpstream", err)
	}
	if g.ups["second"].totalHits() != 0 {
		t.Error("a failure does not move to the next candidate")
	}
}

// A Bearer challenge whose realm is no http(s) URL is no challenge to
// answer (the upstream client's rule since the hf format, AI spec §5.4):
// the realm is never asked, and the 401, which still carries a Bearer
// challenge, is read like a registry's refusal of the image, a 404 that is
// remembered and moves to the next candidate, where it used to be an
// upstream failure (the review of Plan U, U-M5; OCI spec §7.1 as amended).
// No registry known to the mirror answers so, and docker could not use such
// a realm either.
func TestAnOddRealmIsReadAsNotFound(t *testing.T) {
	g := newRigOf(t, repoSpec{name: "docker", ups: []upstreamSpec{{name: "first"}, {name: "second"}}})
	g.ups["first"].handle(manifestPath("myco/app", "latest"), func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("WWW-Authenticate", `Bearer realm="x"`)
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	})
	g.ups["second"].serveManifest("myco/app", "latest", ociIndex, nginxIndex)
	if _, err := g.resolveTag("docker", "myco/app", "latest"); err != nil {
		t.Fatalf("got %v, want the second registry's tag", err)
	}
	if n := g.ups["first"].totalHits(); n != 1 {
		t.Errorf("the first registry was asked %d times, want once: no realm, no retry", n)
	}
	if _, ok := g.eng.negative.Get("docker", "first", "myco/app:latest"); !ok {
		t.Error("the 401 is remembered as a not found")
	}
}

// A body that does not match the Docker-Content-Digest the upstream sent is
// an upstream failure, and so is a digest that is not sha256: nothing is
// stored (the brief's ruling on spec §6.1: sha256 only).
func TestATagWhoseDigestDoesNotHold(t *testing.T) {
	for name, digest := range map[string]string{
		"mismatch": "sha256:" + sum("something else"),
		"sha512":   "sha512:" + strings.Repeat("ab", 64),
		"garbage":  "sha256:XYZ",
	} {
		t.Run(name, func(t *testing.T) {
			g := dockerRig(t)
			g.ups["hub"].handle(manifestPath("library/nginx", "latest"), func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", ociIndex)
				w.Header().Set("Docker-Content-Digest", digest)
				io.WriteString(w, nginxIndex)
			})
			if _, err := g.resolveTag("docker", "library/nginx", "latest"); !errors.Is(err, ErrUpstream) {
				t.Fatalf("got %v, want ErrUpstream", err)
			}
			if g.held(tagID("docker", "hub", "library/nginx", "latest")) || g.held(manifestID("docker", "hub", "library/nginx", sum(nginxIndex))) {
				t.Error("nothing may be stored")
			}
		})
	}
}

// Without Content-Type, the media type of the tag comes from the manifest's
// own mediaType field, and failing that it is the OCI manifest type.
func TestATagWithoutAContentType(t *testing.T) {
	g := dockerRig(t)
	g.ups["hub"].serveManifest("library/nginx", "latest", "", nginxIndex)
	g.ups["hub"].serveManifest("library/nginx", "bare", "", `{"schemaVersion":2}`)
	if info, err := g.resolveTag("docker", "library/nginx", "latest"); err != nil || info.MediaType != ociIndex {
		t.Errorf("%+v %v", info, err)
	}
	info, err := g.resolveTag("docker", "library/nginx", "bare")
	if err != nil || info.MediaType != ociManifest {
		t.Errorf("%+v %v", info, err)
	}
	if m, _ := g.st.Stat(ctx, manifestID("docker", "hub", "library/nginx", info.Hex)); m == nil || m.ContentType != ociManifest {
		t.Errorf("manifest sidecar %+v", m)
	}
}

// The deny list applies to the image name, before anything is asked.
func TestADeniedTag(t *testing.T) {
	g := dockerRig(t)
	g.repo.Deny = []string{"library/*"}
	if _, err := g.resolveTag("docker", "library/nginx", "latest"); !errors.Is(err, ErrDenied) {
		t.Errorf("got %v, want ErrDenied", err)
	}
	if g.ups["hub"].totalHits() != 0 {
		t.Error("a denied name reached the upstream")
	}
}

// Concurrent lookups of one tag share one upstream request.
func TestConcurrentTagLookupsShareOneRequest(t *testing.T) {
	g := dockerRig(t)
	release := make(chan struct{})
	g.ups["hub"].handle(manifestPath("library/nginx", "latest"), func(w http.ResponseWriter, r *http.Request) {
		<-release
		w.Header().Set("Content-Type", ociIndex)
		io.WriteString(w, nginxIndex)
	})
	var wg sync.WaitGroup
	var failures atomic.Int32
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			info, err := g.eng.ResolveTag(ctx, tagRequest(g.repo, "library/nginx", "latest"))
			if err != nil || info.Hex != sum(nginxIndex) {
				failures.Add(1)
			}
		}()
	}
	eventually(t, "the request to reach the upstream", func() bool { return g.ups["hub"].totalHits() == 1 })
	close(release)
	wg.Wait()
	if failures.Load() != 0 || g.ups["hub"].totalHits() != 1 {
		t.Errorf("%d failures, %d upstream requests", failures.Load(), g.ups["hub"].totalHits())
	}
}

// A tag resolved from the store whose manifest is gone and cannot be fetched
// is a 502, like any fill that fails.
func TestATagWhoseManifestCannotBeFetchedIs502(t *testing.T) {
	g := dockerRig(t)
	g.ups["hub"].serveManifest("library/nginx", "latest", ociIndex, nginxIndex)
	if _, err := g.resolveTag("docker", "library/nginx", "latest"); err != nil {
		t.Fatal(err)
	}
	if err := g.eng.Delete(ctx, manifestID("docker", "hub", "library/nginx", sum(nginxIndex))); err != nil {
		t.Fatal(err)
	}
	g.ups["hub"].handle(manifestPath("library/nginx", "sha256:"+sum(nginxIndex)), func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	resp, _, err := g.getOnce("/tag/docker/latest?name=library/nginx")
	if err != nil || resp.StatusCode != http.StatusBadGateway || resp.Header.Get(CacheHeader) != "error" {
		t.Fatalf("%v %v", resp, err)
	}
}

// A manifest answered under a tag URL says no-cache, not immutable: the tag
// moves, and a caching proxy or a CDN in front of the mirror must ask again
// rather than pin the tag for a year while the mirror revalidates it every
// ttl (OCI spec §6.2, §6.3). The same manifest under its digest URL keeps the
// immutable header. Both carry Docker-Content-Digest, on a store hit and on a
// fill streamed to the client.
func TestAManifestUnderATagURLIsNotImmutable(t *testing.T) {
	g := dockerRig(t)
	g.ups["hub"].serveManifest("library/nginx", "latest", ociIndex, nginxIndex)
	hex := sum(nginxIndex)
	g.ups["hub"].serveManifest("library/nginx", "sha256:"+hex, ociIndex, nginxIndex)
	mid := manifestID("docker", "hub", "library/nginx", hex)
	tagPath := "/tag/docker/latest?name=library/nginx"
	digestPath := "/manifest/docker/hub/" + hex + "?name=library/nginx"
	check := func(what, path, wantCache, wantResult string) {
		t.Helper()
		resp, got := g.mustGet(path)
		if resp.StatusCode != 200 || got != nginxIndex {
			t.Fatalf("%s: %d %q", what, resp.StatusCode, got)
		}
		if cc := resp.Header.Get("Cache-Control"); cc != wantCache {
			t.Errorf("%s: Cache-Control %q, want %q", what, cc, wantCache)
		}
		if d := resp.Header.Get("Docker-Content-Digest"); d != "sha256:"+hex {
			t.Errorf("%s: Docker-Content-Digest %q", what, d)
		}
		if res := resp.Header.Get(CacheHeader); res != wantResult {
			t.Errorf("%s: %s %q, want %q", what, CacheHeader, res, wantResult)
		}
		g.settle()
	}
	evict := func() {
		t.Helper()
		if err := g.eng.Delete(ctx, mid); err != nil {
			t.Fatal(err)
		}
	}

	// The tag's own fill stores the manifest, which is then served from the
	// store; the second request finds both fresh.
	check("the tag filled", tagPath, "no-cache", "hit")
	check("the tag held", tagPath, "no-cache", "hit")
	check("the digest held", digestPath, immutableCache, "hit")
	// The manifest evicted under a held tag is filled and streamed.
	evict()
	check("the tag's manifest streamed", tagPath, "no-cache", "miss")
	evict()
	check("the digest's manifest streamed", digestPath, immutableCache, "miss")
}
