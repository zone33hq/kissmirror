package npm

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"path"
	"strings"
)

// installAccept is the media type of the abbreviated document, what every
// installer asks for (npm spec §4.2).
const installAccept = "application/vnd.npm.install-v1+json"

// wantsAbbrev is the Accept rule of npm spec §4.2: a client whose Accept
// names the abbreviated document gets it, whatever else it lists; anything
// else, application/json and */* included, gets the full one. The rule is a
// substring test on purpose: npm, pnpm and yarn all send the media type
// with parameters and alternatives around it.
func wantsAbbrev(accept string) bool {
	return strings.Contains(strings.ToLower(accept), installAccept)
}

// upstreamAccept is what a variant is asked for with. The abbreviated one
// is asked for the way npm asks: a registry that has no abbreviated form
// answers the full document to that header, which is still a document the
// rewriter reads, and whose tarballs install the same.
func upstreamAccept(abbrev bool) string {
	if abbrev {
		return installAccept + "; q=1.0, application/json; q=0.8, */*"
	}
	return "application/json"
}

// errNoVersion is a version or a tag the document does not hold: a 404.
var errNoVersion = errors.New("npm: no such version")

// keepFunc decides whether the mirror serves a version's tarball: its URL,
// resolved against the document's, and the <file> it will be served as. A
// version it refuses is left out of the document, so that no client is
// told about a tarball the mirror would refuse to fetch (npm spec §6).
type keepFunc func(u *url.URL, file string) bool

// sentinel stands where the base of a tarball URL goes in a rendered copy
// (review 1 C1). A document is rendered once for every client, whatever
// host and prefix it came through, and each answer puts its own base in
// place of the sentinel as it goes out. It holds a raw control character,
// which JSON text cannot: encoding/json refuses one inside a string, and
// every document is validated before it is rendered, so no upstream can
// write the sentinel, and every one found in a copy is the mirror's.
const sentinel = "\x00kissmirror-base\x00"

// span is where a value is in a rendered copy.
type span struct{ start, end int }

// rendered is one package document as the mirror serves it, with the
// sentinel where each tarball URL's base goes: what the rendered-document
// cache holds, one per stored document (npm spec §4.2).
type rendered struct {
	body  []byte
	sum   [sha256.Size]byte // the sha256 of body, from which every ETag is derived
	bases int               // the sentinels in body, one per tarball URL
	// versions is where each version the copy advertises is in body, and
	// tags where the dist-tags are: GET /<name>/<version> and the
	// dist-tags endpoint are slices of the copy, and cost no parse of it.
	versions map[string]span
	tags     span
	// status, when set, says the copy is a hosted packument that cannot be
	// served, cached under its generation as a copy is: body is then the
	// answer's JSON, {"error": ...} (Plan R ruling R6).
	status int
}

// rewrite renders the document the clients receive (npm spec §4.2): the
// upstream's, with every versions.<v>.dist.tarball pointing at
// <base>/<name>/-/<file>, where base is the scheme, host and repo prefix a
// client used, and is written as the sentinel here. Everything else is the
// upstream's text as it came, byte for byte, so that a field this version
// does not know, a number too large for a float and a key npm adds next
// year all reach the client as the upstream wrote them.
//
// It reads the document without decoding it (review 1 C1): the text is
// validated once, then copied, with only the versions object rebuilt and,
// inside each version, only the tarball values replaced. What it allocates
// is the copy and its index of versions, about one document in all, where
// decoding every level into maps and encoding them back cost five.
//
// A version whose tarball the mirror cannot serve is left out: no dist, no
// tarball, a URL that is not http or https, one that carries credentials,
// one keep refuses (a foreign host, the deny list). keep may be nil.
//
// Duplicate keys are read the way encoding/json reads them, the last one
// winning; and so that a client that reads them the other way finds no
// upstream URL either, every "versions" object is rebuilt, a version named
// twice is written once, and every tarball of every dist of a version is
// replaced.
func rewrite(doc []byte, name string, docURL *url.URL, keep keepFunc) (*rendered, error) {
	if !json.Valid(doc) {
		return nil, fmt.Errorf("npm: the document of %s is not a JSON object", name)
	}
	i := skipSpace(doc, 0)
	switch doc[i] {
	case '{':
	case 'n':
		return nil, fmt.Errorf("npm: the document of %s is null", name)
	default:
		return nil, fmt.Errorf("npm: the document of %s is not a JSON object", name)
	}
	r := &rendered{body: make([]byte, 0, len(doc)+len(doc)/32)}
	copied := 0 // doc[:copied] is in r.body
	var err error
	eachMember(doc, i, func(m member) {
		switch {
		case err != nil:
		case keyIs(m.key, "versions"):
			switch doc[m.start] {
			case 'n':
				return // null, as the upstream wrote it
			case '{':
			default:
				err = fmt.Errorf("npm: the versions of %s are not an object", name)
				return
			}
			r.body = append(r.body, doc[copied:m.start]...)
			r.writeVersions(doc, m.start, name, docURL, keep)
			copied = m.end
		case keyIs(m.key, "dist-tags"):
			// Copied as they are: where they land is known now.
			at := len(r.body) + m.start - copied
			r.tags = span{at, at + m.end - m.start}
		}
	})
	if err != nil {
		return nil, err
	}
	r.body = append(r.body, doc[copied:]...)
	r.sum = sha256.Sum256(r.body)
	return r, nil
}

