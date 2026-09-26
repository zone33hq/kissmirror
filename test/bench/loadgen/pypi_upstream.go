package main

import (
	"encoding/json"
	"html"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// The pypi scenario's upstream (bench packages spec §3.2): the read side of
// a simple index over a generated tree, as pypi.org and files.pythonhosted.org
// answer it on one host — GET /simple/<project>/ for a project page, PEP 691
// JSON or PEP 503 HTML by Accept, and GET /packages/…/<file> for a file and
// /packages/…/<file>.metadata for its PEP 658 core metadata — and nothing
// else: no /simple/ listing, no JSON API, no uploads. The mirror asks for
// JSON (internal/format/pypi, UpstreamAccept), which is served from disk as
// it was generated; the HTML form is written from it on request, for a
// mirror or a client that asks for HTML. It is the e2e fixture's index in
// spirit (test/e2e/fixture/pages.go) but serves pages of real sizes from
// disk.

// The media types of PEP 691.
const (
	pypiJSONType   = "application/vnd.pypi.simple.v1+json"
	pypiHTMLv1Type = "application/vnd.pypi.simple.v1+html"
	pypiHTMLType   = "text/html"
)

// pypiUpstream serves every set of a pypi tree.
type pypiUpstream struct {
	tree  string
	pages map[string]pkgObject // the upstream's page, by project
	files map[string]pkgObject // wheels and .metadata, by upstream path
}

func (pypiFormat) handler(tree string, t *pkgTree) http.Handler {
	u := &pypiUpstream{tree: tree, pages: map[string]pkgObject{}, files: map[string]pkgObject{}}
	for _, p := range t.Packages {
		if len(p.Metadata) != 3 || len(p.Files) != 1 {
			continue // not a package this generator wrote
		}
		u.pages[p.Name] = p.Metadata[pypiUpstreamPage]
		meta, wheel := p.Metadata[pypiCoreMetadata], p.Files[0]
		u.files[meta.Upstream] = meta
		u.files[wheel.Upstream] = wheel
	}
	return u
}

func (u *pypiUpstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "the bench's index is read-only", http.StatusMethodNotAllowed)
		return
	}
	if o, ok := u.files[r.URL.Path]; ok {
		serveObject(w, r, u.tree, o, "application/octet-stream")
		return
	}
	rest, ok := strings.CutPrefix(r.URL.Path, "/simple/")
	name, slash := strings.CutSuffix(rest, "/")
	page, known := u.pages[name]
	switch {
	case !ok || !known:
		http.NotFound(w, r)
	case !slash:
		// As pypi.org does: the project's URL ends in a slash.
		http.Redirect(w, r, "/simple/"+name+"/", http.StatusMovedPermanently)
	case pypiPrefersJSON(r.Header.Get("Accept")):
		w.Header().Set("Vary", "Accept")
		serveObject(w, r, u.tree, page, pypiJSONType)
	default:
		u.serveHTML(w, r, page)
	}
}

// serveHTML answers the PEP 503 form of a page, written from its JSON: an
// anchor per file, with the hash as the fragment and the attributes of PEP
// 503, 658 and 714. The links are the JSON's, relative to the page.
func (u *pypiUpstream) serveHTML(w http.ResponseWriter, r *http.Request, page pkgObject) {
	b, err := os.ReadFile(filepath.Join(u.tree, filepath.FromSlash(page.File)))
	var doc struct {
		Name  string `json:"name"`
		Files []struct {
			Filename       string            `json:"filename"`
			URL            string            `json:"url"`
			Hashes         map[string]string `json:"hashes"`
			RequiresPython *string           `json:"requires-python"`
			CoreMetadata   json.RawMessage   `json:"core-metadata"`
		} `json:"files"`
	}
	if err == nil {
		err = json.Unmarshal(b, &doc)
	}
	if err != nil {
		http.Error(w, "the tree's page "+page.File+" is not readable", http.StatusInternalServerError)
		return
	}
	var s strings.Builder
	s.WriteString("<!DOCTYPE html>\n<html>\n  <head>\n    <meta name=\"pypi:repository-version\" content=\"1.1\">\n    <title>Links for ")
	s.WriteString(html.EscapeString(doc.Name) + "</title>\n  </head>\n  <body>\n    <h1>Links for " + html.EscapeString(doc.Name) + "</h1>\n")
	for _, f := range doc.Files {
		s.WriteString(`    <a href="` + html.EscapeString(f.URL+"#sha256="+f.Hashes["sha256"]) + `"`)
		if f.RequiresPython != nil {
			s.WriteString(` data-requires-python="` + html.EscapeString(*f.RequiresPython) + `"`)
		}
		// core-metadata is false or an object of hashes; false leaves no
		// hash, and the anchor says nothing.
		var meta map[string]string
		_ = json.Unmarshal(f.CoreMetadata, &meta)
		if m := meta["sha256"]; m != "" {
			s.WriteString(` data-core-metadata="sha256=` + m + `" data-dist-info-metadata="sha256=` + m + `"`)
		}
		s.WriteString(">" + html.EscapeString(f.Filename) + "</a><br />\n")
	}
	s.WriteString("  </body>\n</html>\n")
	w.Header().Set("Content-Type", pypiHTMLType+"; charset=utf-8")
	w.Header().Set("Vary", "Accept")
	w.Header().Set("Content-Length", strconv.Itoa(s.Len()))
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodGet {
		_, _ = w.Write([]byte(s.String()))
	}
}

// pypiPrefersJSON is the index's content negotiation (PEP 691): JSON when
// the client names its media type with a quality at least that of either
// HTML form; HTML otherwise, including for no Accept and for */*, as
// pypi.org does for a client that never heard of PEP 691.
func pypiPrefersJSON(accept string) bool {
	qJSON, qHTML := 0.0, 0.0
	for _, part := range strings.Split(accept, ",") {
		params := strings.Split(part, ";")
		media := strings.ToLower(strings.TrimSpace(params[0]))
		q := 1.0
		for _, p := range params[1:] {
			if k, v, ok := strings.Cut(strings.TrimSpace(p), "="); ok && strings.TrimSpace(k) == "q" {
				if f, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil {
					q = f
				}
			}
		}
		switch media {
		case pypiJSONType:
			qJSON = max(qJSON, q)
		case pypiHTMLv1Type, pypiHTMLType, "text/*", "*/*":
			qHTML = max(qHTML, q)
		}
	}
	return qJSON > 0 && qJSON >= qHTML
}
