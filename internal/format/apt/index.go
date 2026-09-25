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

// decompress returns a reader of an index's text, by its compression.
func decompress(r io.Reader, ext string) (io.Reader, error) {
	switch ext {
	case ".xz":
		return xz.NewReader(bufio.NewReader(r))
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

// stanza collects the fields of one paragraph that name its files.
type stanza struct {
	field     string // the lowercase name of the field being read
	filename  string
	sha256    string
	directory string
	checksums []string // the continuation lines of Checksums-Sha256
}

// line takes one line of a paragraph, which is not blank.
func (s *stanza) line(b []byte, kind indexKind) {
	if b[0] == ' ' || b[0] == '\t' {
		if s.field == "checksums-sha256" && kind == sourcesIndex {
			s.checksums = append(s.checksums, string(b))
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
		for _, c := range s.checksums {
			f := strings.Fields(c)
			if len(f) != 3 {
				continue
			}
			sum, ok := parseSHA256(f[0])
			if !ok || strings.Contains(f[2], "/") {
				continue
			}
			if p, ok := cleanIndexPath(path.Join(s.directory, f[2])); ok {
				if more = add(p, sum); !more {
					break
				}
			}
		}
	}
	*s = stanza{checksums: s.checksums[:0]}
	return more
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