// writeVersions appends the versions object whose '{' is at doc[at] to the
// copy, with the versions the mirror serves and their tarballs rewritten.
func (r *rendered) writeVersions(doc []byte, at int, name string, docURL *url.URL, keep keepFunc) {
	all := members(doc, at)
	// The last of equal keys is the one encoding/json keeps.
	last := make(map[string]int, len(all))
	keys := make([]string, len(all))
	for n, m := range all {
		keys[n] = keyText(m.key)
		last[keys[n]] = n
	}
	r.versions = make(map[string]span, len(last))
	r.body = append(r.body, '{')
	first := true
	for n, m := range all {
		if last[keys[n]] != n {
			continue
		}
		mark := len(r.body)
		if !first {
			r.body = append(r.body, ',')
		}
		r.body = append(r.body, m.key...)
		r.body = append(r.body, ':')
		start := len(r.body)
		if !r.writeVersion(doc, m, name, keys[n], docURL, keep) {
			r.body = r.body[:mark]
			continue
		}
		first = false
		r.versions[keys[n]] = span{start, len(r.body)}
	}
	r.body = append(r.body, '}')
}

// writeVersion appends one version's object with its tarballs rewritten;
// false when the version is left out, with nothing appended.
func (r *rendered) writeVersion(doc []byte, v member, name, version string, docURL *url.URL, keep keepFunc) bool {
	if doc[v.start] != '{' {
		return false
	}
	// The dist that counts is the last one, and its last tarball.
	dist := member{start: -1}
	eachMember(doc, v.start, func(m member) {
		if keyIs(m.key, "dist") {
			dist = m
		}
	})
	if dist.start < 0 || doc[dist.start] != '{' {
		return false
	}
	var tarball []byte
	eachMember(doc, dist.start, func(m member) {
		if keyIs(m.key, "tarball") {
			tarball = doc[m.start:m.end]
		}
	})
	raw, ok := stringText(tarball)
	if !ok {
		return false
	}
	u, file, ok := tarballFile(name, version, raw, docURL)
	if !ok || (keep != nil && !keep(u, file)) {
		return false
	}
	link := jsonString(mirrorPath(name, file))
	// Every tarball of every dist, in the order they are written.
	from := v.start
	eachMember(doc, v.start, func(d member) {
		if !keyIs(d.key, "dist") || doc[d.start] != '{' {
			return
		}
		eachMember(doc, d.start, func(t member) {
			if !keyIs(t.key, "tarball") {
				return
			}
			r.body = append(r.body, doc[from:t.start]...)
			r.body = append(r.body, '"')
			r.body = append(r.body, sentinel...)
			r.body = append(r.body, link[1:]...)
			r.bases++
			from = t.end
		})
	})
	r.body = append(r.body, doc[from:v.end]...)
	return true
}

// jsonString is s as a JSON string, quotes included. A tarball's path is
// made of the characters a valid name and an escaped file name hold, none
// of which JSON escapes, and is quoted as it is; anything else goes through
// the encoder.
func jsonString(s string) []byte {
	for i := 0; i < len(s); i++ {
		if c := s[i]; c < 0x20 || c >= 0x80 || c == '"' || c == '\\' {
			b, err := encode(s)
			if err != nil {
				return []byte(`""`) // a string always encodes
			}
			return b
		}
	}
	return []byte(`"` + s + `"`)
}

