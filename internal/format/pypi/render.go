package pypi

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/zone33hq/kissmirror/internal/config"
)

// maxPageMaxAge caps what a page may be cached for by the client (spec §8.3).
// An upstream ttl of a day is right for KissMirror, which revalidates; it is
// not right for a client, which would then not see a new release for a day.
const maxPageMaxAge = 600 * time.Second

// pageAPIVersion is what a page rendered from an HTML upstream declares:
// sizes and versions (PEP 700) are not knowable from HTML (spec §8.3).
const pageAPIVersion = "1.0"

// The PEP 708 keys, which describe the upstream repository and not this one.
// A client that followed them would leave the mirror, and the pins of §6.1
// with it.
var pep708Keys = []string{"tracks", "alternate-locations"}

// fileLink is the link a rendered page carries: relative, so that the page
// works behind any reverse proxy and needs no base URL setting (spec §8.3).
// From /<repo>/simple/<project>/ it resolves to /<repo>/files/<upstream>/…
func fileLink(upstream, project string, f File) string {
	link := "../../files/" + url.PathEscape(upstream) + "/" + url.PathEscape(project) + "/" + url.PathEscape(f.Filename)
	if name, value := f.Hash(); name != "" {
		link += "#" + name + "=" + value
	}
	return link
}

// RenderJSON produces the PEP 691 JSON page.
//
// From a JSON upstream it is the document the upstream sent, with only the
// file URLs rewritten and the PEP 708 keys removed: every other field, known
// or not, reaches the client as it was written (spec §2, §8.3). Key order is
// not preserved — Go writes object keys sorted — which no JSON reader cares
// about.
func RenderJSON(p *Page, upstreamName string) ([]byte, error) {
	if !p.FromJSON() {
		return renderJSONFromHTML(p, upstreamName)
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(p.JSON, &doc); err != nil {
		return nil, fmt.Errorf("pypi: the stored page could not be re-read: %w", err)
	}
	for _, k := range pep708Keys {
		delete(doc, k)
	}
	project := Normalize(p.Name)
	files := make([]json.RawMessage, 0, len(p.Files))
	for _, f := range p.Files {
		raw, err := rewriteFileURL(f, upstreamName, project)
		if err != nil {
			return nil, err
		}
		files = append(files, raw)
	}
	// The files array is rebuilt from the filtered list: an entry dropped by
	// spec §8.3 must not come back through the original document.
	encoded, err := json.Marshal(files)
	if err != nil {
		return nil, fmt.Errorf("pypi: the file list could not be written: %w", err)
	}
	doc["files"] = encoded
	out, err := json.Marshal(doc)
	if err != nil {
		return nil, fmt.Errorf("pypi: the page could not be written: %w", err)
	}
	return out, nil
}

// rewriteFileURL replaces the url of one file entry and leaves the rest of it
// alone.
func rewriteFileURL(f File, upstreamName, project string) (json.RawMessage, error) {
	obj := map[string]json.RawMessage{}
	if len(f.raw) > 0 {
		if err := json.Unmarshal(f.raw, &obj); err != nil {
			return nil, fmt.Errorf("pypi: a file entry could not be re-read: %w", err)
		}
	}
	link, err := json.Marshal(fileLink(upstreamName, project, f))
	if err != nil {
		return nil, fmt.Errorf("pypi: a file link could not be written: %w", err)
	}
	obj["url"] = link
	for _, k := range pep708Keys {
		delete(obj, k)
	}
	raw, err := json.Marshal(obj)
	if err != nil {
		return nil, fmt.Errorf("pypi: a file entry could not be written: %w", err)
	}
	return raw, nil
}

// jsonPage and jsonFile are the document rendered for a page that came from
// an HTML upstream, where there is nothing to pass through, or from a hosted
// repo's index rows.
type jsonPage struct {
	Meta  jsonMeta   `json:"meta"`
	Name  string     `json:"name"`
	Files []jsonFile `json:"files"`
	// Versions is PEP 700's, for a page that knows them: a hosted one.
	Versions []string `json:"versions,omitempty"`
}

type jsonMeta struct {
	APIVersion string `json:"api-version"`
}

type jsonFile struct {
	Filename string            `json:"filename"`
	URL      string            `json:"url"`
	Hashes   map[string]string `json:"hashes"`
	Requires string            `json:"requires-python,omitempty"`
	// Both spellings are written, as in HTML: PEP 714 renamed the key and
	// clients in the field read one or the other.
	CoreMetadata     any   `json:"core-metadata,omitempty"`
	DistInfoMetadata any   `json:"dist-info-metadata,omitempty"`
	Yanked           any   `json:"yanked,omitempty"`
	GPGSig           *bool `json:"gpg-sig,omitempty"`
	// PEP 700's size and upload time, for a page that knows them.
	Size       *int64 `json:"size,omitempty"`
	UploadTime string `json:"upload-time,omitempty"`
}

// renderJSONFromHTML renders a page that has no JSON document of its own.
// A page with versions (a hosted page, Plan Q ruling Q20) declares API
// version 1.1 and carries PEP 700's versions, sizes and upload times; a page
// parsed from HTML knows none of them, and declares 1.0.
func renderJSONFromHTML(p *Page, upstreamName string) ([]byte, error) {
	project := Normalize(p.Name)
	doc := jsonPage{Meta: jsonMeta{APIVersion: pageAPIVersion}, Name: project, Files: []jsonFile{}}
	pep700 := p.Versions != nil
	if pep700 {
		doc.Meta.APIVersion, doc.Versions = hostedPageAPIVersion, p.Versions
	}
	for _, f := range p.Files {
		jf := jsonFile{
			Filename: f.Filename,
			URL:      fileLink(upstreamName, project, f),
			Hashes:   f.Hashes,
			Requires: f.RequiresPython,
			GPGSig:   f.GPGSig,
		}
		if jf.Hashes == nil {
			jf.Hashes = map[string]string{}
		}
		if m := f.CoreMetadata; m != nil {
			var v any = true
			if len(m.Hashes) > 0 {
				v = m.Hashes
			}
			jf.CoreMetadata, jf.DistInfoMetadata = v, v
		}
		switch {
		case f.Yanked && f.YankedReason != "":
			jf.Yanked = f.YankedReason
		case f.Yanked:
			jf.Yanked = true
		}
		if pep700 {
			size := f.Size
			jf.Size, jf.UploadTime = &size, f.UploadTime
		}
		doc.Files = append(doc.Files, jf)
	}
	out, err := json.Marshal(doc)
	if err != nil {
		return nil, fmt.Errorf("pypi: the page could not be written: %w", err)
	}
	return out, nil
}

// RenderHTML produces the PEP 503 page, with the attributes of spec §8.3:
// data-requires-python, data-yanked, and both spellings of the core-metadata
// attribute.
func RenderHTML(p *Page, upstreamName string) []byte {
	project := Normalize(p.Name)
	var b strings.Builder
	b.WriteString("<!DOCTYPE html>\n<html>\n  <head>\n    <meta name=\"pypi:repository-version\" content=\"" + pageAPIVersion + "\">\n    <title>Links for ")
	b.WriteString(html.EscapeString(project))
	b.WriteString("</title>\n  </head>\n  <body>\n    <h1>Links for ")
	b.WriteString(html.EscapeString(project))
	b.WriteString("</h1>\n")
	for _, f := range p.Files {
		b.WriteString("    <a href=\"")
		b.WriteString(html.EscapeString(fileLink(upstreamName, project, f)))
		b.WriteString("\"")
		if f.RequiresPython != "" {
			b.WriteString(" data-requires-python=\"" + html.EscapeString(f.RequiresPython) + "\"")
		}
		if f.Yanked {
			b.WriteString(" data-yanked=\"" + html.EscapeString(f.YankedReason) + "\"")
		}
		if m := f.CoreMetadata; m != nil {
			v := "true"
			if name, value := firstHash(m.Hashes); name != "" {
				v = name + "=" + value
			}
			v = html.EscapeString(v)
			b.WriteString(" data-core-metadata=\"" + v + "\" data-dist-info-metadata=\"" + v + "\"")
		}
		if f.GPGSig != nil {
			b.WriteString(" data-gpg-sig=\"" + strconv.FormatBool(*f.GPGSig) + "\"")
		}
		b.WriteString(">")
		b.WriteString(html.EscapeString(f.Filename))
		b.WriteString("</a><br/>\n")
	}
	b.WriteString("  </body>\n</html>\n")
	return []byte(b.String())
}

// firstHash picks the hash an attribute advertises: sha256 when there is one,
// else the first by name, so that two renderings agree.
func firstHash(h map[string]string) (string, string) {
	return File{Hashes: h}.Hash()
}

// ETag is the validator of a rendered body: its sha256, quoted. It changes
// when the body does and not when anything else does, so a client that comes
// back with If-None-Match gets a 304 across restarts and across nodes.
func ETag(body []byte) string {
	sum := sha256.Sum256(body)
	return `"` + hex.EncodeToString(sum[:]) + `"`
}

// CacheControl is how long a client may keep a rendered page: the upstream's
// ttl, capped at ten minutes (spec §8.3).
func CacheControl(ttl config.TTL) string {
	d := maxPageMaxAge
	if !ttl.Forever && ttl.D < d {
		d = ttl.D
	}
	if d < 0 {
		d = 0
	}
	return "max-age=" + strconv.FormatInt(int64(d/time.Second), 10)
}
