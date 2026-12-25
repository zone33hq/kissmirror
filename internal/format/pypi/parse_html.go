package pypi

import (
	"net/url"
	"path"
	"strings"
)

// ParseHTML reads a PEP 503 simple page. It is deliberately a small tolerant
// tokenizer rather than a conforming HTML parser: the format only needs the
// anchors of the page, and a repository manager that writes an unclosed tag
// somewhere else must not cost a mirror its page. Anything it cannot make
// sense of is skipped, and the function has no error case for that reason —
// the signature keeps one so that callers do not change when a body that
// cannot be a page at all (too large, not text) is rejected here.
//
// base is the page's own URL: relative links, which a Nexus-style repository
// serves, are resolved against it (spec §8.3), and against a <base href> when
// the page carries one.
func ParseHTML(body []byte, base *url.URL) (*Page, error) {
	p := &Page{}
	t := &tokenizer{s: string(body)}
	ref := base
	for {
		tag, ok := t.next()
		if !ok {
			return p, nil
		}
		switch tag.name {
		case "base":
			if href := strings.TrimSpace(tag.attr("href")); href != "" {
				if u, err := url.Parse(href); err == nil {
					ref = base.ResolveReference(u)
				}
			}
		case "meta":
			if strings.EqualFold(tag.attr("name"), "pypi:repository-version") {
				p.Meta.APIVersion = tag.attr("content")
			}
		case "a":
			if f, ok := anchorFile(tag, t.text(), base, ref); ok {
				p.Files = append(p.Files, f)
			}
		}
	}
}

// anchorFile turns one anchor into a file. An anchor without a usable href is
// not a file: it is a link to something else on the page. page is the page's
// own URL, base the one its relative links resolve against.
func anchorFile(tag startTag, text string, page, base *url.URL) (File, bool) {
	href := strings.TrimSpace(tag.attr("href"))
	if href == "" || !tag.has("href") {
		return File{}, false
	}
	u, err := url.Parse(href)
	if err != nil {
		return File{}, false
	}
	// An href that is only a fragment ("#sha256=…") or only a query ("?x=1")
	// names no file: it resolves to the page itself. So does one that leads
	// back to the page through a <base href>.
	abs, err := resolveFileURL(page, base, u)
	if err != nil {
		return File{}, false
	}
	f := File{RequiresPython: tag.attr("data-requires-python")}
	// The fragment carries the hash and is not part of the file's URL: it is
	// re-added, from the hash, by the renderers.
	fragment := abs.Fragment
	abs.Fragment, abs.RawFragment = "", ""
	f.URL = abs.String()

	f.Filename = strings.TrimSpace(text)
	if f.Filename == "" {
		// A page whose anchors carry no text still names the file in its URL.
		f.Filename = path.Base(abs.Path)
		if f.Filename == "/" || f.Filename == "." {
			return File{}, false
		}
	}
	if name, value, ok := strings.Cut(fragment, "="); ok && name != "" && value != "" {
		f.Hashes = map[string]string{strings.ToLower(name): value}
	}
	if tag.has("data-yanked") {
		f.Yanked, f.YankedReason = true, tag.attr("data-yanked")
	}
	if tag.has("data-gpg-sig") {
		sig := !strings.EqualFold(tag.attr("data-gpg-sig"), "false")
		f.GPGSig = &sig
	}
	f.CoreMetadata = anchorCoreMetadata(tag)
	return f, true
}

// anchorCoreMetadata reads data-core-metadata, or the older
// data-dist-info-metadata, whose value is "true" or "<hash name>=<value>".
func anchorCoreMetadata(tag startTag) *MetadataRef {
	for _, name := range []string{"data-core-metadata", "data-dist-info-metadata"} {
		if !tag.has(name) {
			continue
		}
		v := strings.TrimSpace(tag.attr(name))
		if strings.EqualFold(v, "false") {
			return nil
		}
		if hash, value, ok := strings.Cut(v, "="); ok && hash != "" && value != "" {
			return &MetadataRef{Hashes: map[string]string{strings.ToLower(hash): value}}
		}
		return &MetadataRef{}
	}
	return nil
}

// startTag is an opening tag: its lower-cased name and its attributes, in the
// order they were written, with lower-cased names and decoded values.
type startTag struct {
	name  string
	attrs []attr
}

type attr struct{ name, value string }

func (t startTag) attr(name string) string {
	for _, a := range t.attrs {
		if a.name == name {
			return a.value
		}
	}
	return ""
}

func (t startTag) has(name string) bool {
	for _, a := range t.attrs {
		if a.name == name {
			return true
		}
	}
	return false
}

// tokenizer walks a page looking for opening tags. Closing tags, comments,
// doctypes and processing instructions are skipped; text is read on demand,
// by text, right after an opening tag.
type tokenizer struct {
	s string
	i int
}

// next returns the next opening tag, or ok=false at the end of the document.
func (t *tokenizer) next() (startTag, bool) {
	for {
		lt := strings.IndexByte(t.s[t.i:], '<')
		if lt < 0 {
			t.i = len(t.s)
			return startTag{}, false
		}
		t.i += lt + 1
		switch {
		case t.skip("!--"):
			t.until("-->")
			continue
		case t.i < len(t.s) && (t.s[t.i] == '!' || t.s[t.i] == '?' || t.s[t.i] == '/'):
			t.until(">")
			continue
		}
		name := t.name()
		if name == "" {
			continue // "< " and the like: not a tag at all
		}
		return startTag{name: name, attrs: t.attributes()}, true
	}
}

