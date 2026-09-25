package apt

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"

	"github.com/jonhicks/kissmirror/internal/store"
	"github.com/jonhicks/kissmirror/internal/xz"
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
// Only what the standard library and internal/xz decode is here: an
// archive that publishes nothing else (bz2, lzma or zstd only) has its
// indexes skipped as candidates, and its package files proxied.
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

// decompress returns a reader of an index's text, by its compression.
//
// An xz index is read by internal/xz (github.com/xi2/xz, a port of XZ
// Embedded, vendored and patched), under a dictionary ceiling of maxXZDict:
// a block whose LZMA2 filter declares more fails the read that brings its
// header, before anything is allocated for it, in any block of any stream,
// and the index is unreadable (§4.4 step 2: skipped, with an event). The
// reader keeps one dictionary for all the blocks and streams of a file,
// grown only when a block asks for a larger one, so a file of many small
// blocks costs one dictionary, not one per block; and it refuses an LZMA2
// chunk whose declared compressed size is not exactly what it decodes, so
// no bytes hide inside a chunk. Streams concatenated, stream padding and
// every check (none, CRC32, CRC64, SHA256) are read as xz does.
//
// A compressed index, xz or gz, is also read under an overhead guard: once
// the compressed bytes read outrun the text produced by maxIndexOverhead,
// the read fails with errIndexOverhead and the index is unreadable (skipped,
// with an event). Past the dictionary, an xz reader holds one filter state
// per BCJ or delta filter of a block, reused by the next block (the patch
// to xi2/xz: upstream kept those of every block until the stream ended),
// so what it holds does not grow with the blocks; a block that decodes to
// nothing still costs time and a few bytes of garbage, which the guard
// stops, like empty gzip members, within the first MiB of such an index.
func decompress(r io.Reader, ext string) (io.Reader, error) {
	g := &overheadGuard{}
	g.in.g, g.in.r = g, r
	switch ext {
	case ".xz":
		rd, err := xz.NewReader(&g.in, maxXZDict)
		if err != nil {
			return nil, fmt.Errorf("apt: cannot read an xz index: %w", err)
		}
		g.text = rd
		return g, nil
	case ".gz":
		rd, err := gzip.NewReader(&g.in)
		if err != nil {
			return nil, fmt.Errorf("apt: cannot read a gzip index: %w", err)
		}
		g.text = rd
		return g, nil
	case "":
		return r, nil
	}
	return nil, fmt.Errorf("apt: cannot read an index compressed as %q", ext)
}

// maxIndexOverhead is how far the compressed bytes of an index may outrun
// its text. A real Packages, Sources or Contents index always expands
// several-fold (Debian's Packages.xz is a sixth of its text), so the guard
// never trips on a genuine archive; even a text stored uncompressed costs
// only a few bytes per 64 KiB. An index of blocks or members that decode to
// nothing fails within this many bytes: xz blocks of three delta filters
// around an empty LZMA2 cost about 7 bytes of garbage per byte read (7 MiB
// allocated, none of it held), once per load at most.
const maxIndexOverhead = 1 << 20

// maxTextRead is the most text one read of a compressed index asks the
// decoder for. The text is counted when a read returns, so what the decoder
// consumes during a read is not yet matched by its text; bounding a read
// keeps that lag to maxTextRead and the decoder's input buffer (8 KiB for
// xz, 4 KiB for gzip), well inside maxIndexOverhead even for a stored text.
const maxTextRead = 64 << 10

var errIndexOverhead = errors.New("apt: an index whose compressed bytes outrun its text")

// overheadGuard is the text of a compressed index read under
// maxIndexOverhead: in is what the decoder reads the compressed bytes
// through, and text the decoder.
type overheadGuard struct {
	text      io.Reader
	in        guardedInput
	read, out int64 // compressed bytes read, text bytes produced
	tripped   bool
}

// guardedInput is the compressed input of an index, which refuses to read
// further once the bytes read outrun the text by maxIndexOverhead.
type guardedInput struct {
	g *overheadGuard
	r io.Reader
}

func (in *guardedInput) Read(p []byte) (int, error) {
	g := in.g
	if g.read > g.out+maxIndexOverhead {
		g.tripped = true
		return 0, errIndexOverhead
	}
	n, err := in.r.Read(p)
	g.read += int64(n)
	return n, err
}

func (g *overheadGuard) Read(p []byte) (int, error) {
	if len(p) > maxTextRead {
		p = p[:maxTextRead]
	}
	n, err := g.text.Read(p)
	g.out += int64(n)
	// Whatever the decoder makes of its input's refusal, the index is
	// refused.
	if g.tripped {
		return n, errIndexOverhead
	}
	return n, err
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
