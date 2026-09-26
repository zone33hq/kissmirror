package main

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// One pypi install (bench packages spec §4.2), as pip does it for a
// requirement it resolves to one wheel: the project page with pip's PEP 691
// Accept, which the mirror answers with its JSON rendering, then the chosen
// wheel's PEP 658 .metadata and the wheel itself, both at the URL the page
// gives. The URL is read from the page as it was served, so an install also
// checks that the mirror's link points at the mirror; the page itself is
// checked byte for byte against the rendering the generator wrote.

func init() { registerPkgFormat(pypiFormat{}) }

// pypiAccept is pip's own Accept for a project page
// (pip/_internal/index/collector.py).
var pypiAccept = http.Header{"Accept": []string{pypiJSONType + ", " + pypiHTMLv1Type + "; q=0.1, " + pypiHTMLType + "; q=0.01"}}

// repoYAML points the bench repo at the upstream's simple index, as a pypi
// upstream is the URL one would give pip as --index-url; the upstream is
// named as the links of the served pages expect it (pypiUpstreamName).
func (pypiFormat) repoYAML(upstream string) string {
	return "format: pypi\nupstreams:\n  - name: " + pypiUpstreamName + "\n    url: \"" + upstream + "simple/\"\n    ttl: 8760h\n"
}

// prepare: pip has nothing to do before its installs.
func (pypiFormat) metadataRow() string {
	return "the project page (PEP 691 JSON), rendered from the render cache (parsed and rendered again beyond it), " +
		"and the wheel's .metadata, sent from the store with sendfile: half the requests each"
}

func (pypiFormat) prepare(context.Context, *pkgClient, []pkgObject) []pkgFetch { return nil }

func (pypiFormat) install(ctx context.Context, c *pkgClient, p *pkgPackage) []pkgFetch {
	served, meta, wheel := p.Metadata[pypiServed], p.Metadata[pypiCoreMetadata], p.Files[0]
	page := c.url(served.Path)
	f, body := c.metadata(ctx, page, served.Path, pypiAccept)
	verifyBody(&f, body, served)
	if f.Err != nil {
		return []pkgFetch{f}
	}
	name := wheel.Path[strings.LastIndexByte(wheel.Path, '/')+1:]
	u, ok := pypiFileURL(body, page, name)
	if path, under := c.pathOf(u); !ok || !under || path != wheel.Path {
		f.Err = fmt.Errorf("loadgen: get %s: the page's link to %s resolves to %q, not %s: the mirror did not point it at itself",
			served.Path, name, u, c.url(wheel.Path))
		return []pkgFetch{f}
	}
	// PEP 658: the metadata is at the file's URL, without its fragment, and
	// .metadata; the page's core-metadata hash was checked with the page.
	m, body := c.metadata(ctx, u+metadataExt, meta.Path, nil)
	verifyBody(&m, body, meta)
	if m.Err != nil {
		return []pkgFetch{f, m}
	}
	return []pkgFetch{f, m, c.file(ctx, u, wheel)}
}

// pypiFileURL reads the link to the file named name out of a served JSON
// page and resolves it against the page's URL, without its fragment. The
// url of an entry comes after its filename, as the keys are sorted. It
// reads the bytes rather than decoding the page: a warm run asks for
// hundreds of megabytes of pages a second, and the digest has already been
// checked.
func pypiFileURL(body []byte, page, name string) (string, bool) {
	at := bytes.Index(body, []byte(`"filename":"`+name+`"`))
	if at < 0 {
		return "", false
	}
	key := []byte(`"url":"`)
	start := bytes.Index(body[at:], key)
	if start < 0 {
		return "", false
	}
	start += at + len(key)
	end := bytes.IndexByte(body[start:], '"')
	if end < 0 {
		return "", false
	}
	link := string(body[start : start+end])
	base, err := url.Parse(page)
	ref, err2 := url.Parse(link)
	if err != nil || err2 != nil || strings.Contains(link, `\`) {
		return "", false
	}
	u := base.ResolveReference(ref)
	u.Fragment, u.RawFragment = "", ""
	return u.String(), true
}
