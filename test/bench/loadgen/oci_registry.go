package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// seedRegistry is the oci scenario's upstream (bench OCI spec §4): the pull
// side of the distribution API over a generated tree, and nothing else — no
// authentication, no redirects to a CDN, no rate-limit headers. Those are
// the real registries' business and the OCI live tier covers them; what a
// bench needs from its upstream is to be fast, to be exact about what it was
// asked, and to serve gigabytes from disk.
//
// It is the e2e fixture's registry in spirit but not in code: that one keeps
// every blob in memory and depends on `testing`, and this one's blobs are
// files of up to a gigabyte and a half.
type seedRegistry struct {
	tree  string
	repos map[string]*registryRepo

	mu     sync.Mutex
	counts map[string]int
	sent   atomic.Int64
}

// registryRepo is what one repository holds. Membership is checked on
// every request, as a real registry does: a blob that exists in the tree but
// belongs to another repository is 404, so that a mirror that asked the
// wrong repository for it fails the bench instead of scoring a lucky hit.
type registryRepo struct {
	tags      map[string]string // tag -> the digest it names
	manifests map[string]string // digest -> media type, indexes and platform manifests
	blobs     map[string]bool   // configs and layers
}

// newSeedRegistry indexes every image of the tree, warm and cold alike.
func newSeedRegistry(tree string, t *ociTree) *seedRegistry {
	r := &seedRegistry{tree: tree, repos: map[string]*registryRepo{}, counts: map[string]int{}}
	for _, im := range t.Images {
		repo := r.repos[im.Repository]
		if repo == nil {
			repo = &registryRepo{tags: map[string]string{}, manifests: map[string]string{}, blobs: map[string]bool{}}
			r.repos[im.Repository] = repo
		}
		repo.tags[im.Tag] = im.Digest
		repo.manifests[im.Digest] = im.MediaType
		for _, p := range im.Platforms {
			repo.manifests[p.Digest] = mediaOCIManifest
			for _, b := range p.blobs() {
				repo.blobs[b.Digest] = true
			}
		}
	}
	return r
}

// countsPath is where the request counts are published. It is outside /v2/
// so that nothing a registry client asks can collide with it, and it is not
// itself counted.
const countsPath = "/_seed/counts"

// countKey is how a request is counted: its method and its path, which for a
// blob or a manifest by digest names exactly one object.
func countKey(method, path string) string { return method + " " + path }

// snapshot returns the counts as they stand.
func (r *seedRegistry) snapshot() map[string]int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return maps.Clone(r.counts)
}

// bytesSent is the number of body bytes the registry has written.
func (r *seedRegistry) bytesSent() int64 { return r.sent.Load() }

func (r *seedRegistry) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if req.URL.Path == countsPath {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(r.snapshot())
		return
	}
	r.mu.Lock()
	r.counts[countKey(req.Method, req.URL.Path)]++
	r.mu.Unlock()
	w = countingWriter{ResponseWriter: w, n: &r.sent}

	if req.Method != http.MethodGet && req.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		registryError(w, http.StatusMethodNotAllowed, "UNSUPPORTED", "the seed registry serves pulls only", nil)
		return
	}
	w.Header().Set("Docker-Distribution-API-Version", "registry/2.0")
	if req.URL.Path == "/v2/" || req.URL.Path == "/v2" {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Length", "3")
		w.WriteHeader(http.StatusOK)
		if req.Method == http.MethodGet {
			_, _ = io.WriteString(w, "{}\n")
		}
		return
	}
	rest, ok := strings.CutPrefix(req.URL.Path, "/v2/")
	if !ok {
		http.NotFound(w, req)
		return
	}
	name, kind, ref := splitRoute(rest)
	repo := r.repos[name]
	switch kind {
	case "manifests":
		digest := ref
		if repo != nil {
			if d, ok := repo.tags[ref]; ok {
				digest = d
			}
		}
		var mediaType string
		if repo != nil {
			mediaType = repo.manifests[digest]
		}
		if mediaType == "" {
			registryError(w, http.StatusNotFound, "MANIFEST_UNKNOWN", "manifest unknown", map[string]string{"name": name, "reference": ref})
			return
		}
		r.send(w, req, digest, mediaType)
	case "blobs":
		if repo == nil || !repo.blobs[ref] {
			registryError(w, http.StatusNotFound, "BLOB_UNKNOWN", "blob unknown to registry", map[string]string{"name": name, "digest": ref})
			return
		}
		r.send(w, req, ref, "application/octet-stream")
	default:
		registryError(w, http.StatusNotFound, "NAME_UNKNOWN", "not a pull path of the distribution API", map[string]string{"path": req.URL.Path})
	}
}

// send answers one object from its file with http.ServeContent, so that HEAD
// and Range behave as a registry's do, and on Linux the bytes leave through
// sendfile: the upstream must not be what the cold phase measures.
func (r *seedRegistry) send(w http.ResponseWriter, req *http.Request, digest, mediaType string) {
	f, err := os.Open(blobPath(r.tree, digest))
	if err != nil {
		// The tree's manifest names it and the file is not there: the tree
		// is damaged, and a 404 would pass for a routing mistake.
		registryError(w, http.StatusInternalServerError, "UNKNOWN", "the tree is missing "+digest, nil)
		return
	}
	defer f.Close()
	w.Header().Set("Content-Type", mediaType)
	w.Header().Set("Docker-Content-Digest", digest)
	w.Header().Set("ETag", `"`+digest+`"`)
	http.ServeContent(w, req, "", time.Time{}, f)
}

// splitRoute cuts "<name>/manifests/<ref>" and "<name>/blobs/<digest>" at the
// last marker, since a name may itself hold a segment called "blobs".
func splitRoute(rest string) (name, kind, ref string) {
	for _, marker := range []string{"/manifests/", "/blobs/"} {
		if i := strings.LastIndex(rest, marker); i > 0 && i+len(marker) < len(rest) {
			return rest[:i], strings.Trim(marker, "/"), rest[i+len(marker):]
		}
	}
	return "", "", ""
}

// registryError is the error document of the distribution spec.
func registryError(w http.ResponseWriter, status int, code, message string, detail any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"errors": []map[string]any{{
		"code": code, "message": message, "detail": detail,
	}}})
}

// countingWriter counts the body bytes of an answer. It keeps io.ReaderFrom,
// which is how http.ServeContent's copy reaches the connection's sendfile: a
// wrapper without it would move every byte through user space.
type countingWriter struct {
	http.ResponseWriter
	n *atomic.Int64
}

func (c countingWriter) Write(p []byte) (int, error) {
	n, err := c.ResponseWriter.Write(p)
	c.n.Add(int64(n))
	return n, err
}

func (c countingWriter) ReadFrom(src io.Reader) (int64, error) {
	if rf, ok := c.ResponseWriter.(io.ReaderFrom); ok {
		n, err := rf.ReadFrom(src)
		c.n.Add(n)
		return n, err
	}
	// Only the Writer: a ResponseWriter without ReadFrom must not send the
	// copy back here.
	n, err := io.Copy(struct{ io.Writer }{c.ResponseWriter}, src)
	c.n.Add(n)
	return n, err
}

// serveRegistry runs the registry on listen until the server is closed.
func serveRegistry(h http.Handler, listen string) (*http.Server, string, error) {
	ln, err := net.Listen("tcp", listen)
	if err != nil {
		return nil, "", fmt.Errorf("loadgen: listen %s: %w", listen, err)
	}
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 30 * time.Second}
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			fmt.Fprintln(os.Stderr, "loadgen: registry:", err)
		}
	}()
	return srv, ln.Addr().String(), nil
}