// text is the character data that follows the tag just returned, up to the
// next tag, with entities decoded.
func (t *tokenizer) text() string {
	lt := strings.IndexByte(t.s[t.i:], '<')
	if lt < 0 {
		lt = len(t.s) - t.i
	}
	raw := t.s[t.i : t.i+lt]
	t.i += lt
	return decodeEntities(raw)
}

func (t *tokenizer) skip(prefix string) bool {
	if strings.HasPrefix(t.s[t.i:], prefix) {
		t.i += len(prefix)
		return true
	}
	return false
}

// until moves past the next occurrence of sep, or to the end of the document.
func (t *tokenizer) until(sep string) {
	if j := strings.Index(t.s[t.i:], sep); j >= 0 {
		t.i += j + len(sep)
		return
	}
	t.i = len(t.s)
}

// name reads a tag name, lower-cased.
func (t *tokenizer) name() string {
	start := t.i
	for t.i < len(t.s) && !isSpace(t.s[t.i]) && t.s[t.i] != '>' && t.s[t.i] != '/' {
		t.i++
	}
	return strings.ToLower(t.s[start:t.i])
}

// attributes reads the attributes of a tag and leaves the cursor just after
// its '>'. Unquoted, single-quoted and double-quoted values are all read, and
// an attribute without a value is kept with an empty one: data-yanked says
// what it says by being there.
func (t *tokenizer) attributes() []attr {
	var out []attr
	for {
		t.spaces()
		if t.i >= len(t.s) {
			return out
		}
		switch t.s[t.i] {
		case '>':
			t.i++
			return out
		case '/', '=':
			// A stray '/' ends a self-closing tag; a stray '=' belongs to
			// nothing. Neither is a name.
			t.i++
			continue
		}
		start := t.i
		for t.i < len(t.s) && !isSpace(t.s[t.i]) && t.s[t.i] != '=' && t.s[t.i] != '>' && t.s[t.i] != '/' {
			t.i++
		}
		name := strings.ToLower(t.s[start:t.i])
		if name == "" {
			continue
		}
		a := attr{name: name}
		save := t.i
		t.spaces()
		if t.i < len(t.s) && t.s[t.i] == '=' {
			t.i++
			a.value = t.value()
		} else {
			t.i = save // the space belongs to the next attribute
		}
		out = append(out, a)
	}
}

// value reads an attribute value, quoted or not, and decodes its entities.
func (t *tokenizer) value() string {
	t.spaces()
	if t.i >= len(t.s) {
		return ""
	}
	if q := t.s[t.i]; q == '"' || q == '\'' {
		t.i++
		start := t.i
		for t.i < len(t.s) && t.s[t.i] != q {
			t.i++
		}
		v := t.s[start:t.i]
		if t.i < len(t.s) {
			t.i++ // the closing quote
		}
		return decodeEntities(v)
	}
	start := t.i
	for t.i < len(t.s) && !isSpace(t.s[t.i]) && t.s[t.i] != '>' {
		t.i++
	}
	return decodeEntities(t.s[start:t.i])
}

func (t *tokenizer) spaces() {
	for t.i < len(t.s) && isSpace(t.s[t.i]) {
		t.i++
	}
}

func isSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f'
}

// namedEntities are the five entities XML defines, plus the two spellings of
// the apostrophe and the non-breaking space, which is what repository
// managers actually emit. Anything else is left as it stands: a link is more
// useful slightly wrong than dropped.
var namedEntities = map[string]rune{
	"amp": '&', "lt": '<', "gt": '>', "quot": '"', "apos": '\'', "nbsp": ' ',
}

// decodeEntities expands character references. An unterminated or unknown
// reference is copied through unchanged.
func decodeEntities(s string) string {
	if !strings.ContainsRune(s, '&') {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		if s[i] != '&' {
			b.WriteByte(s[i])
			i++
			continue
		}
		// A reference is short; a '&' followed by a distant ';' is just an
		// ampersand in the text. The scan stops where the answer would be
		// rejected anyway, or a run of '&' would cost a scan to the end of
		// the page for each one of them.
		semi := strings.IndexByte(s[i:min(i+14, len(s))], ';')
		if semi < 0 || semi > 12 {
			b.WriteByte('&')
			i++
			continue
		}
		ref := s[i+1 : i+semi]
		if r, ok := decodeReference(ref); ok {
			b.WriteRune(r)
			i += semi + 1
			continue
		}
		b.WriteByte('&')
		i++
	}
	return b.String()
}

// decodeReference reads the inside of a character reference: a name, or a
// decimal or hexadecimal code point.
func decodeReference(ref string) (rune, bool) {
	if ref == "" {
		return 0, false
	}
	if ref[0] != '#' {
		r, ok := namedEntities[strings.ToLower(ref)]
		return r, ok
	}
	digits, base := ref[1:], 10
	if len(digits) > 0 && (digits[0] == 'x' || digits[0] == 'X') {
		digits, base = digits[1:], 16
	}
	if digits == "" || len(digits) > 7 {
		return 0, false
	}
	var v int64
	for i := 0; i < len(digits); i++ {
		d := int64(-1)
		switch c := digits[i]; {
		case '0' <= c && c <= '9':
			d = int64(c - '0')
		case base == 16 && 'a' <= c && c <= 'f':
			d = int64(c-'a') + 10
		case base == 16 && 'A' <= c && c <= 'F':
			d = int64(c-'A') + 10
		}
		if d < 0 {
			return 0, false
		}
		v = v*int64(base) + d
	}
	// Surrogates and out-of-range code points would become U+FFFD, which in a
	// file name is worse than the reference as written.
	if v <= 0 || v > 0x10FFFF || (v >= 0xD800 && v <= 0xDFFF) {
		return 0, false
	}
	return rune(v), true
}
