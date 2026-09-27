package rpm

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"

	"github.com/jonhicks/kissmirror/internal/store"
)

// pkgEntry is what a table keeps of one package a primary index lists (rpm
// spec §4.4 step 2): its name, which PackageName and the deny list read,
// and the checksum its file is verified against. The firewall step extends
// it with the version, the release and the architecture (§6).
type pkgEntry struct {
	name string
	sum  checksum
}

// entryCost is what a package entry costs the LRU besides its strings: the
// entry and its share of the map.
const entryCost = 48

// table is one parsed index the LRU keeps (rpm spec §4.4 step 3): a
// repomd.xml's entries, or a primary index's packages.
type table struct {
	// data are a repomd.xml's <data> entries by href, and primary the one
	// of type primary, nil when it lists none.
	data    map[string]dataEntry
	primary *dataEntry
	// pkgs are a primary index's packages by resolved path: the path below
	// the repo that a client asks for. outside says whether one of them is
	// not below the index's root, as Amazon Linux's are.
	pkgs    map[string]pkgEntry
	outside bool
}

// resolve is the path below the repo of a package location read against a
// root (rpm spec §4.4 step 2): the root joined with the href, cleaned, so
// that Amazon Linux's ../../../../blobstore/<sha>/<file>.rpm resolves
// against the root's directory. It gives false for a path that leaves the
// repo's path space (above the upstream URL's path), or that could not be
// a key.
func resolve(root, href string) (string, bool) {
	if href == "" || strings.HasPrefix(href, "/") || strings.Contains(href, "://") {
		return "", false
	}
	p := path.Join(root, href)
	if p == "." || p == ".." || strings.HasPrefix(p, "../") || store.ValidateKey(p) != nil {
		return "", false
	}
	return p, true
}

// parsePrimary reads a primary index, compressed with gzip, xz or zstd or
// not at all, into a table from the resolved path of each <package> to its
// name and checksum (rpm spec §4.4 step 2), starting from cost and within
// budget.
//
// The text is read as a stream with encoding/xml, under the bounds of §4.4
// step 3: at most textBound(budget) bytes of text, no token longer than
// maxToken, no element nested deeper than maxDepth, and the decompressors'
// own. Entries are added while the table costs no more than budget; once
// one makes the cost exceed it, the read stops there: the table is then
// larger than the whole LRU, which does not keep it and remembers the
// index as oversize instead (lookups.put).
//
// leftOut counts the packages kept out of the table: no location, a
// location with xml:base or one whose resolved path leaves the repo's path
// space, no checksum of a type the format verifies with, a field longer
// than maxField.
func parsePrimary(r io.Reader, root string, cost, budget int64) (t table, total int64, leftOut int, err error) {
	text, done, err := decompress(r, textBound(budget))
	if err != nil {
		return table{}, 0, 0, err
	}
	defer done()
	d := xml.NewDecoder(&tokenBound{r: text, skipFormat: true})
	t = table{pkgs: map[string]pkgEntry{}}
	var (
		depth              int
		inPkg              bool
		field              string // "name" or "checksum" while its text is read
		name, sumType, sum string
		href               string
		base, seen         bool
		long               bool // a field of the package is longer than maxField
	)
	for {
		tok, err := d.RawToken()
		if errors.Is(err, io.EOF) {
			if depth != 0 || !seen {
				return table{}, 0, 0, errNotXML(io.ErrUnexpectedEOF)
			}
			return t, max(cost, 0), leftOut, nil
		}
		if err != nil {
			return table{}, 0, 0, errNotXML(err)
		}
		switch tok := tok.(type) {
		case xml.StartElement:
			if depth++; depth > maxDepth {
				return table{}, 0, 0, errDepth
			}
			switch {
			case depth == 1 && (seen || tok.Name.Space != "" || tok.Name.Local != "metadata"):
				return table{}, 0, 0, errors.New("rpm: the file is not a primary index")
			case depth == 1:
				seen = true
			case depth == 2 && tok.Name.Space == "" && tok.Name.Local == "package":
				inPkg, name, sumType, sum, href, base, long = true, "", "", "", "", false, false
			case depth == 3 && inPkg && tok.Name.Space == "":
				switch tok.Name.Local {
				case "name":
					field = "name"
				case "checksum":
					field, sumType = "checksum", attr(tok, "", "type")
				case "location":
					href, base = attr(tok, "", "href"), hasAttr(tok, "xml", "base")
					long = long || len(href) > maxField
				}
			}
		case xml.CharData:
			switch field {
			case "name":
				long = long || !addField(&name, tok)
			case "checksum":
				long = long || !addField(&sum, tok)
			}
		case xml.EndElement:
			switch {
			case depth == 3:
				field = ""
			case depth == 2 && inPkg:
				inPkg = false
				c, okSum := parseChecksum(sumType, sum)
				p, okPath := resolve(root, href)
				if !okSum || !okPath || base || long {
					leftOut++
					break
				}
				if _, dup := t.pkgs[p]; dup {
					break
				}
				name = strings.TrimSpace(name)
				t.pkgs[p] = pkgEntry{name: name, sum: c}
				t.outside = t.outside || !strings.HasPrefix(p, root)
				if cost += int64(len(p)+len(name)+len(c.hex)) + entryCost; cost > budget {
					// Past the budget: the LRU will not keep the table, so
					// reading further would only cost time.
					return t, cost, leftOut, nil
				}
			}
			depth--
		}
	}
}

