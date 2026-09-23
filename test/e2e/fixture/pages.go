package fixture

import (
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"strings"
)

// pageJSON is a PEP 691 page: absolute file URLs on the fixture's own host
// (which is what the file-host filter of §8.3 accepts), core-metadata hashes,
// sizes, upload times and the PEP 700 version list.
func (u *Upstream) pageJSON(r *http.Request, p *Project) []byte {
	base := "http://" + r.Host
	type meta struct {
		APIVersion string `json:"api-version"`
	}
	type file struct {
		Filename       string            `json:"filename"`
		URL            string            `json:"url"`
		Hashes         map[string]string `json:"hashes"`
		RequiresPython string            `json:"requires-python,omitempty"`
		CoreMetadata   map[string]string `json:"core-metadata,omitempty"`
		Size           int64             `json:"size"`
		UploadTime     string            `json:"upload-time"`
		Yanked         bool              `json:"yanked"`
	}
	doc := struct {
		Meta     meta     `json:"meta"`
		Name     string   `json:"name"`
		Versions []string `json:"versions"`
		Files    []file   `json:"files"`
	}{Meta: meta{APIVersion: "1.1"}, Name: p.Name, Versions: p.Versions()}
	for _, d := range p.Dists {
		f := file{
			Filename:       d.Filename,
			URL:            base + PackagePrefix(d.Project) + d.Filename,
			Hashes:         map[string]string{"sha256": d.SHA256},
			RequiresPython: d.RequiresPython,
			Size:           int64(len(d.Bytes)),
			UploadTime:     d.UploadTime.UTC().Format("2006-01-02T15:04:05.000000Z"),
		}
		if d.CoreMetadata {
			f.CoreMetadata = map[string]string{"sha256": d.MetadataSHA256}
		}
		doc.Files = append(doc.Files, f)
	}
	body, err := json.Marshal(doc)
	if err != nil {
		panic("fixture: " + err.Error())
	}
	return body
}

// pageHTML is a PEP 503 page as a Nexus-like mirror writes it: no JSON, and
// links relative to the page, which is the case that breaks a mirror that
// resolves them against the wrong base.
func (u *Upstream) pageHTML(p *Project) []byte {
	var b strings.Builder
	b.WriteString("<!DOCTYPE html>\n<html>\n<head>\n")
	fmt.Fprintf(&b, "  <meta name=\"pypi:repository-version\" content=\"1.0\">\n  <title>Links for %s</title>\n", html.EscapeString(p.Name))
	b.WriteString("</head>\n<body>\n")
	fmt.Fprintf(&b, "<h1>Links for %s</h1>\n", html.EscapeString(p.Name))
	for _, d := range p.Dists {
		// "../../packages/…" resolves against /simple/<project>/, which is
		// what a client — and KissMirror's parser — must do with it.
		link := "../../packages/" + d.Project + "/" + d.Filename + "#sha256=" + d.SHA256
		b.WriteString("<a href=\"" + html.EscapeString(link) + "\"")
		if d.RequiresPython != "" {
			fmt.Fprintf(&b, " data-requires-python=\"%s\"", html.EscapeString(d.RequiresPython))
		}
		if d.CoreMetadata {
			fmt.Fprintf(&b, " data-core-metadata=\"sha256=%s\" data-dist-info-metadata=\"sha256=%s\"",
				d.MetadataSHA256, d.MetadataSHA256)
		}
		fmt.Fprintf(&b, ">%s</a><br/>\n", html.EscapeString(d.Filename))
	}
	b.WriteString("</body>\n</html>\n")
	return []byte(b.String())
}