// baseText is a base as it is written into a document: inside a JSON
// string, so escaped as one. The host comes from a header, and whatever a
// client or a proxy put there, the document stays JSON.
func baseText(base string) []byte {
	b := jsonString(base)
	return b[1 : len(b)-1]
}

// expandedLen is the length of a rendered answer once its bases are in: it
// is known before the first byte is written, and is the Content-Length.
func expandedLen(n, bases int, base []byte) int {
	return n + bases*(len(base)-len(sentinel))
}

// writeExpanded writes a rendered answer with base in place of every
// sentinel, straight from the cached copy: an answer costs no copy of the
// document, whatever its host.
func writeExpanded(w io.Writer, body, base []byte) (int, error) {
	total := 0
	for len(body) > 0 {
		i := bytes.Index(body, []byte(sentinel))
		if i < 0 {
			n, err := w.Write(body)
			return total + n, err
		}
		n, err := w.Write(body[:i])
		total += n
		if err != nil {
			return total, err
		}
		if n, err = w.Write(base); err != nil {
			return total + n, err
		}
		total += n
		body = body[i+len(sentinel):]
	}
	return total, nil
}

// mirrorPath is a tarball's URL on this mirror after its base (npm spec
// §4.3): the URL is absolute, as npm requires, and in the public registry's
// shape, so that npm's replace-registry-host maps a lockfile's
// registry.npmjs.org URLs onto it. The name is written decoded,
// @scope/name, as the public registry writes it.
func mirrorPath(name, file string) string {
	return "/" + name + sep + url.PathEscape(file)
}

// tarballFile reads a version's dist.tarball: the URL to fetch it from,
// resolved against the document's own URL, and the <file> it is served as.
// The file is the URL's last segment when that is a plain .tgz file name,
// which it is on the public registry and the repository managers; a
// registry whose tarball URLs end in something else (GitHub Packages ends
// them in a hash) gets the file the public registry would name,
// <name>-<version>.tgz, so that the mirror's URLs keep one shape.
func tarballFile(name, version, raw string, docURL *url.URL) (*url.URL, string, bool) {
	if raw == "" {
		return nil, "", false
	}
	u, err := docURL.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.Host == "" {
		return nil, "", false
	}
	if file := path.Base(u.Path); validFile(file) {
		return u, file, true
	}
	if file := unscoped(name) + "-" + version + ".tgz"; validFile(file) {
		return u, file, true
	}
	return nil, "", false
}

// versionOf is GET /<name>/<version> (npm spec §4.2): the version's object
// in a rendered full document, whose tarball is therefore already the
// mirror's, sentinel included. v may be a dist-tag, which is looked up
// first, as the public registry does: a tag named like a version is not
// something npm lets anyone publish. The answer is a slice of the copy.
func versionOf(d *rendered, v string) ([]byte, error) {
	tags, err := d.distTags()
	if err != nil {
		return nil, err
	}
	if raw, ok := tags[v]; ok {
		var tagged string
		if json.Unmarshal(raw, &tagged) == nil {
			v = tagged
		}
	}
	at, ok := d.versions[v]
	if !ok || v == "" {
		return nil, errNoVersion
	}
	return d.body[at.start:at.end], nil
}

// distTagsOf is GET /-/package/<name>/dist-tags: the document's dist-tags as
// the upstream wrote them, or an empty object for a document that has none.
func distTagsOf(d *rendered) ([]byte, error) {
	if _, err := d.distTags(); err != nil {
		return nil, err
	}
	raw := d.body[d.tags.start:d.tags.end]
	if len(raw) == 0 || string(raw) == "null" {
		return []byte("{}"), nil
	}
	return raw, nil
}

// distTags reads the dist-tags of a rendered copy: a small object, the one
// part of a document the mirror decodes to answer from it.
func (d *rendered) distTags() (map[string]json.RawMessage, error) {
	raw := d.body[d.tags.start:d.tags.end]
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var tags map[string]json.RawMessage
	if raw[0] != '{' || json.Unmarshal(raw, &tags) != nil {
		return nil, errors.New("npm: the dist-tags are not an object")
	}
	return tags, nil
}

// encode writes JSON without escaping <, > and &: the document goes to a
// package manager, never into HTML, and the upstream's own bytes are the
// ones to keep.
func encode(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), nil
}