// The bounds of an XML index (rpm spec §4.2, §4.4 step 3).
const (
	// maxToken is the longest token an XML index may hold: an element's
	// tag with its attributes, a run of character data, a comment, a CDATA
	// section or a processing instruction. encoding/xml holds
	// a whole token in memory, however long, so the text is refused before
	// a longer one reaches it. createrepo_c's longest tokens are
	// descriptions, a few KB.
	maxToken = 64 << 10
	// maxDepth is how deeply an XML index may nest its elements: primary.xml
	// nests five deep, repomd.xml three.
	maxDepth = 64
	// maxField is the longest text a reader keeps of one field: a package's
	// name, a checksum, a location, a size. encoding/xml hands over one
	// token per CDATA section and per run of text between comments, so the
	// token bound alone leaves a field made of many short ones growing up to
	// the text bound. An entry with a longer field is left out and counted.
	// RPM names are well under 256 bytes, a checksum is at most 128 hex
	// digits, and the longest location of the presets is under 200 bytes.
	maxField = 1 << 10
)

// addField appends a token of text to a field, and reports false when the
// field would then be longer than maxField, leaving it as it was.
func addField(field *string, tok []byte) bool {
	if len(*field)+len(tok) > maxField {
		return false
	}
	*field += string(tok)
	return true
}

var errDepth = fmt.Errorf("rpm: the index nests its elements deeper than %d", maxDepth)

// errToken is an index with a token longer than maxToken.
var errToken = fmt.Errorf("rpm: the index has a token longer than %d bytes", maxToken)

// errDirective is an index with a directive (<!DOCTYPE …>, <!ENTITY …>):
// createrepo_c never writes one, and encoding/xml reads a comment inside
// one as part of it, a '>' in the comment included, which a lexer of
// token boundaries could only follow by parsing a DTD. Refused whole, so
// that the token bound and encoding/xml never disagree on where a token
// ends (rpm spec §4.4 step 3).
var errDirective = errors.New("rpm: the index has a directive (<!DOCTYPE or <!ENTITY), which no repository metadata holds")

// lexState is where tokenBound is in the XML text.
type lexState int

const (
	lexText    lexState = iota // character data, or nothing yet
	lexOpen                    // just after '<'
	lexBang                    // after "<!": a comment, a CDATA section or a directive
	lexTag                     // an element's tag, up to its '>'
	lexComment                 // up to "-->"
	lexCDATA                   // up to "]]>"
	lexPI                      // a processing instruction, up to "?>"
)

// tokenBound is the text an XML reader is given, refused as soon as one of
// its tokens grows past maxToken (rpm spec §4.4 step 3): encoding/xml has no
// bound of its own, and reads a token whole before it hands it over, so a
// hostile index of one endless description or attribute would be held in
// memory up to the text's own bound. It follows the text with a small
// lexer of XML's token boundaries: '<' starts markup, and markup ends at
// the '>' of its kind, quotes, comments, CDATA sections and processing
// instructions understood. A directive is refused (errDirective).
//
// With skipFormat, the content of each <format> element is left out of
// what the XML reader is given: the reader then sees <format></format>.
// The primary reader keeps nothing of it, and it is most of a primary
// index's text (provides, requires, files): Oracle Linux 9's baseos/latest
// primary.xml is 1.09 GB of text, which encoding/xml takes about 10 seconds
// to tokenize, for a table of 3.6 MB. The content is not lexed: a
// </format> inside a comment or a CDATA section there ends it early, and
// what follows is read as it comes, which only a hand-written index would
// do, and which only costs the mirror the entries that follow.
type tokenBound struct {
	r          io.Reader
	skipFormat bool
	buf        []byte // what is read from r
	out        []byte // the bytes the next Read hands over
	end        error  // r's error, handed over once out is empty
	state      lexState
	run        int    // bytes of the current token so far
	quote      byte   // the quote an attribute value is open with, or 0
	tail       int    // how many of the closing delimiter's leading bytes were just read
	bang       []byte // the bytes after "<!" while it is not yet known whether they open a comment or a CDATA section
	head       []byte // the first bytes of a tag, to tell <format>
	skipping   bool   // inside <format>, looking for </format>
	match      int    // how much of </format> was just read
	err        error
}

