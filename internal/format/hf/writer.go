package hf

import (
	"bytes"
	"net/http"
	"path"
	"strconv"
	"strings"
)

// guard is the writer every answer of an hf repo goes through (AI spec
// §5.3, survey U24): whatever wrote the answer, the mirror, a fill, a
// pass-through of the engine's or a relayed POST, it leaves with no
// X-Xet-* header, no Link but the mirror's own, and no Location off the
// mirror. A client that sees none of them downloads with one plain GET,
// through the mirror.
type guard struct {
	http.ResponseWriter
	link    string // the Link the mirror sets itself, a tree page's next
	wrote   bool
	onWrite func(status int) (int, bool) // a resolve's file headers and error mapping; nil for none
	swallow bool                         // the answer was replaced: the engine's body goes nowhere
}

func (g *guard) WriteHeader(status int) {
	if g.wrote {
		return
	}
	g.wrote = true
	h := g.Header()
	for k := range h {
		if strings.HasPrefix(http.CanonicalHeaderKey(k), "X-Xet-") {
			delete(h, k)
		}
	}
	h.Del("Link")
	if g.link != "" {
		h.Set("Link", g.link)
	}
	if loc := h.Get("Location"); loc != "" && !onMirror(loc) {
		h.Del("Location")
	}
	if g.onWrite != nil {
		var replaced bool
		if status, replaced = g.onWrite(status); replaced {
			g.swallow = true
			return
		}
	}
	g.ResponseWriter.WriteHeader(status)
}

func (g *guard) Write(p []byte) (int, error) {
	if !g.wrote {
		g.WriteHeader(http.StatusOK)
	}
	if g.swallow {
		return len(p), nil
	}
	return g.ResponseWriter.Write(p)
}

func (g *guard) Flush() {
	if !g.wrote {
		g.WriteHeader(http.StatusOK)
	}
	if f, ok := g.ResponseWriter.(http.Flusher); ok && !g.swallow {
		f.Flush()
	}
}

func (g *guard) Unwrap() http.ResponseWriter { return g.ResponseWriter }

// onMirror reports whether a Location stays on the mirror: a path of its
// own, never a URL with a host (a CDN's) nor a scheme-relative one.
func onMirror(loc string) bool {
	return strings.HasPrefix(loc, "/") && !strings.HasPrefix(loc, "//") && !strings.HasPrefix(loc, `/\`)
}

// setFileHeaders sets the headers of a resolve answer that huggingface_hub
// reads (AI spec §5.3; file_download.py, get_hf_file_metadata): the commit,
// the ETag (the sha256 of an LFS or Xet file, the git blob sha1 of any
// other, quoted as the Hub quotes them), X-Linked-Etag and X-Linked-Size
// for an LFS or Xet file, and the Hub's Content-Disposition.
func setFileHeaders(h http.Header, sha, file string, e entry) {
	h.Set(headerRepoCommit, sha)
	h.Set("ETag", fileETag(e))
	if e.lfs() {
		h.Set(headerLinkedETag, fileETag(e))
		h.Set(headerLinkedSize, strconv.FormatInt(e.size, 10))
	}
	h.Set("Content-Disposition", contentDisposition(file))
}

// fileETag is the quoted hash a file is named by.
func fileETag(e entry) string {
	if e.lfs() {
		return `"` + e.sha256 + `"`
	}
	return `"` + e.oid + `"`
}

// contentDisposition is the Hub's header for a file (survey §8.1):
// inline; filename*=UTF-8”<name>; filename="<name>";, the second name in
// ASCII for the clients that read only it.
func contentDisposition(file string) string {
	base := path.Base(file)
	return "inline; filename*=UTF-8''" + ext5987(base) + `; filename="` + asciiName(base) + `";`
}

// ext5987 is a value of RFC 8187: attr-chars as they are, every other byte
// percent-encoded.
func ext5987(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if wordByte(c) || strings.IndexByte("!#$&+-.^`|~", c) >= 0 {
			b.WriteByte(c)
			continue
		}
		b.WriteString("%" + strings.ToUpper(strconv.FormatInt(int64(c)|0x100, 16)[1:]))
	}
	return b.String()
}

// asciiName is a file name for a quoted-string: printable ASCII, with '"'
// and '\' replaced.
func asciiName(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r > 0x7e || r == '"' || r == '\\' {
			return '_'
		}
		return r
	}, s)
}

// buffered holds an answer the engine relays (Engine.Forward), so that its
// body can lose its xetHash members before it is sent (survey U9, U16, U24).
// The engine reads the whole answer, at most upstream.MaxPage, before it
// writes it, so holding it here costs no more.
type buffered struct {
	h      http.Header
	status int
	body   bytes.Buffer
}

func newBuffered() *buffered { return &buffered{h: http.Header{}} }

func (b *buffered) Header() http.Header { return b.h }

func (b *buffered) WriteHeader(status int) {
	if b.status == 0 {
		b.status = status
	}
}

func (b *buffered) Write(p []byte) (int, error) {
	if b.status == 0 {
		b.status = http.StatusOK
	}
	return b.body.Write(p)
}
