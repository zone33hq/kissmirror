package apt

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"path"
	"strings"

	"github.com/jonhicks/kissmirror/internal/store"
	"github.com/ulikunitz/xz"
)

// indexKind says which index a file is, and so which fields name its files.
type indexKind int

const (
	// packagesIndex is a Packages index: one stanza per binary package, whose
	// Filename is the file's path from the archive root and SHA256 its hash.
	packagesIndex indexKind = iota
	// sourcesIndex is a Sources index: one stanza per source package, whose
	// Directory is the path of its files and Checksums-Sha256 one line per
	// file, "<hex> <size> <name>".
	sourcesIndex
)

// The compressions an index is read through, in the order the lookup
// prefers them when none is held (apt spec §4.4 step 2: the smallest first).
// Only what the standard library and the one allowed dependency decode is
// here: an archive that publishes nothing else (bz2, lzma or zstd only) has
// its indexes skipped as candidates, and its package files proxied.
var readableCompressions = []string{".xz", ".gz", ""}

// splitCompression splits an index path into the index it names and the
// compression of this variant: "main/binary-amd64/Packages.xz" gives
// "main/binary-amd64/Packages" and ".xz".
func splitCompression(p string) (base, ext string) {
	for _, e := range []string{".xz", ".gz", ".bz2", ".lzma", ".zst"} {
		if b, ok := strings.CutSuffix(p, e); ok {
			return b, e
		}
	}
	return p, ""
}

// decompress returns a reader of an index's text, by its compression. An xz
// index is read through xzGuard, which refuses a dictionary past maxXZDict.
func decompress(r io.Reader, ext string) (io.Reader, error) {
	switch ext {
	case ".xz":
		return xz.NewReader(bufio.NewReader(&xzGuard{r: r}))
	case ".gz":
		return gzip.NewReader(r)
	case "":
		return r, nil
	}
	return nil, fmt.Errorf("apt: cannot read an index compressed as %q", ext)
}

// maxLine is the longest line the index parser reads whole. The fields it
// needs are a path and a hash; a longer line — a Description, a list of
// Binary names — is only looked at for its field name, and the rest skipped.
const maxLine = 64 << 10

// parseIndex reads a Packages or Sources index and calls add for each file it
// lists, with the file's path from the archive root and its sha256 (§4.4
// step 2). A stanza that lacks what names its files, or names them with a
// path that could not be a key, is skipped; the input as a whole is refused
// only when it cannot be read. When add returns false the parse stops there,
// without reading further: that is how the lookup keeps an index within its
// budget.
func parseIndex(r io.Reader, kind indexKind, add func(p string, sum [32]byte) bool) error {
	br := bufio.NewReaderSize(r, maxLine)
	var st stanza
	for {
		line, err := readLine(br)
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		if len(bytes.TrimSpace(line)) == 0 {
			// A blank line ends the paragraph.
			if !st.flush(kind, add) {
				return nil
			}
		} else {
			st.line(line, kind)
		}
		if errors.Is(err, io.EOF) {
			st.flush(kind, add)
			return nil
		}
	}
}

// readLine returns the next line without its end of line, or its first
// maxLine bytes when it is longer. It returns io.EOF with the last line
// when the input ends; a nil line with io.EOF means there was none.
func readLine(br *bufio.Reader) ([]byte, error) {
	line, err := br.ReadSlice('\n')
	if errors.Is(err, bufio.ErrBufferFull) {
		// A long line: its start is all the parser may need, and the rest
		// is skipped up to the end of the line.
		head := append([]byte(nil), line...)
		for errors.Is(err, bufio.ErrBufferFull) {
			_, err = br.ReadSlice('\n')
		}
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		return head, err
	}
	if len(line) == 0 && err != nil {
		return nil, err
	}
	line = bytes.TrimSuffix(line, []byte("\n"))
	line = bytes.TrimSuffix(line, []byte("\r"))
	return line, err
}

