package fixture

import (
	"bytes"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
)

// Registry is the fixture of the oci rows (OCI spec §10): the pull side of the
// distribution API over generated images, with the modes the public
// registries have (Bearer tokens from a realm, Basic auth, blob downloads
// redirected to a CDN on another port, Docker Hub's rate-limit headers and
// its library/ namespace) and the slow or cut bodies the crash suite needs.
// It never reaches the network, and it counts every request so that a row can
// assert what a client made KissMirror ask for.
//
// Counts are keyed by request path for an answered GET, "HEAD <path>" for an
// answered HEAD, "401 <method> <path>" for a request refused for want of
// credentials, and "/token?scope=<scope>" for a token issued: "one upstream
// download per blob" is then one count per blob path, whatever the auth
// round trips around it.
type Registry struct {
	Headers // what it and its CDN were sent: the matrix greps it for client tokens

	opts RegistryOptions

	mu      sync.Mutex
	repos   map[string]*ociRepo // by served name
	blobs   map[string]Content  // every blob of every repository, by digest
	counts  map[string]int
	tokens  map[string]string // token -> the scope it was issued for
	issued  int
	sawAuth bool
	mode    BodyMode
	release chan struct{}
	begun   chan string

	srv *httptest.Server
	cdn *httptest.Server
}

// RegistryOptions configures a registry fixture.
type RegistryOptions struct {
	// Families are the image sets served, each deterministic in its name.
	Families []string
	// LibraryPrefix serves the one-segment image of a family under
	// library/, like Docker Hub, and the bare name not at all: the mirror's
	// normalisation (OCI spec §4.2) is then what makes a bare name work.
	LibraryPrefix bool
	// DockerMediaTypes serves manifests, lists, configs and layers under the
	// Docker media types instead of the OCI ones. The blobs are the same bytes.
	DockerMediaTypes bool
	// Bearer answers every request without a valid token with a Bearer
	// challenge whose realm is this registry's /token (OCI spec §7.1).
	Bearer bool
	// Service is the challenge's service; "fixture" when empty.
	Service string
	// Username and Password, when set, are required as Basic credentials: on
	// /token in Bearer mode, which is how an account raises Docker Hub's
	// limit, and on every request otherwise, which is a private registry.
	Username, Password string
	// BlobRedirect answers a blob request with a 307 to a second server, the
	// "CDN", on another port, which serves the bytes and records whether it
	// was ever sent an Authorization header (OCI spec §7.2).
	BlobRedirect bool
	// RateLimit, when set, is sent on every manifest answer the way Docker
	// Hub sends it (OCI spec §7.3).
	RateLimit *RateLimit
	// RefuseBlobHEAD answers every HEAD of a blob 401, token or not, and
	// serves its GET, as ECR Public does (seen on 2026-12-09; auth spec §18).
	RefuseBlobHEAD bool
}

// RateLimit is Docker Hub's pull budget as its headers state it.
type RateLimit struct{ Limit, Remaining int64 }

// BodyMode is how blob bodies are sent.
type BodyMode int

const (
	// BodyWhole sends every body whole: the normal case.
	BodyWhole BodyMode = iota
	// BodySlow sends the first half of a blob's body, flushes it, reports its
	// path on Begun and holds the rest until Release: every client of that
	// blob is then certainly in the middle of a download.
	BodySlow
	// BodyCut sends the first half of a blob's body and drops the
	// connection: a transfer that breaks.
	BodyCut
)

// ociRepo is one repository of the registry: its tags and everything it
// holds by digest.
type ociRepo struct {
	tags      map[string]string  // tag -> index digest
	manifests map[string]Content // indexes and platform manifests, by digest
	blobs     map[string]bool    // the digests of its blobs
	images    map[string]*Image  // index digest -> image
}

// ManifestPath, BlobPath and CDNPath are the request paths a count is kept
// under, so that a row asserts on them without spelling URLs itself.
func ManifestPath(name, ref string) string { return "/v2/" + name + "/manifests/" + ref }
func BlobPath(name, digest string) string  { return "/v2/" + name + "/blobs/" + digest }
func CDNPath(digest string) string         { return "/cdn/sha256/" + strings.TrimPrefix(digest, "sha256:") }