// The element whose content skipFormat leaves out.
const (
	formatOpen  = "<format>"
	formatClose = "</format>"
)

func (t *tokenBound) Read(p []byte) (int, error) {
	for len(t.out) == 0 {
		if t.err != nil {
			return 0, t.err
		}
		if t.end != nil {
			t.err = t.end
			return 0, t.err
		}
		if t.buf == nil {
			t.buf = make([]byte, 32<<10)
		}
		n, err := t.r.Read(t.buf)
		t.out = t.out[:0]
		if lerr := t.scan(t.buf[:n]); lerr != nil {
			t.err = lerr
			return 0, lerr
		}
		t.end = err
	}
	n := copy(p, t.out)
	t.out = t.out[n:]
	return n, nil
}

// scan follows the token boundaries through b, and appends to out what the
// XML reader is given.
func (t *tokenBound) scan(b []byte) error {
	for i := 0; i < len(b); i++ {
		if t.skipping {
			// Up to </format>, not handed over and not lexed.
			if t.match == 0 {
				j := bytes.IndexByte(b[i:], '<')
				if j < 0 {
					break
				}
				i += j
			}
			if b[i] == formatClose[t.match] {
				t.match++
			} else if t.match = 0; b[i] == '<' {
				t.match = 1
			}
			if t.match == len(formatClose) {
				t.skipping, t.match = false, 0
				t.out = append(t.out, formatClose...)
			}
			continue
		}
		if t.state == lexText {
			// Character data runs to the next '<': it is handed over whole.
			j := bytes.IndexByte(b[i:], '<')
			if j < 0 {
				t.run += len(b) - i
				t.out = append(t.out, b[i:]...)
				break
			}
			t.run += j
			if t.run > maxToken {
				return errToken
			}
			t.out = append(t.out, b[i:i+j+1]...)
			i += j
			t.state, t.run, t.head = lexOpen, 1, append(t.head[:0], '<')
			continue
		}
		t.run++
		if t.run > maxToken {
			return errToken
		}
		t.out = append(t.out, b[i])
		if err := t.step(b[i]); err != nil {
			return err
		}
	}
	if t.run > maxToken {
		return errToken
	}
	return nil
}

// step moves the lexer over one byte of markup. It fails on a directive.
func (t *tokenBound) step(c byte) error {
	switch t.state {
	case lexOpen:
		t.head = append(t.head, c)
		switch c {
		case '!':
			t.state, t.bang = lexBang, t.bang[:0]
		case '?':
			t.state, t.tail = lexPI, 0
		default:
			t.state, t.quote = lexTag, 0
			t.tagByte(c)
		}
	case lexBang:
		t.bang = append(t.bang, c)
		switch {
		case string(t.bang) == "--":
			t.state, t.tail = lexComment, 0
		case string(t.bang) == "[CDATA[":
			t.state, t.tail = lexCDATA, 0
		case bytes.HasPrefix([]byte("--"), t.bang) || bytes.HasPrefix([]byte("[CDATA["), t.bang):
			// Still one or the other.
		default:
			return errDirective
		}
	case lexTag:
		if len(t.head) < len(formatOpen) {
			t.head = append(t.head, c)
		}
		t.tagByte(c)
	case lexComment:
		t.closeOn(c, '-', 2)
	case lexCDATA:
		t.closeOn(c, ']', 2)
	case lexPI:
		t.closeOn(c, '?', 1)
	}
	return nil
}

// tagByte is one byte of an element's tag: it ends at the first '>' outside
// a quoted attribute value.
func (t *tokenBound) tagByte(c byte) {
	switch {
	case t.quote != 0:
		if c == t.quote {
			t.quote = 0
		}
	case c == '"' || c == '\'':
		t.quote = c
	case c == '>':
		format := t.skipFormat && t.run == len(formatOpen) && string(t.head) == formatOpen
		t.close()
		t.skipping = format
	}
}

// closeOn ends a comment, a CDATA section or a processing instruction at a
// '>' that follows n bytes of mark.
func (t *tokenBound) closeOn(c, mark byte, n int) {
	switch {
	case c == '>' && t.tail >= n:
		t.close()
	case c == mark:
		t.tail++
	default:
		t.tail = 0
	}
}

// close ends the markup: what follows is character data, a new token.
func (t *tokenBound) close() {
	t.state, t.run, t.tail, t.quote = lexText, 0, 0, 0
}

// errNotXML wraps what encoding/xml says of a text it refuses.
func errNotXML(err error) error {
	if errors.Is(err, errToken) || errors.Is(err, errDirective) || errors.Is(err, errTextBound) || errors.Is(err, errOverhead) {
		return err
	}
	return fmt.Errorf("rpm: the index is not XML: %w", err)
}