// maxStanzaFiles is the most files one Sources stanza lists to the parser;
// the Checksums-Sha256 lines past it are ignored. A source package has a
// handful of files (a .dsc, an orig tarball or a few, a debian tarball or
// diff, their signatures); without a bound, one stanza of a million lines —
// a small Sources.xz — would be held whole until its blank line, which the
// lookup's budget cannot stop since nothing reaches add before it.
const maxStanzaFiles = 256

// stanza collects the fields of one paragraph that name its files.
type stanza struct {
	field     string // the lowercase name of the field being read
	filename  string
	sha256    string
	directory string
	files     []sourceFile // from Checksums-Sha256, at most maxStanzaFiles
}

// sourceFile is one Checksums-Sha256 line of a Sources stanza, parsed as it
// arrives.
type sourceFile struct {
	sum  [32]byte
	name string
}

// line takes one line of a paragraph, which is not blank.
func (s *stanza) line(b []byte, kind indexKind) {
	if b[0] == ' ' || b[0] == '\t' {
		if s.field == "checksums-sha256" && kind == sourcesIndex && len(s.files) < maxStanzaFiles {
			if f, ok := parseChecksumLine(b); ok {
				s.files = append(s.files, f)
			}
		}
		return
	}
	name, value, ok := bytes.Cut(b, []byte(":"))
	if !ok {
		return // not a field: a broken line is skipped, not fatal
	}
	s.field = strings.ToLower(string(bytes.TrimSpace(name)))
	v := string(bytes.TrimSpace(value))
	switch s.field {
	case "filename":
		s.filename = v
	case "sha256":
		s.sha256 = v
	case "directory":
		s.directory = v
	}
}

// flush hands the files of the paragraph to add and starts the next one. It
// returns false when add asked to stop.
func (s *stanza) flush(kind indexKind, add func(string, [32]byte) bool) bool {
	more := true
	switch kind {
	case packagesIndex:
		if p, ok := cleanIndexPath(s.filename); ok {
			if sum, ok := parseSHA256(s.sha256); ok {
				more = add(p, sum)
			}
		}
	case sourcesIndex:
		for _, f := range s.files {
			if p, ok := cleanIndexPath(path.Join(s.directory, f.name)); ok {
				if more = add(p, f.sum); !more {
					break
				}
			}
		}
	}
	// The files' array is kept for the next stanza: it is never longer
	// than maxStanzaFiles.
	*s = stanza{files: s.files[:0]}
	return more
}

// parseChecksumLine reads a Checksums-Sha256 line, "<hex> <size> <name>",
// without allocating unless it is kept: a line that is not three fields, or
// whose name could not be one segment of a key (a "/", or longer than
// store.MaxSegment), is skipped.
func parseChecksumLine(b []byte) (sourceFile, bool) {
	var f [3][]byte
	n := 0
	for field := range bytes.FieldsSeq(b) {
		if n == len(f) {
			return sourceFile{}, false
		}
		f[n] = field
		n++
	}
	if n != len(f) || len(f[2]) > store.MaxSegment || bytes.IndexByte(f[2], '/') >= 0 {
		return sourceFile{}, false
	}
	var sum [32]byte
	if len(f[0]) != 64 {
		return sourceFile{}, false
	}
	if _, err := hex.Decode(sum[:], f[0]); err != nil {
		return sourceFile{}, false
	}
	return sourceFile{sum: sum, name: string(f[2])}, true
}

// cleanIndexPath makes a Filename or a Directory-joined name a path from the
// archive root: without the "./" a flat repository writes, and valid as a
// key, since it becomes one (§6: package URLs are built from a Filename
// checked by store.ValidateKey, so they never leave the upstream's host).
func cleanIndexPath(p string) (string, bool) {
	for strings.HasPrefix(p, "./") {
		p = p[2:]
	}
	if p == "" || store.ValidateKey(p) != nil {
		return "", false
	}
	return p, true
}