// HeadKey is the count of an answered HEAD of path.
func HeadKey(path string) string { return "HEAD " + path }

// UnauthorisedKey is the count of requests refused for want of credentials.
func UnauthorisedKey(method, path string) string { return "401 " + method + " " + path }

// Scope is the pull scope of a repository, as a Bearer challenge names it.
func Scope(name string) string { return "repository:" + name + ":pull" }

// TokenKey is the count of tokens issued for a scope.
func TokenKey(scope string) string { return "/token?scope=" + scope }

// NewRegistry builds a registry and its images without starting a listener.
func NewRegistry(o RegistryOptions) *Registry {
	if o.Service == "" {
		o.Service = "fixture"
	}
	r := &Registry{
		opts:    o,
		repos:   map[string]*ociRepo{},
		blobs:   map[string]Content{},
		counts:  map[string]int{},
		tokens:  map[string]string{},
		release: make(chan struct{}),
		begun:   make(chan string, 64),
	}
	mt := typesFor(o.DockerMediaTypes)
	for _, f := range o.Families {
		v1 := buildImage(f, appVariant(f, "1"), mt)
		v2 := buildImage(f, appVariant(f, "2"), mt)
		r.add(AppName(f), map[string]*Image{"latest": v1, "1.0": v1, "2.0": v2})
		r.add(BaseName(f), map[string]*Image{"latest": buildImage(f, baseVariant(f), mt)})
		r.add(r.SingleName(f), map[string]*Image{"latest": buildImage(f, singleVariant(f), mt)})
		r.add(DockerNamespaceName(f), map[string]*Image{"latest": v2})
	}
	return r
}

func (r *Registry) add(name string, tags map[string]*Image) {
	repo := &ociRepo{tags: map[string]string{}, manifests: map[string]Content{}, blobs: map[string]bool{},
		images: map[string]*Image{}}
	for tag, im := range tags {
		repo.tags[tag] = im.Index.Digest
		repo.images[im.Index.Digest] = im
		repo.manifests[im.Index.Digest] = im.Index
		for _, p := range im.Platforms {
			repo.manifests[p.Manifest.Digest] = p.Manifest
			for _, b := range p.Blobs() {
				repo.blobs[b.Digest] = true
				r.blobs[b.Digest] = b
			}
		}
	}
	r.repos[name] = repo
}

// StartRegistry runs a registry, and its CDN when blobs are redirected, on
// loopback listeners for the duration of the test. Only KissMirror talks to
// them, so loopback is enough.
func StartRegistry(t testing.TB, o RegistryOptions) *Registry {
	t.Helper()
	r := NewRegistry(o)
	r.srv = httptest.NewServer(r.wrap(r.Handler()))
	if o.BlobRedirect {
		r.cdn = httptest.NewServer(r.wrap(http.HandlerFunc(r.serveCDN)))
	}
	t.Cleanup(r.Stop)
	return r
}

// URL is the registry's base URL, what an upstream entry points at.
func (r *Registry) URL() string {
	if r.srv == nil {
		return ""
	}
	return r.srv.URL
}

// CDNURL is the base URL blob redirects lead to, empty without BlobRedirect.
func (r *Registry) CDNURL() string {
	if r.cdn == nil {
		return ""
	}
	return r.cdn.URL
}

// Stop closes the listeners. The counts stay readable afterwards. A held
// body is let go first, so that closing the server does not wait on it.
func (r *Registry) Stop() {
	r.Release()
	if r.srv != nil {
		r.srv.Close()
		r.srv = nil
	}
	if r.cdn != nil {
		r.cdn.Close()
		r.cdn = nil
	}
}

// SingleName is the name the one-segment image of a family is served under.
func (r *Registry) SingleName(family string) string {
	if r.opts.LibraryPrefix {
		return "library/" + family
	}
	return family
}

