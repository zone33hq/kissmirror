package pypi

import (
	"encoding/json"
	"errors"
	"net/url"
	"strings"
)

// MetadataRef is what a file says about its PEP 658 core metadata: that it
// exists, and the hashes of it when the upstream gives them. A nil
// *MetadataRef means the upstream advertises none, and KissMirror then
// advertises none either (spec §8.3).
type MetadataRef struct {
	Hashes map[string]string // may be empty: "true" with no hash
}

// File is one distribution file of a project page.
type File struct {
	Filename       string
	URL            string // absolute, resolved against the page's own URL
	Hashes         map[string]string
	RequiresPython string
	Yanked         bool
	YankedReason   string
	CoreMetadata   *MetadataRef
	Size           int64  // PEP 700; 0 when unknown
	UploadTime     string // PEP 700, RFC 3339; "" when unknown
	GPGSig         *bool  // nil when the upstream says nothing

	// raw is the file's own object as the JSON upstream sent it. Rendering a
	// page for a JSON client starts from it, so that fields this version does
	// not know survive (spec §2). It is nil for a page parsed from HTML.
	raw json.RawMessage
}

// Hash is what the link fragment carries: sha256 when the upstream gives
// one, else the first hash it gives, by name, so that two renderings of one
// page agree.
func (f File) Hash() (name, value string) {
	if v, ok := f.Hashes["sha256"]; ok && isHashToken(v) {
		return "sha256", v
	}
	for _, n := range sortedHashNames(f.Hashes) {
		if isHashToken(n) && isHashToken(f.Hashes[n]) {
			return n, f.Hashes[n]
		}
	}
	return "", ""
}

// isHashToken reports whether a hash name or value can go into a URL
// fragment and an HTML attribute as it stands. An upstream that writes
// anything else — a percent sign, a space, a quote — is not describing a
// hash, and a link built from it would be a link no client can parse.
func isHashToken(s string) bool {
	if s == "" || len(s) > 256 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9':
		case c == '.' || c == '-' || c == '_':
		default:
			return false
		}
	}
	return true
}

// sortedHashNames orders hash names so that a page renders the same way
// twice: Go's map iteration does not.
func sortedHashNames(h map[string]string) []string {
	out := make([]string, 0, len(h))
	for n := range h {
		out = append(out, n)
	}
	// Small maps: an insertion sort avoids pulling in sort for three entries.
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j] < out[j-1]; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

// PageMeta is the `meta` object of a PEP 691 page. Only the API version is
// modelled; the rest of the document travels untouched.
type PageMeta struct {
	APIVersion string
}

// Page is a parsed project page.
type Page struct {
	// Name is the project the page is rendered for. The parsers set it from
	// the document (or leave it empty for HTML); the handler overwrites it
	// with the requested, normalised project before rendering, because the
	// rendered links carry it and an upstream must not choose it.
	Name     string
	Files    []File   // in the upstream's order
	Meta     PageMeta // the `meta` object, or the repository-version of an HTML page
	Versions []string // PEP 700; nil for an HTML upstream

	// JSON is the document a JSON upstream sent, kept whole. It is nil for a
	// page parsed from HTML, which is what tells the renderers which of the
	// two JSON outputs of spec §8.3 to produce.
	JSON json.RawMessage
}

// FromJSON reports whether the page came from a JSON upstream, and therefore
// carries a document to re-render from.
func (p *Page) FromJSON() bool { return p.JSON != nil }

// Find returns the file of that name. Filenames are compared exactly: a
// distribution file name is part of its hash-checked identity, and folding
// case here would let one name resolve to another file (spec §8.4).
func (p *Page) Find(filename string) (File, bool) {
	for _, f := range p.Files {
		if f.Filename == filename {
			return f, true
		}
	}
	return File{}, false
}

// isJSONContentType reports whether a stored page body is JSON, which is what
// decides the parser (spec §8.3: the response's content type decides).
func isJSONContentType(ct string) bool {
	t := ct
	if i := strings.IndexByte(t, ';'); i >= 0 {
		t = t[:i]
	}
	t = strings.ToLower(strings.TrimSpace(t))
	return t == mediaJSON || t == "application/json" || strings.HasSuffix(t, "+json")
}

// errNoFileURL marks an entry that points at no file of its own: a JSON entry
// with no `url`, an anchor whose href is only a fragment or only a query. Such
// a reference resolves to the page itself, which is on the upstream's host and
// therefore passes Filter — and a miss would then download the page and store
// it under a wheel's name. An upstream is trusted, but a broken page must
// degrade to "that file is absent", never to a document served as a
// distribution.
var errNoFileURL = errors.New("pypi: a file entry points at no file")

// resolveFileURL resolves a file reference against base and refuses the ways
// an entry can end up naming the page itself. page is the page's own URL and
// base is where its relative links resolve: the same URL, unless an HTML page
// carries a <base href>, which moves the second and never the first.
func resolveFileURL(page, base, ref *url.URL) (*url.URL, error) {
	if ref.Path == "" {
		return nil, errNoFileURL
	}
	abs := base.ResolveReference(ref)
	if sameDocument(abs, page) || sameDocument(abs, base) {
		return nil, errNoFileURL
	}
	return abs, nil
}

// sameDocument reports whether u names the document at page. Host names are
// case-insensitive, so an upper-cased host is still the page — and still
// passes Filter, which compares hosts the same way.
func sameDocument(u, page *url.URL) bool {
	return page != nil && strings.EqualFold(u.Host, page.Host) && u.Path == page.Path
}
