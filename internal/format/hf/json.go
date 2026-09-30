package hf

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/jonhicks/kissmirror/internal/upstream"
)

// xetKey is the member every JSON answer loses (AI spec §5.3, survey U24):
// a client that finds it in a tree entry downloads the file from Xet,
// around the mirror, without asking the mirror for it.
const xetKey = "xetHash"

// maxDepth bounds how deep a document the stripper rewrites nests. The
// Hub's documents nest a few levels; one nested thousands of levels deep is
// no answer of the Hub's, and is refused rather than walked.
const maxDepth = 64

var errJSON = errors.New("hf: the upstream's answer is not the JSON expected")

// stripXet returns doc without any xetHash member, at any depth. The Hub
// always sends valid UTF-8. A document that has none is returned as it is,
// byte for byte; one that has some is read once as a stream of tokens, each
// written back compactly, so that the numbers, strings and member order of
// everything kept are the Hub's. The key is matched decoded: "xetHash" is
// xetHash too. The input is bounded by its caller (a page is at most
// upstream.MaxPage), and the output is at most twice the input (from escaping
// U+2028/U+2029 in re-encoded strings).
func stripXet(doc []byte) ([]byte, error) {
	if !utf8.Valid(doc) {
		return nil, errJSON
	}
	if !bytes.Contains(doc, []byte("xet")) && !bytes.Contains(doc, []byte(`\u`)) {
		if !json.Valid(doc) {
			return nil, errJSON
		}
		return doc, nil
	}
	dec := json.NewDecoder(bytes.NewReader(doc))
	dec.UseNumber()
	s := &stripper{dec: dec, out: make([]byte, 0, len(doc))}
	if err := s.value(0); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errJSON // something after the document
	}
	return s.out, nil
}

// stripper writes the document its decoder reads to out, without the
// xetHash members.
type stripper struct {
	dec *json.Decoder
	out []byte
}

// value copies one value, whose first token is the next one.
func (s *stripper) value(depth int) error {
	tok, err := s.dec.Token()
	if err != nil {
		return errJSON
	}
	return s.write(tok, depth)
}

func (s *stripper) write(tok json.Token, depth int) error {
	switch v := tok.(type) {
	case json.Delim:
		if depth >= maxDepth {
			return fmt.Errorf("%w: nested deeper than %d", errJSON, maxDepth)
		}
		switch v {
		case '{':
			return s.object(depth + 1)
		case '[':
			return s.array(depth + 1)
		}
		return errJSON
	case string:
		s.out = appendString(s.out, v)
	case json.Number:
		s.out = append(s.out, v...)
	case bool:
		if v {
			s.out = append(s.out, "true"...)
		} else {
			s.out = append(s.out, "false"...)
		}
	case nil:
		s.out = append(s.out, "null"...)
	default:
		return errJSON
	}
	return nil
}

func (s *stripper) object(depth int) error {
	s.out = append(s.out, '{')
	first := true
	for s.dec.More() {
		tok, err := s.dec.Token()
		key, ok := tok.(string)
		if err != nil || !ok {
			return errJSON
		}
		if key == xetKey {
			if err := s.skip(depth); err != nil {
				return err
			}
			continue
		}
		if !first {
			s.out = append(s.out, ',')
		}
		first = false
		s.out = appendString(s.out, key)
		s.out = append(s.out, ':')
		if err := s.value(depth); err != nil {
			return err
		}
	}
	if tok, err := s.dec.Token(); err != nil || tok != json.Delim('}') {
		return errJSON
	}
	s.out = append(s.out, '}')
	return nil
}

func (s *stripper) array(depth int) error {
	s.out = append(s.out, '[')
	first := true
	for s.dec.More() {
		if !first {
			s.out = append(s.out, ',')
		}
		first = false
		if err := s.value(depth); err != nil {
			return err
		}
	}
	if tok, err := s.dec.Token(); err != nil || tok != json.Delim(']') {
		return errJSON
	}
	s.out = append(s.out, ']')
	return nil
}

// skip reads one value and writes nothing.
func (s *stripper) skip(depth int) error {
	mark := len(s.out)
	err := s.value(depth)
	s.out = s.out[:mark]
	return err
}

// appendString writes a JSON string as encoding/json does, without the
// escaping of <, > and & meant for HTML: the Hub does not escape them.
func appendString(out []byte, v string) []byte {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v) // a string always encodes
	return append(out, bytes.TrimSuffix(b.Bytes(), []byte("\n"))...)
}

// treePage is a stored tree page (survey U11): the Hub's entries, without
// xetHash, and the cursor of the next page, which the Hub sends only in its
// Link header, "" on the last page. The cursor is tied to the page's
// commit, so the page never changes.
type treePage struct {
	Entries json.RawMessage `json:"entries"`
	Next    string          `json:"next"`
}

// cursorRE is a cursor as the Hub writes them, base64 of base64, and as
// the mirror accepts them from a client, up to maxCursor bytes.
var cursorRE = regexp.MustCompile(`^[A-Za-z0-9+/=_-]+$`)