// Image is what a reference of a repository resolves to now: a tag, which
// MoveTag may have moved, or an index digest. Nil when there is none.
func (r *Registry) Image(name, ref string) *Image {
	r.mu.Lock()
	defer r.mu.Unlock()
	repo := r.repos[name]
	if repo == nil {
		return nil
	}
	if d, ok := repo.tags[ref]; ok {
		ref = d
	}
	return repo.images[ref]
}

// MoveTag points a tag at another index of the same repository, which is how
// a registry publishes a new version under an old tag (OCI spec §6.3).
func (r *Registry) MoveTag(name, tag, digest string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	repo := r.repos[name]
	if repo == nil {
		return fmt.Errorf("fixture: no repository %q", name)
	}
	if repo.images[digest] == nil {
		return fmt.Errorf("fixture: %s holds no index %s", name, digest)
	}
	repo.tags[tag] = digest
	return nil
}

// Snapshot is the request counter as it stands.
func (r *Registry) Snapshot() Counts {
	r.mu.Lock()
	defer r.mu.Unlock()
	return Counts(maps.Clone(r.counts))
}

// CDNSawAuth reports whether the CDN was ever sent an Authorization header,
// which the mirror must drop on a blob redirect (OCI spec §7.2).
func (r *Registry) CDNSawAuth() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sawAuth
}

// SetBodyMode changes how blob bodies are sent from now on.
func (r *Registry) SetBodyMode(m BodyMode) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.mode = m
	if m == BodySlow {
		select {
		case <-r.release:
			r.release = make(chan struct{})
		default:
		}
	}
}

// Begun delivers the path of every slow body once its first half is out.
func (r *Registry) Begun() <-chan string { return r.begun }

// Release lets every held body finish and sends whole bodies from then on.
func (r *Registry) Release() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.mode = BodyWhole
	select {
	case <-r.release:
	default:
		close(r.release)
	}
}

func (r *Registry) count(key string) {
	r.mu.Lock()
	r.counts[key]++
	r.mu.Unlock()
}

// Handler is the registry as an http.Handler.
func (r *Registry) Handler() http.Handler {
	return http.HandlerFunc(r.serve)
}

func (r *Registry) serve(w http.ResponseWriter, req *http.Request) {
	path := req.URL.Path
	if path == "/token" {
		r.serveToken(w, req)
		return
	}
	if req.Method != http.MethodGet && req.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		registryError(w, http.StatusMethodNotAllowed, "UNSUPPORTED", "the fixture serves pulls only", nil)
		return
	}
	if path == "/v2/" || path == "/v2" {
		if !r.authorised(w, req, "") {
			return
		}
		r.countAnswer(req)
		w.Header().Set("Docker-Distribution-API-Version", "registry/2.0")
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte("{}\n"))
		return
	}
	rest, ok := strings.CutPrefix(path, "/v2/")
	if !ok {
		http.NotFound(w, req)
		return
	}
	name, kind, ref := splitRoute(rest)
	if name == "" {
		registryError(w, http.StatusNotFound, "NAME_INVALID", "not a distribution API path", nil)
		return
	}
	if !r.authorised(w, req, name) {
		return
	}
	r.countAnswer(req)
	r.mu.Lock()
	repo := r.repos[name]
	r.mu.Unlock()
	w.Header().Set("Docker-Distribution-API-Version", "registry/2.0")
	if repo == nil {
		registryError(w, http.StatusNotFound, "NAME_UNKNOWN", "repository name not known to registry", map[string]string{"name": name})
		return
	}
	switch kind {
	case "manifests":
		r.serveManifest(w, req, repo, ref)
	case "blobs":
		r.serveBlob(w, req, name, repo, ref)
	case "tags":
		r.serveTags(w, name, repo)
	default:
		registryError(w, http.StatusNotFound, "UNSUPPORTED", "the fixture has no "+kind, nil)
	}
}

