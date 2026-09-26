package main

import (
	"io"
	"net/http"
	"path"
	"strings"
)

// The apt scenario's upstream (bench packages spec §3.2): an archive laid
// out as Ubuntu's is, over a generated tree — dists/<suite>/InRelease and
// Release, the suite's index plain, gzipped and by hash under
// main/binary-amd64/by-hash/SHA256/<hex> (the release files say
// Acquire-By-Hash: yes, so the mirror fills its indexes by hash), and the
// sampled .debs under pool/. Nothing else: no Release.gpg (the InRelease
// carries its placeholder signature), no xz, no Sources, no directory
// listings; the stanzas the index lists and the sample does not are never
// files, and answer 404 as a pruned pool would.

// aptUpstream serves every set of an apt tree.
type aptUpstream struct {
	tree  string
	files map[string]aptServed // by decoded upstream path
}

// aptServed is one object of the tree and the Content-Type it goes out
// with.
type aptServed struct {
	o           pkgObject
	contentType string
}

func (aptFormat) handler(tree string, t *pkgTree) http.Handler {
	u := &aptUpstream{tree: tree, files: map[string]aptServed{}}
	add := func(o pkgObject) {
		rest, ok := strings.CutPrefix(o.File, aptTree)
		if !ok {
			return // not an object this generator wrote
		}
		p := "/" + rest
		name := path.Base(p)
		u.files[p] = aptServed{o, aptContentType(name)}
		if strings.HasPrefix(name, "Packages") {
			// The index's by-hash name, which is what the mirror asks for;
			// the name says nothing of the compression, as on the archives.
			byHash := path.Dir(p) + "/by-hash/SHA256/" + strings.TrimPrefix(o.Digest, "sha256:")
			u.files[byHash] = aptServed{o, "application/octet-stream"}
		}
	}
	for _, s := range t.Sets {
		for _, o := range s.Shared {
			add(o)
		}
	}
	for _, p := range t.Packages {
		for _, o := range p.Files {
			add(o)
		}
	}
	return u
}

// aptContentType is what the archive labels a file with, by its name.
func aptContentType(name string) string {
	switch {
	case strings.HasSuffix(name, ".deb"):
		return "application/vnd.debian.binary-package"
	case strings.HasSuffix(name, ".gz"):
		return "application/gzip"
	}
	return "text/plain; charset=utf-8" // InRelease, Release, Packages
}

// ServeHTTP answers GET and HEAD of a path of the archive, by its decoded
// form, with Range as a file host answers it.
func (u *aptUpstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		aptError(w, http.StatusMethodNotAllowed, "Method Not Allowed")
		return
	}
	f, ok := u.files[r.URL.Path]
	if !ok {
		aptError(w, http.StatusNotFound, "Not Found")
		return
	}
	serveObject(w, r, u.tree, f.o, f.contentType)
}

// aptError is an archive's plain error page.
func aptError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, msg+"\n")
}