// parseSHA256 reads a sha256 in hex, either case.
func parseSHA256(s string) ([32]byte, bool) {
	var sum [32]byte
	if len(s) != 64 {
		return sum, false
	}
	if _, err := hex.Decode(sum[:], []byte(s)); err != nil {
		return sum, false
	}
	return sum, true
}

// maxXZDict is the largest LZMA2 dictionary an xz index may declare. The
// decoder allocates the dictionary a block header asks for, whole, before it
// decodes a byte, and a header may ask for up to 4 GiB: a crafted index of a
// few hundred bytes would reserve that much, once per concurrent load. 64 MiB
// is what xz -9 uses; Debian's and Ubuntu's indexes use 8 MiB.
const maxXZDict = 64 << 20

// xzGuard reads an xz file under the decoder and walks its framing — stream
// headers, block headers, LZMA2 chunk headers, block padding and checks, the
// index, the footer, stream padding — without decoding anything, so that it
// reads every block header, of every stream, before the decoder does. A
// block whose LZMA2 filter declares a dictionary past maxXZDict fails the
// read that brings it, and the index is unreadable (§4.4 step 2: skipped,
// with an event). The decoder checks everything else; the guard only refuses
// what it cannot walk, which the decoder refuses too.
type xzGuard struct {
	r     io.Reader
	state xzState
	buf   []byte // the bytes of the structure being read
	want  int    // how many bytes that structure has, so far as known
	skip  int64  // bytes to pass over before reading the next structure
	check int64  // the size of a block's check, from the stream flags
	n     int64  // the bytes of the current block's data, or of the index
	left  uint64 // the index's varints still to read, once counted
	count bool   // whether the index's number of records is read
	err   error
}

type xzState int

const (
	xzAtStream xzState = iota // a stream header, or 4 bytes of stream padding
	xzAtBlock                 // a block header, or the index indicator
	xzAtChunk                 // an LZMA2 chunk header, or the end of the block's data
	xzAtIndex                 // one varint of the index
)

// xzCheckSize is the size of a block's check by the check ID of the stream
// flags (the xz file format, §3.4).
var xzCheckSize = [16]int64{0, 4, 4, 4, 8, 8, 8, 16, 16, 16, 32, 32, 32, 64, 64, 64}

func (g *xzGuard) Read(p []byte) (int, error) {
	if g.err != nil {
		return 0, g.err
	}
	if g.want == 0 {
		g.want = 4 // the stream starts with a header
	}
	n, err := g.r.Read(p)
	if ferr := g.feed(p[:n]); ferr != nil {
		g.err = ferr
		return 0, ferr
	}
	return n, err
}

// feed walks the bytes read.
func (g *xzGuard) feed(p []byte) error {
	for len(p) > 0 {
		if g.skip > 0 {
			k := int(min(g.skip, int64(len(p))))
			g.skip -= int64(k)
			p = p[k:]
			continue
		}
		k := min(g.want-len(g.buf), len(p))
		g.buf = append(g.buf, p[:k]...)
		p = p[k:]
		if len(g.buf) < g.want {
			return nil
		}
		if err := g.step(); err != nil {
			return err
		}
	}
	return nil
}

// next starts reading the next structure, of want bytes, after skip bytes.
func (g *xzGuard) next(s xzState, want int, skip int64) {
	g.state, g.want, g.skip, g.buf = s, want, skip, g.buf[:0]
}