// splitRoute cuts "<name>/manifests/<ref>", "<name>/blobs/<digest>" and
// "<name>/tags/list" at the last marker, since a name may itself hold a
// segment called "manifests".
func splitRoute(rest string) (name, kind, ref string) {
	if n, ok := strings.CutSuffix(rest, "/tags/list"); ok {
		return n, "tags", ""
	}
	for _, marker := range []string{"/manifests/", "/blobs/"} {
		if i := strings.LastIndex(rest, marker); i > 0 && i+len(marker) < len(rest) {
			return rest[:i], strings.Trim(marker, "/"), rest[i+len(marker):]
		}
	}
	return "", "", ""
}

// countAnswer records a request that is about to be answered.
func (r *Registry) countAnswer(req *http.Request) {
	if req.Method == http.MethodHead {
		r.count(HeadKey(req.URL.Path))
		return
	}
	r.count(req.URL.Path)
}

// authorised applies the registry's auth mode to a request for name ("" for
// /v2/ itself) and answers the 401 when it fails.
func (r *Registry) authorised(w http.ResponseWriter, req *http.Request, name string) bool {
	o := r.opts
	switch {
	case o.Bearer:
		if tok, ok := strings.CutPrefix(req.Header.Get("Authorization"), "Bearer "); ok {
			r.mu.Lock()
			scope, known := r.tokens[tok]
			r.mu.Unlock()
			if known && (name == "" || scope == Scope(name)) {
				return true
			}
		}
		challenge := fmt.Sprintf(`Bearer realm="%s/token",service="%s"`, r.URL(), o.Service)
		if name != "" {
			challenge += fmt.Sprintf(`,scope="%s"`, Scope(name))
		}
		w.Header().Set("WWW-Authenticate", challenge)
	case o.Username != "":
		if r.basicOK(req) {
			return true
		}
		w.Header().Set("WWW-Authenticate", `Basic realm="fixture"`)
	default:
		return true
	}
	r.count(UnauthorisedKey(req.Method, req.URL.Path))
	registryError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication required", nil)
	return false
}

func (r *Registry) basicOK(req *http.Request) bool {
	user, pass, ok := req.BasicAuth()
	return ok && subtle.ConstantTimeCompare([]byte(user), []byte(r.opts.Username)) == 1 &&
		subtle.ConstantTimeCompare([]byte(pass), []byte(r.opts.Password)) == 1
}

// serveToken is the token endpoint of the Docker registry's token protocol:
// one token per request, good for the scope asked and for five minutes.
func (r *Registry) serveToken(w http.ResponseWriter, req *http.Request) {
	if !r.opts.Bearer {
		http.NotFound(w, req)
		return
	}
	if r.opts.Username != "" && !r.basicOK(req) {
		r.count(UnauthorisedKey(req.Method, req.URL.Path))
		w.Header().Set("WWW-Authenticate", `Basic realm="fixture token"`)
		registryError(w, http.StatusUnauthorized, "UNAUTHORIZED", "the token realm needs the account", nil)
		return
	}
	scope := strings.Join(req.URL.Query()["scope"], " ")
	r.mu.Lock()
	r.issued++
	tok := fmt.Sprintf("fixture-token-%d", r.issued)
	r.tokens[tok] = scope
	r.counts[TokenKey(scope)]++
	r.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	w.Write(mustJSON(map[string]any{
		"token": tok, "access_token": tok, "expires_in": 300, "issued_at": fixtureCreated,
	}))
}

func (r *Registry) serveManifest(w http.ResponseWriter, req *http.Request, repo *ociRepo, ref string) {
	r.mu.Lock()
	digest := ref
	if d, ok := repo.tags[ref]; ok {
		digest = d
	}
	m, ok := repo.manifests[digest]
	r.mu.Unlock()
	if !ok {
		registryError(w, http.StatusNotFound, "MANIFEST_UNKNOWN", "manifest unknown", map[string]string{"tag": ref})
		return
	}
	if rl := r.opts.RateLimit; rl != nil {
		w.Header().Set("RateLimit-Limit", fmt.Sprintf("%d;w=21600", rl.Limit))
		w.Header().Set("RateLimit-Remaining", fmt.Sprintf("%d;w=21600", rl.Remaining))
		w.Header().Set("Docker-RateLimit-Source", "127.0.0.1")
	}
	w.Header().Set("Content-Type", m.MediaType)
	w.Header().Set("Docker-Content-Digest", m.Digest)
	w.Header().Set("ETag", `"`+m.Digest+`"`)
	w.Header().Set("Content-Length", fmt.Sprint(len(m.Bytes)))
	w.WriteHeader(http.StatusOK)
	if req.Method != http.MethodHead {
		w.Write(m.Bytes)
	}
}

