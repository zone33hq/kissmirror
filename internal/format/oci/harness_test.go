package oci

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/cache"
	"github.com/zone33hq/kissmirror/internal/config"
)

// fakeEngine stands for the cache engine: it keeps every request the format
// makes of it and answers the way the test scripts. Like the real engine, it
// records the requests it answers itself, so that a test can check that
// every request is counted once, by whichever side answered it.
type fakeEngine struct {
	mu          sync.Mutex
	blobs       []cache.BlobRequest
	manifests   []cache.ManifestRequest
	tags        []cache.TagRequest
	passthrough []cache.LookupRequest
	recorded    []recorded

	// manifest writes the answer to a manifest request; nil answers 200
	// with a small body.
	manifest func(w http.ResponseWriter, r *http.Request, q cache.ManifestRequest) cache.Outcome
	// tag resolves a tag; nil resolves every tag to tagHex on the first
	// candidate upstream.
	tag func(q cache.TagRequest) (cache.TagInfo, error)
	// link is the Link header a pass-through relays, as the upstream wrote
	// it; empty for none.
	link string
}

type recorded struct {
	repo string
	out  cache.Outcome
}

var tagHex = strings.Repeat("7a", 32)

func (e *fakeEngine) ServeBlob(w http.ResponseWriter, r *http.Request, q cache.BlobRequest) cache.Outcome {
	e.mu.Lock()
	e.blobs = append(e.blobs, q)
	e.mu.Unlock()
	return e.answer(w, r, q.Repo.Name, q.Upstream.Name, "application/octet-stream", "blob")
}

func (e *fakeEngine) ServeManifest(w http.ResponseWriter, r *http.Request, q cache.ManifestRequest) cache.Outcome {
	e.mu.Lock()
	e.manifests = append(e.manifests, q)
	script := e.manifest
	e.mu.Unlock()
	if script != nil {
		out := script(w, r, q)
		e.Record(r, q.Repo.Name, out, 0)
		return out
	}
	return e.answer(w, r, q.Repo.Name, q.Upstream.Name, "application/vnd.oci.image.manifest.v1+json", "{}")
}

func (e *fakeEngine) ResolveTag(_ context.Context, q cache.TagRequest) (cache.TagInfo, error) {
	e.mu.Lock()
	e.tags = append(e.tags, q)
	script := e.tag
	e.mu.Unlock()
	if script != nil {
		return script(q)
	}
	up := cache.Candidates(q.Repo, q.Name)[0]
	return cache.TagInfo{Upstream: up, Hex: tagHex, MediaType: "application/vnd.oci.image.index.v1+json", Size: 2, Result: cache.Hit}, nil
}

func (e *fakeEngine) ServePassthrough(w http.ResponseWriter, r *http.Request, q cache.LookupRequest) cache.Outcome {
	e.mu.Lock()
	e.passthrough = append(e.passthrough, q)
	link := e.link
	e.mu.Unlock()
	if link != "" {
		w.Header().Set("Link", link)
	}
	return e.answer(w, r, q.Repo.Name, q.Repo.Upstreams[0].Name, "application/json", `{"tags":[]}`)
}

func (e *fakeEngine) Record(_ *http.Request, repo string, out cache.Outcome, _ time.Duration) {
	e.mu.Lock()
	e.recorded = append(e.recorded, recorded{repo, out})
	e.mu.Unlock()
}

func (e *fakeEngine) answer(w http.ResponseWriter, r *http.Request, repo, upstream, ct, body string) cache.Outcome {
	w.Header().Set("Content-Type", ct)
	w.Header().Set(cache.CacheHeader, string(cache.Hit))
	w.WriteHeader(http.StatusOK)
	n := 0
	if r.Method != http.MethodHead {
		n, _ = io.WriteString(w, body)
	}
	out := cache.Outcome{Result: cache.Hit, Status: http.StatusOK, Upstream: upstream, Bytes: int64(n)}
	e.Record(r, repo, out, 0)
	return out
}

// lastManifest is the last manifest request the format made.
func (e *fakeEngine) lastManifest(t *testing.T) cache.ManifestRequest {
	t.Helper()
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.manifests) == 0 {
		t.Fatal("no manifest was asked for")
	}
	return e.manifests[len(e.manifests)-1]
}

func (e *fakeEngine) lastBlob(t *testing.T) cache.BlobRequest {
	t.Helper()
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.blobs) == 0 {
		t.Fatal("no blob was asked for")
	}
	return e.blobs[len(e.blobs)-1]
}

func (e *fakeEngine) records() []recorded {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]recorded(nil), e.recorded...)
}

// Upstreams of the tests: Docker Hub with its library/ prefix, a second
// public registry, and a private registry pinned to one namespace.
func hubUpstream() *config.Upstream {
	return &config.Upstream{Name: "docker.io", URL: "https://registry-1.docker.io/", LibraryPrefix: true}
}

func mirrorUpstream() *config.Upstream {
	return &config.Upstream{Name: "mirror", URL: "https://mirror.example/"}
}

func nexusUpstream() *config.Upstream {
	return &config.Upstream{Name: "nexus", URL: "https://nexus.corp:8083/", Names: []string{"myco/*"}}
}

func ociRepo(name string, ups ...*config.Upstream) *config.Repo {
	return &config.Repo{Name: name, Format: config.FormatOCI, Upstreams: ups}
}

// rig is the format over a fake engine, and one repo's handler.
type rig struct {
	t    *testing.T
	eng  *fakeEngine
	f    *Format
	repo *config.Repo
	h    http.Handler
}

func newRig(t *testing.T, repo *config.Repo) *rig {
	t.Helper()
	eng := &fakeEngine{}
	f := newFormat(eng)
	return &rig{t: t, eng: eng, f: f, repo: repo, h: f.Handler(repo)}
}

// do sends one request to the repo's handler, header given as name, value
// pairs.
func (g *rig) do(method, path string, header ...string) *httptest.ResponseRecorder {
	g.t.Helper()
	req := httptest.NewRequest(method, path, nil)
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	rec := httptest.NewRecorder()
	g.h.ServeHTTP(rec, req)
	return rec
}

// trackingRecorder is a recorder that says whether anything at all was sent,
// for the tests about a client that went away.
type trackingRecorder struct {
	*httptest.ResponseRecorder
	wrote bool
}

func newRecorder() *trackingRecorder {
	return &trackingRecorder{ResponseRecorder: httptest.NewRecorder()}
}

func (r *trackingRecorder) WriteHeader(status int) {
	r.wrote = true
	r.ResponseRecorder.WriteHeader(status)
}

func (r *trackingRecorder) Write(p []byte) (int, error) {
	r.wrote = true
	return r.ResponseRecorder.Write(p)
}
