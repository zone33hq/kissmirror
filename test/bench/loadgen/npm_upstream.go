package main

import (
	"bytes"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// The npm scenario's upstream (bench packages spec §3.2): the read side of
// the registry API over a generated tree, as registry.npmjs.org answers it —
// GET /<name> for a packument, abbreviated or full by Accept, and GET
// /<name>/-/<file> for a tarball — and nothing else: no search, no audit, no
// authentication, no ETag. It is the e2e fixture's registry in spirit
// (test/e2e/fixture/npm.go) but serves documents of real sizes from disk.

// npmInstallAccept is the media type of the abbreviated document.
const npmInstallAccept = "application/vnd.npm.install-v1+json"

// npmUpstream serves every set of an npm tree.
type npmUpstream struct {
	tree string
	docs map[string]npmServed // by package name
	// tarballs by upstream path, /<name>/-/<file>
	tarballs map[string]pkgObject
}

// npmServed is a package's two documents.
type npmServed struct{ abbreviated, full pkgObject }

func (npmFormat) handler(tree string, t *pkgTree) http.Handler {
	u := &npmUpstream{tree: tree, docs: map[string]npmServed{}, tarballs: map[string]pkgObject{}}
	for _, p := range t.Packages {
		if len(p.Metadata) != 2 || len(p.Files) != 1 {
			continue // not a package this generator wrote
		}
		u.docs[p.Name] = npmServed{abbreviated: p.Metadata[0], full: p.Metadata[1]}
		u.tarballs["/"+p.Files[0].Path] = p.Files[0]
	}
	return u
}

// ServeHTTP answers the registry's read API. The path is the decoded one,
// so the spellings of a scoped name — @scope/name, @scope%2fname and
// @scope%2Fname, the one npm and the mirror send — are one.
func (u *npmUpstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		npmError(w, http.StatusMethodNotAllowed, "the bench's registry is read-only")
		return
	}
	if o, ok := u.tarballs[r.URL.Path]; ok {
		serveObject(w, r, u.tree, o, "application/octet-stream")
		return
	}
	d, ok := u.docs[strings.TrimPrefix(r.URL.Path, "/")]
	if !ok {
		npmError(w, http.StatusNotFound, "Not found")
		return
	}
	o, contentType := d.full, "application/json"
	if strings.Contains(strings.ToLower(r.Header.Get("Accept")), npmInstallAccept) {
		o, contentType = d.abbreviated, npmInstallAccept
	}
	b, err := os.ReadFile(filepath.Join(u.tree, filepath.FromSlash(o.File)))
	if err != nil {
		npmError(w, http.StatusInternalServerError, "the tree is missing "+o.File)
		return
	}
	// The registry writes its own address into every dist.tarball; this one
	// writes the address it was asked at, which is the upstream URL the
	// mirror was configured with, so that the mirror serves every version.
	b = bytes.ReplaceAll(b, []byte(npmPlaceholder), []byte("http://"+r.Host))
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Vary", "Accept")
	w.Header().Set("Content-Length", strconv.Itoa(len(b)))
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodGet {
		_, _ = w.Write(b)
	}
}

// npmError is the registry's error document.
func npmError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, `{"error":"`+msg+`"}`+"\n")
}