func (r *Registry) serveBlob(w http.ResponseWriter, req *http.Request, name string, repo *ociRepo, digest string) {
	r.mu.Lock()
	known := repo.blobs[digest]
	b := r.blobs[digest]
	r.mu.Unlock()
	if !known {
		registryError(w, http.StatusNotFound, "BLOB_UNKNOWN", "blob unknown to registry", map[string]string{"digest": digest})
		return
	}
	if r.opts.RefuseBlobHEAD && req.Method == http.MethodHead {
		registryError(w, http.StatusUnauthorized, "DENIED", "Not Authorized", nil)
		return
	}
	if r.cdn != nil {
		// A signed, expiring URL on another host, as registries hand out:
		// the query is what a mirror must never log.
		loc := fmt.Sprintf("%s%s?expires=1767225600&signature=%s", r.cdn.URL, CDNPath(digest), b.Hex()[:16])
		http.Redirect(w, req, loc, http.StatusTemporaryRedirect)
		return
	}
	r.sendBlob(w, req, b)
}

// serveCDN is the second host: the bytes of any blob by digest, and a record
// of every Authorization header it was sent.
func (r *Registry) serveCDN(w http.ResponseWriter, req *http.Request) {
	r.mu.Lock()
	if req.Header.Get("Authorization") != "" {
		r.sawAuth = true
	}
	r.mu.Unlock()
	r.countAnswer(req)
	hex, ok := strings.CutPrefix(req.URL.Path, "/cdn/sha256/")
	r.mu.Lock()
	b, known := r.blobs["sha256:"+hex]
	r.mu.Unlock()
	if !ok || !known {
		http.NotFound(w, req)
		return
	}
	r.sendBlob(w, req, b)
}

// sendBlob answers a blob in the current body mode. A HEAD and a Range are
// always answered whole by ServeContent: the crash rows hold or cut full
// downloads, which is what a fill is.
func (r *Registry) sendBlob(w http.ResponseWriter, req *http.Request, b Content) {
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Docker-Content-Digest", b.Digest)
	w.Header().Set("ETag", `"`+b.Digest+`"`)
	r.mu.Lock()
	mode, release := r.mode, r.release
	r.mu.Unlock()
	if mode == BodyWhole || req.Method == http.MethodHead || req.Header.Get("Range") != "" {
		http.ServeContent(w, req, "", wheelEpoch, bytes.NewReader(b.Bytes))
		return
	}
	half := len(b.Bytes) / 2
	w.Header().Set("Content-Length", fmt.Sprint(len(b.Bytes)))
	w.WriteHeader(http.StatusOK)
	w.Write(b.Bytes[:half])
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	if mode == BodyCut {
		panic(http.ErrAbortHandler)
	}
	select {
	case r.begun <- req.URL.Path:
	default:
	}
	select {
	case <-release:
		w.Write(b.Bytes[half:])
	case <-req.Context().Done():
	}
}

func (r *Registry) serveTags(w http.ResponseWriter, name string, repo *ociRepo) {
	r.mu.Lock()
	tags := slices.Collect(maps.Keys(repo.tags))
	r.mu.Unlock()
	sort.Strings(tags)
	w.Header().Set("Content-Type", "application/json")
	w.Write(mustJSON(struct {
		Name string   `json:"name"`
		Tags []string `json:"tags"`
	}{name, tags}))
}

// registryError is the error document of the distribution spec, which some
// clients print as the reason of a failed pull.
func registryError(w http.ResponseWriter, status int, code, message string, detail any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]any{"errors": []map[string]any{{
		"code": code, "message": message, "detail": detail,
	}}})
}