// step reads the structure whose want bytes are in buf.
func (g *xzGuard) step() error {
	b := g.buf
	switch g.state {
	case xzAtStream:
		if len(b) == 4 {
			if bytes.Equal(b, []byte{0, 0, 0, 0}) {
				g.next(xzAtStream, 4, 0) // stream padding
			} else {
				g.want = 12
			}
			return nil
		}
		if !bytes.Equal(b[:6], []byte("\xfd7zXZ\x00")) || b[6] != 0 || b[7]&0xf0 != 0 {
			return errors.New("apt: not an xz stream header")
		}
		g.check = xzCheckSize[b[7]]
		g.next(xzAtBlock, 1, 0)
	case xzAtBlock:
		if len(b) == 1 {
			if b[0] == 0 { // the index indicator
				g.n, g.left, g.count = 1, 0, false
				g.next(xzAtIndex, 1, 0)
				return nil
			}
			g.want = (int(b[0]) + 1) * 4
			return nil
		}
		if err := checkXZBlockHeader(b); err != nil {
			return err
		}
		g.n = 0
		g.next(xzAtChunk, 1, 0)
	case xzAtChunk:
		c := b[0]
		switch {
		case len(b) == 1 && c == 0: // the end of the block's data
			g.n++
			g.next(xzAtBlock, 1, (4-g.n%4)%4+g.check)
		case len(b) == 1 && (c == 1 || c == 2): // an uncompressed chunk
			g.want = 3
		case len(b) == 1 && c >= 0xc0: // an LZMA chunk with properties
			g.want = 6
		case len(b) == 1 && c >= 0x80: // an LZMA chunk
			g.want = 5
		case len(b) == 1:
			return errors.New("apt: not an LZMA2 chunk in an xz block")
		case c < 0x80:
			g.n += int64(len(b)) + int64(b[1])<<8 + int64(b[2]) + 1
			g.next(xzAtChunk, 1, int64(b[1])<<8+int64(b[2])+1)
		default:
			g.n += int64(len(b)) + int64(b[3])<<8 + int64(b[4]) + 1
			g.next(xzAtChunk, 1, int64(b[3])<<8+int64(b[4])+1)
		}
	case xzAtIndex:
		if len(b) > 9 {
			return errors.New("apt: xz index varint too long")
		}
		if b[len(b)-1]&0x80 != 0 {
			g.want++
			return nil
		}
		g.n += int64(len(b))
		if !g.count { // the number of records, two varints each
			g.count = true
			v, _ := binary.Uvarint(b)
			if v > math.MaxUint64/2 {
				return errors.New("apt: xz index too long")
			}
			g.left = 2 * v
		} else {
			g.left--
		}
		if g.left > 0 {
			g.next(xzAtIndex, 1, 0)
			return nil
		}
		// The index padding, its CRC32 and the stream footer.
		g.next(xzAtStream, 4, (4-g.n%4)%4+4+12)
	}
	return nil
}

// checkXZBlockHeader reads the filters of an xz block header (the xz file
// format, §3.1) and refuses an LZMA2 dictionary past maxXZDict.
func checkXZBlockHeader(b []byte) error {
	flags := b[1]
	if flags&0x3c != 0 {
		return errors.New("apt: reserved xz block header flags")
	}
	r := bytes.NewReader(b[2 : len(b)-4])
	// The compressed and uncompressed sizes, when present.
	for _, bit := range []byte{0x40, 0x80} {
		if flags&bit != 0 {
			if _, err := binary.ReadUvarint(r); err != nil {
				return errors.New("apt: bad xz block header")
			}
		}
	}
	for range int(flags&3) + 1 {
		id, err := binary.ReadUvarint(r)
		if err != nil {
			return errors.New("apt: bad xz block header")
		}
		size, err := binary.ReadUvarint(r)
		if err != nil || size > uint64(r.Len()) {
			return errors.New("apt: bad xz block header")
		}
		props := make([]byte, size)
		r.Read(props)
		if id != 0x21 { // not LZMA2: the decoder refuses what it cannot run
			continue
		}
		if size != 1 || props[0] > 40 {
			return errors.New("apt: bad xz LZMA2 properties")
		}
		// The dictionary size code of LZMA2: 2 or 3, shifted by 11 + code/2;
		// 40 is 4 GiB - 1.
		c := props[0]
		dict := int64(2|c&1) << (11 + c/2)
		if c == 40 {
			dict = 1<<32 - 1
		}
		if dict > maxXZDict {
			return fmt.Errorf("apt: an xz block asks for a %d MiB dictionary, past the %d MiB allowed", dict>>20, maxXZDict>>20)
		}
	}
	return nil
}