// maxCursor bounds a cursor: the Hub's are a few hundred bytes.
const maxCursor = 4096

func validCursor(c string) bool { return len(c) <= maxCursor && cursorRE.MatchString(c) }

// newTreePage turns the Hub's answer for a tree page into what is stored:
// an array of entries, and the cursor of its Link rel="next".
func newTreePage(body []byte, link string) ([]byte, error) {
	entries, err := stripXet(body)
	if err != nil {
		return nil, err
	}
	if t := bytes.TrimSpace(entries); len(t) == 0 || t[0] != '[' {
		return nil, fmt.Errorf("%w: a tree page is not an array", errJSON)
	}
	next, err := nextCursor(link)
	if err != nil {
		return nil, err
	}
	return json.Marshal(treePage{Entries: entries, Next: next})
}

// readTreePage reads a stored tree page back.
func readTreePage(b []byte) (treePage, error) {
	var p treePage
	if err := json.Unmarshal(b, &p); err != nil || len(p.Entries) == 0 || (p.Next != "" && !validCursor(p.Next)) {
		return treePage{}, errJSON
	}
	return p, nil
}

// nextCursor is the cursor of the rel="next" URL of a Link header, "" when
// there is no next page. A next link whose target or cursor cannot be read is
// an upstream failure: a listing cut short would look complete, and the page
// is stored for good. The rel parameter is matched as RFC 8288 has it: its
// name and its values are case-insensitive, its value may be quoted or not,
// and it may list several relations (the final review of Plan U).
func nextCursor(link string) (string, error) {
	for _, part := range splitLinks(link) {
		start, end := strings.IndexByte(part, '<'), strings.LastIndexByte(part, '>')
		params := part
		if start >= 0 && end > start {
			params = part[end+1:]
		}
		if !relIsNext(params) {
			continue
		}
		if start < 0 || end < start {
			return "", fmt.Errorf("%w: the next link has no target", errJSON)
		}
		u, err := url.Parse(strings.TrimSpace(part[start+1 : end]))
		if err != nil {
			return "", fmt.Errorf("%w: the next link does not read", errJSON)
		}
		c := u.Query().Get("cursor")
		if !validCursor(c) {
			return "", fmt.Errorf("%w: the next link has no cursor", errJSON)
		}
		return c, nil
	}
	return "", nil
}

// relIsNext says whether the parameters of a link carry a rel that names
// "next", whatever its case, quoting or company.
func relIsNext(params string) bool {
	for _, p := range strings.Split(params, ";") {
		name, val, ok := strings.Cut(p, "=")
		if !ok || !strings.EqualFold(strings.TrimSpace(name), "rel") {
			continue
		}
		for _, r := range strings.Fields(strings.Trim(strings.TrimSpace(val), `"`)) {
			if strings.EqualFold(r, "next") {
				return true
			}
		}
	}
	return false
}

// splitLinks splits a Link header into its links. A URL of the Hub's holds
// no comma outside its brackets, and commas inside them are kept.
func splitLinks(link string) []string {
	var out []string
	depth, from := 0, 0
	for i := 0; i < len(link); i++ {
		switch link[i] {
		case '<':
			depth++
		case '>':
			depth--
		case ',':
			if depth == 0 {
				out = append(out, link[from:i])
				from = i + 1
			}
		}
	}
	return append(out, link[from:])
}

// maxRef bounds a ref: the Hub's is about 150 bytes.
const maxRef = 64 << 10

// ref is the Hub's answer for a revision with expand[]=sha&expand[]=gated
// (survey U2, U18): the canonical id, the commit, and whether the repo is
// gated today.
type ref struct {
	ID    string          `json:"id"`
	SHA   string          `json:"sha"`
	Gated json.RawMessage `json:"gated"`
}

// readRef reads and checks a ref.
func readRef(b []byte) (ref, error) {
	var r ref
	if len(b) > maxRef || json.Unmarshal(b, &r) != nil || !validID(r.ID) || !isCommit(r.SHA) {
		return ref{}, fmt.Errorf("%w: a ref must name a repo id and a commit", errJSON)
	}
	return r, nil
}

// gatedValue reads the Hub's gated field (survey §8.2): false, "auto" or
// "manual". Absent, null or false is not gated; anything else is, so that
// a value the Hub adds later is not read as an open door.
func gatedValue(v json.RawMessage) bool {
	s := string(bytes.TrimSpace(v))
	return s != "" && s != "false" && s != "null"
}

// gatedEither is whether a repo is gated at a commit reached through a
// ref (AI spec §8.1, survey U18): when the ref says so, fresher than the
// info, or when the info does. A ref that lacks the member reads as not
// gated, and must not overrule the info: the fail-closed reading wins. A
// repo un-gated since stays refused at the commits whose info says gated,
// which is the info's frozen answer (the review of Plan U, U-I1).
func gatedEither(ref json.RawMessage, info bool) bool { return gatedValue(ref) || info }

// pageBound is what a page may hold: the engine's own bound, restated so
// that the format's tests can name it.
const pageBound = upstream.MaxPage
