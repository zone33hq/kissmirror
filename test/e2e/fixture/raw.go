package fixture

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"fmt"
	"html"
	"net/http"
	"sort"
	"strings"

	rawfmt "github.com/jonhicks/kissmirror/internal/format/raw"
)

// RawExamplePath is the path every raw guide downloads. It is the format
// package's own constant, so that a guide and this fixture cannot drift
// apart: spec §2 wants the published snippet run as published.
const RawExamplePath = rawfmt.ExamplePath

// RawLargePath is a few megabytes of deterministic bytes: what a Range
// request and a HEAD are asked about, and what makes "downloaded once" worth
// asserting.
const RawLargePath = "large/blob.bin"

// tree is the raw repository the fixture serves under /raw/.
type tree struct {
	files map[string][]byte
	dirs  map[string][]string
}

func newTree(largeMiB int64) *tree {
	t := &tree{files: map[string][]byte{}, dirs: map[string][]string{}}
	t.add(RawExamplePath, exampleTarball())
	t.add(RawLargePath, blob(largeMiB<<20))
	t.add("notes/README.txt", []byte("The KissMirror offline client matrix serves this tree.\n"))
	return t
}

func (t *tree) add(path string, body []byte) {
	t.files[path] = body
	// Every ancestor becomes a listing, so that the pass-through case of
	// §8.5 (a path that ends in "/") has something to relay.
	for {
		dir, base, ok := cut(path)
		if !ok {
			t.dirs[""] = append(t.dirs[""], base)
			return
		}
		t.dirs[dir] = append(t.dirs[dir], base)
		path = strings.TrimSuffix(dir, "/")
	}
}

// cut splits "a/b/c" into "a/b/" and "c".
func cut(path string) (dir, base string, ok bool) {
	i := strings.LastIndex(path, "/")
	if i < 0 {
		return "", path, false
	}
	return path[:i+1], path[i+1:], true
}

// Blob returns the bytes of a raw file, so that a test can assert what a
// client downloaded without reading the fixture's fields.
func (u *Upstream) Blob(path string) []byte {
	if u.raw == nil {
		return nil
	}
	return u.raw.files[path]
}

func (u *Upstream) serveRaw(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/raw/")
	if body, ok := u.raw.files[rest]; ok {
		w.Header().Set("Content-Type", contentType(rest))
		http.ServeContent(w, r, "", wheelEpoch, bytes.NewReader(body))
		return
	}
	if !strings.HasSuffix(rest, "/") && rest != "" {
		http.NotFound(w, r)
		return
	}
	entries, ok := u.raw.dirs[rest]
	if !ok {
		http.NotFound(w, r)
		return
	}
	names := append([]string(nil), entries...)
	sort.Strings(names)
	var b strings.Builder
	b.WriteString("<!DOCTYPE html>\n<html><body>\n")
	for _, n := range names {
		suffix := ""
		if _, isFile := u.raw.files[rest+n]; !isFile {
			suffix = "/"
		}
		fmt.Fprintf(&b, "<a href=\"%s%s\">%s%s</a><br/>\n", html.EscapeString(n), suffix, html.EscapeString(n), suffix)
	}
	b.WriteString("</body></html>\n")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write([]byte(b.String()))
}

func contentType(path string) string {
	switch {
	case strings.HasSuffix(path, ".tar.gz"):
		return "application/gzip"
	case strings.HasSuffix(path, ".txt"):
		return "text/plain; charset=utf-8"
	}
	return "application/octet-stream"
}

// exampleTarball is a real gzipped tar, so that a row can unpack what it
// downloaded and prove the bytes survived the mirror.
func exampleTarball() []byte {
	var raw bytes.Buffer
	gz := gzip.NewWriter(&raw)
	tw := tar.NewWriter(gz)
	body := "KissMirror raw fixture, example 1.0\n"
	hdr := &tar.Header{Name: "example-1.0/VERSION", Mode: 0o644, Size: int64(len(body)), ModTime: wheelEpoch}
	if err := tw.WriteHeader(hdr); err != nil {
		panic("fixture: " + err.Error())
	}
	if _, err := tw.Write([]byte(body)); err != nil {
		panic("fixture: " + err.Error())
	}
	if err := tw.Close(); err != nil {
		panic("fixture: " + err.Error())
	}
	if err := gz.Close(); err != nil {
		panic("fixture: " + err.Error())
	}
	return raw.Bytes()
}

// blob is n deterministic bytes: a counter, so that a Range request can be
// checked against what the offset should hold.
func blob(n int64) []byte {
	out := make([]byte, n)
	for i := range out {
		out[i] = byte('a' + i%26)
	}
	return out
}
