package pypi

import (
	"archive/zip"
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/zone33hq/kissmirror/internal/store"
)

// The bounds of reading a wheel's METADATA (Plan Q ruling Q10). The wheel is
// a client's upload, as hostile as upstream data: each of these is a bound
// on what one upload can make the server read or hold.
const (
	// MaxWheelEntries is the most entries a wheel's central directory may
	// list: big binary wheels, such as torch's, bundle tens of thousands of
	// files (Plan Q ruling Q18).
	MaxWheelEntries = 100000
	// MaxMetadata is the largest METADATA file, in bytes. The record carries
	// it base64-encoded in its format document (Plan Q ruling Q11), which
	// store.MaxRecordFormat bounds: this is the most whose base64 leaves 8
	// KiB of that bound for the document's other fields.
	MaxMetadata = (store.MaxRecordFormat - 8<<10) / 4 * 3
	// MaxRequiresPython is the longest Requires-Python value, in bytes. The
	// value is shown on every page of the project, from the record's summary
	// in the index row, which is at most store.MaxRecordSummary bytes (Plan
	// Q ruling Q20): real values are a few dozen bytes
	// (">=3.8, !=3.9.0, <4").
	MaxRequiresPython = 256
)

// maxCentralDirectory bounds the size a wheel's central directory may
// declare: 32 MiB (Plan Q ruling Q18) is 335 bytes an entry at
// MaxWheelEntries; real wheels take about 100. Go's zip reader reads
// directory headers from the directory's offset until one does not parse,
// whatever the count and the size the archive declares, and holds every
// one: 32 MiB of 47-byte headers are 700,000 entries and some 180 MiB.
// So the directory is checked before it is given to archive/zip (Plan Q
// rulings Q32, Q38): its end record read first, as archive/zip reads it,
// its declared entries and size bounded, its headers counted as they
// stream by, and archive/zip allowed to read only the regions that were
// checked (zipDirectory.regions).
const maxCentralDirectory = 32 << 20

// zipTail is where archive/zip looks for the end record: the last 1 KiB of
// the file, then its last 65 KiB (Go 1.26 readDirectoryEnd). checkDirectory
// looks in the same bytes.
const zipTail = 65 << 10

// directorySlack is what archive/zip may read past the declared directory:
// its buffered reader reads ahead, and reads the header after the last one
// to find that it is not one.
const directorySlack = 64 << 10

// maxWheelReads is how many uploads may read a wheel's METADATA at once
// (Plan Q ruling Q32): archive/zip holds the directory of each, up to some
// 60 MiB at the bounds, so the fifth upload waits for one of them, as long
// as its client does.
const maxWheelReads = 4

// wheelReads holds a token for each METADATA read in progress.
var wheelReads = make(chan struct{}, maxWheelReads)

// acquireWheelRead waits for one of the maxWheelReads, or for ctx to be
// done. On success it returns the function that gives the read back.
func acquireWheelRead(ctx context.Context) (func(), error) {
	select {
	case wheelReads <- struct{}{}:
		return func() { <-wheelReads }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// maxMetadataHeaderLines bounds the header lines of a METADATA file. A
// real one has a few hundred at most (classifiers, Requires-Dist, and the
// folded Description of the old metadata versions).
const maxMetadataHeaderLines = 10000

// ErrBadWheel is what every refusal of a wheel's content wraps. An error
// that is not ErrBadWheel is the file's own (it could not be opened or
// read).
var ErrBadWheel = errors.New("pypi: the wheel is refused")

// WheelMetadata is what a wheel's METADATA says, and the file itself, which
// is served as the wheel's PEP 658 core metadata (Plan Q rulings Q10, Q11).
type WheelMetadata struct {
	Name           string // the Name header as written
	Version        string // the Version header, PEP 440 canonical
	RequiresPython string // the Requires-Python header; "" when it has none
	Metadata       []byte // the METADATA file's bytes
	SHA256         string // the hex sha256 of Metadata
}

// ReadWheelMetadata reads the METADATA of the wheel stored at path, which
// the file name d describes. See ParseWheelMetadata.
func ReadWheelMetadata(path string, d Dist) (*WheelMetadata, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	return ParseWheelMetadata(f, st.Size(), d)
}

// ParseWheelMetadata reads the METADATA of a wheel of size bytes, which
// the file name d describes, and checks it against d (hosted spec §8.2,
// Plan Q ruling Q10):
//
//   - the wheel is a zip of at most MaxWheelEntries entries, whose central
//     directory takes at most 32 MiB, checked from its end record before
//     archive/zip reads it (checkDirectory); archive/zip may read only what
//     was checked, and must read every entry that was counted;
//   - it has exactly one .dist-info directory at its top level, named for
//     d's project and version (compared normalised, as pip does), holding
//     exactly one METADATA;
//   - the METADATA is at most MaxMetadata bytes, declared and inflated (a
//     zip bomb, or an entry that declares less than it inflates to, is cut
//     at the bound and refused);
//   - its headers (RFC 822, folded lines unfolded, at most 10,000 lines)
//     give one Name (at most MaxFilename bytes) and one Version (at most
//     MaxVersion bytes), which match d's project and version,
//     and at most one Requires-Python, of printable ASCII within
//     MaxRequiresPython bytes.
//
// Its refusals wrap ErrBadWheel.
func ParseWheelMetadata(r io.ReaderAt, size int64, d Dist) (*WheelMetadata, error) {
	if d.Kind != KindWheel {
		return nil, fmt.Errorf("%w: %q is not a wheel", ErrBadWheel, d.Filename)
	}
	zd, err := checkDirectory(r, size)
	if err != nil {
		return nil, err
	}
	cr := &checkedReaderAt{r: r, regions: zd.regions}
	zr, err := zip.NewReader(cr, size)
	switch {
	case cr.outside:
		return nil, fmt.Errorf("%w: its central directory is not where its end record says", ErrBadWheel)
	case cr.err != nil:
		return nil, fmt.Errorf("pypi: reading the wheel: %w", cr.err)
	case err != nil:
		return nil, fmt.Errorf("%w: it is not a zip archive: %v", ErrBadWheel, err)
	case uint64(len(zr.File)) != zd.entries:
		// archive/zip stops at the first header it cannot parse, and keeps
		// those before it when their count equals the declared one modulo
		// 65,536: it must read every header that was counted.
		return nil, fmt.Errorf("%w: its central directory has %d entries, of which archive/zip reads %d", ErrBadWheel, zd.entries, len(zr.File))
	}
	cr.regions = nil // the entries' data is anywhere before the directory

	dir, meta, err := findMetadata(zr.File)
	if err != nil {
		return nil, err
	}
	name, version, _ := strings.Cut(strings.TrimSuffix(dir, ".dist-info"), "-")
	if v, err := NormalizeVersion(version); err != nil || Normalize(name) != d.Project || v != d.Version {
		return nil, fmt.Errorf("%w: its %.80q directory is not the one of %s %s", ErrBadWheel, dir, d.Project, d.Version)
	}

	if meta.UncompressedSize64 > MaxMetadata {
		return nil, fmt.Errorf("%w: its METADATA is larger than %d bytes", ErrBadWheel, MaxMetadata)
	}
	rc, err := meta.Open()
	if err != nil {
		return nil, fmt.Errorf("%w: its METADATA cannot be read: %v", ErrBadWheel, err)
	}
	defer rc.Close()
	data, err := io.ReadAll(io.LimitReader(rc, MaxMetadata+1))
	switch {
	case cr.err != nil:
		return nil, fmt.Errorf("pypi: reading the wheel: %w", cr.err)
	case err != nil:
		return nil, fmt.Errorf("%w: its METADATA cannot be read: %v", ErrBadWheel, err)
	case len(data) > MaxMetadata:
		return nil, fmt.Errorf("%w: its METADATA is larger than %d bytes", ErrBadWheel, MaxMetadata)
	}

	m, err := parseMetadataHeaders(data)
	if err != nil {
		return nil, err
	}
	if Normalize(m.Name) != d.Project {
		return nil, fmt.Errorf("%w: its METADATA names %.80q, not %s", ErrBadWheel, m.Name, d.Project)
	}
	if m.Version != d.Version {
		return nil, fmt.Errorf("%w: its METADATA gives version %s, not %s", ErrBadWheel, m.Version, d.Version)
	}
	sum := sha256.Sum256(data)
	m.Metadata, m.SHA256 = data, hex.EncodeToString(sum[:])
	return m, nil
}

// The signatures and sizes of the zip records checkDirectory reads (the
// APPNOTE's 4.3.12, 4.3.14 to 4.3.16).
const (
	dirHeaderSig  = 0x02014b50
	dirHeaderLen  = 46
	dirEndSig     = 0x06054b50
	dirEndLen     = 22
	dir64LocSig   = 0x07064b50
	dir64LocLen   = 20
	dir64EndSig   = 0x06064b50
	dir64EndLen   = 56
	maxZipComment = 0xffff
)

// zipDirectory is a wheel's central directory as checkDirectory found it.
type zipDirectory struct {
	entries uint64 // the headers it holds, as many as its end record declares
	// regions are the parts of the file archive/zip may read to find and
	// read the directory, each [start, end), sorted and apart: the tail it
	// searches for the end record, the zip64 locator and end record, and
	// the directory itself with directorySlack.
	regions [][2]int64
}

// checkDirectory reads a wheel's central directory as its end record
// declares it, before archive/zip does and as archive/zip will (Plan Q
// rulings Q32, Q38; Go 1.26 readDirectoryEnd):
//
//   - the end record is the last signature in the file's last zipTail
//     bytes, and its comment must end within the file;
//   - its zip64 end record is read when archive/zip reads it: an entry
//     count of 0xffff, a directory size of 0xffff (archive/zip's own test,
//     not 0xffffffff) or an offset of 0xffffffff. It must then have a zip64
//     locator naming one disk (archive/zip ignores another and reads the
//     32-bit fields), the zip64 end record before it, and 32-bit fields
//     that are the zip64 ones or their markers;
//   - the declared entries are at most MaxWheelEntries and the declared
//     size at most maxCentralDirectory;
//   - the directory ends where the (zip64) end record starts: no data
//     before the archive and no gap, so that archive/zip's base offset is 0
//     and it reads the directory at the declared offset, not elsewhere;
//   - its headers, counted as they stream through a small buffer, fill the
//     declared size exactly and number what was declared.
//
// It holds nothing per entry.
func checkDirectory(r io.ReaderAt, size int64) (*zipDirectory, error) {
	notZip := func(why string) (*zipDirectory, error) {
		return nil, fmt.Errorf("%w: it is not a zip archive: %s", ErrBadWheel, why)
	}
	readAt := func(b []byte, off int64) error {
		if off < 0 || off+int64(len(b)) > size {
			return io.ErrUnexpectedEOF
		}
		n, err := r.ReadAt(b, off)
		if n == len(b) {
			return nil
		}
		if err == nil || err == io.EOF {
			err = io.ErrUnexpectedEOF
		}
		return err
	}
	tail := min(int64(zipTail), size)
	buf := make([]byte, tail)
	if err := readAt(buf, size-tail); err != nil {
		return nil, fmt.Errorf("pypi: reading the wheel: %w", err)
	}
	regions := [][2]int64{{size - tail, size}}
	at := -1
	for i := len(buf) - dirEndLen; i >= 0; i-- {
		if binary.LittleEndian.Uint32(buf[i:]) == dirEndSig {
			at = i
			break
		}
	}
	switch {
	case at < 0:
		return notZip("no end of central directory record")
	case at+dirEndLen+int(binary.LittleEndian.Uint16(buf[at+20:])) > len(buf):
		// archive/zip takes the last signature, and refuses it then.
		return notZip("its end record's comment runs past its end")
	}
	end := buf[at:]
	endAt := size - tail + int64(at)
	entries16 := binary.LittleEndian.Uint16(end[10:])
	size32 := binary.LittleEndian.Uint32(end[12:])
	offset32 := binary.LittleEndian.Uint32(end[16:])
	entries, dirSize, dirOffset := uint64(entries16), uint64(size32), uint64(offset32)
	if entries16 == 0xffff || size32 == 0xffff || offset32 == 0xffffffff {
		// A zip64 archive to archive/zip: the counts are in the zip64 end
		// record, which its locator, just before the end record, points to.
		locAt := endAt - dir64LocLen
		loc := make([]byte, dir64LocLen)
		if locAt < 0 || readAt(loc, locAt) != nil || binary.LittleEndian.Uint32(loc) != dir64LocSig {
			return notZip("its end record marks it zip64, and it has no zip64 locator")
		}
		if binary.LittleEndian.Uint32(loc[4:]) != 0 || binary.LittleEndian.Uint32(loc[16:]) != 1 {
			return notZip("its zip64 locator names more than one disk")
		}
		recAt := binary.LittleEndian.Uint64(loc[8:])
		if locAt < dir64EndLen || recAt > uint64(locAt-dir64EndLen) {
			return notZip("its zip64 end record is not before its locator")
		}
		rec := make([]byte, dir64EndLen)
		if err := readAt(rec, int64(recAt)); err != nil || binary.LittleEndian.Uint32(rec) != dir64EndSig {
			return notZip("no zip64 end of central directory record")
		}
		entries = binary.LittleEndian.Uint64(rec[32:])
		dirSize = binary.LittleEndian.Uint64(rec[40:])
		dirOffset = binary.LittleEndian.Uint64(rec[48:])
		if entries16 != 0xffff && uint64(entries16) != entries ||
			size32 != 0xffffffff && uint64(size32) != dirSize ||
			offset32 != 0xffffffff && uint64(offset32) != dirOffset {
			return notZip("its end record and its zip64 end record disagree")
		}
		regions = append(regions, [2]int64{locAt, locAt + dir64LocLen}, [2]int64{int64(recAt), int64(recAt) + dir64EndLen})
		endAt = int64(recAt)
	}
	switch {
	case entries > MaxWheelEntries:
		return nil, fmt.Errorf("%w: it has more than %d entries", ErrBadWheel, MaxWheelEntries)
	case dirSize > maxCentralDirectory:
		return nil, fmt.Errorf("%w: its central directory is larger than %d bytes", ErrBadWheel, maxCentralDirectory)
	case dirOffset > uint64(endAt) || dirOffset+dirSize != uint64(endAt):
		return notZip("its central directory does not end where its end record starts")
	}
	// The headers stream through a buffer: each is counted and skipped.
	br := bufio.NewReaderSize(io.NewSectionReader(r, int64(dirOffset), int64(dirSize)), 64<<10)
	hdr := make([]byte, dirHeaderLen)
	var n uint64
	for left := int64(dirSize); left > 0; {
		if _, err := io.ReadFull(br, hdr); err != nil || binary.LittleEndian.Uint32(hdr) != dirHeaderSig {
			return notZip("its central directory is malformed")
		}
		if n++; n > MaxWheelEntries {
			return nil, fmt.Errorf("%w: it has more than %d entries", ErrBadWheel, MaxWheelEntries)
		}
		rest := int64(binary.LittleEndian.Uint16(hdr[28:])) + int64(binary.LittleEndian.Uint16(hdr[30:])) + int64(binary.LittleEndian.Uint16(hdr[32:]))
		if left -= dirHeaderLen + rest; left < 0 {
			return notZip("its central directory is malformed")
		}
		if _, err := br.Discard(int(rest)); err != nil {
			return notZip("its central directory is malformed")
		}
	}
	if n != entries {
		return notZip(fmt.Sprintf("its central directory holds %d entries and declares %d", n, entries))
	}
	regions = append(regions, [2]int64{int64(dirOffset), min(int64(dirOffset+dirSize)+directorySlack, size)})
	return &zipDirectory{entries: entries, regions: mergeRegions(regions)}, nil
}

// mergeRegions sorts the regions and joins those that overlap or touch.
func mergeRegions(regions [][2]int64) [][2]int64 {
	slices.SortFunc(regions, func(a, b [2]int64) int { return cmp.Compare(a[0], b[0]) })
	merged := regions[:1]
	for _, g := range regions[1:] {
		if last := &merged[len(merged)-1]; g[0] <= last[1] {
			last[1] = max(last[1], g[1])
		} else {
			merged = append(merged, g)
		}
	}
	return merged
}

// findMetadata finds the wheel's one top-level .dist-info directory and the
// METADATA in it. pip refuses a wheel with several .dist-info directories,
// and so does this: which one describes the wheel would be a guess.
func findMetadata(files []*zip.File) (dir string, meta *zip.File, err error) {
	for _, f := range files {
		top, rest, ok := strings.Cut(f.Name, "/")
		if !ok || !strings.HasSuffix(top, ".dist-info") {
			continue
		}
		if dir != "" && top != dir {
			return "", nil, fmt.Errorf("%w: it has more than one .dist-info directory", ErrBadWheel)
		}
		dir = top
		if rest == "METADATA" {
			if meta != nil {
				return "", nil, fmt.Errorf("%w: it has two METADATA entries", ErrBadWheel)
			}
			meta = f
		}
	}
	if meta == nil {
		return "", nil, fmt.Errorf("%w: it has no .dist-info/METADATA at its top level", ErrBadWheel)
	}
	return dir, meta, nil
}

// parseMetadataHeaders reads the headers of a METADATA file (the core
// metadata specification: RFC 822 headers, then a blank line and the
// description as its body): Name, Version and Requires-Python. The body is
// not read. A folded line (one starting with a space or a tab) continues the
// header above it, and is unfolded with a single space. A kept value is
// refused as soon as it passes its own bound (Name: MaxFilename, Version:
// MaxVersion, Requires-Python: MaxRequiresPython), before a folded line is
// appended to it: appended line by line, a header folded over the 10,000
// lines would reallocate its value on each, gigabytes for a METADATA of
// under a megabyte (Plan Q Task 5 review I1).
func parseMetadataHeaders(b []byte) (*WheelMetadata, error) {
	var name, version, requires *string
	var cur *string   // the value a folded line continues; nil for a header not kept
	var curKey string // the name of cur's header
	var curBound int  // the longest value cur's header may keep, in bytes
	var m WheelMetadata
	tooLong := func() error {
		return fmt.Errorf("%w: its METADATA's %s header is longer than %d bytes", ErrBadWheel, curKey, curBound)
	}
	for n := 0; len(b) > 0; n++ {
		var line []byte
		line, b, _ = bytes.Cut(b, []byte("\n"))
		line = bytes.TrimSuffix(line, []byte("\r"))
		if len(line) == 0 {
			break
		}
		if n == maxMetadataHeaderLines {
			return nil, fmt.Errorf("%w: its METADATA has more than %d header lines", ErrBadWheel, maxMetadataHeaderLines)
		}
		if line[0] == ' ' || line[0] == '\t' {
			if n == 0 {
				return nil, fmt.Errorf("%w: its METADATA starts with a folded line", ErrBadWheel)
			}
			if cur != nil {
				more := bytes.TrimSpace(line)
				if len(*cur)+1+len(more) > curBound {
					return nil, tooLong()
				}
				*cur += " " + string(more)
			}
			continue
		}
		key, value, ok := bytes.Cut(line, []byte(":"))
		if !ok || !isHeaderName(key) {
			return nil, fmt.Errorf("%w: line %d of its METADATA is not a header", ErrBadWheel, n+1)
		}
		var slot **string
		switch k := string(key); {
		case strings.EqualFold(k, "Name"):
			slot, cur, curKey, curBound = &name, &m.Name, "Name", MaxFilename
		case strings.EqualFold(k, "Version"):
			slot, cur, curKey, curBound = &version, &m.Version, "Version", MaxVersion
		case strings.EqualFold(k, "Requires-Python"):
			slot, cur, curKey, curBound = &requires, &m.RequiresPython, "Requires-Python", MaxRequiresPython
		default:
			cur = nil
			continue
		}
		if *slot != nil {
			return nil, fmt.Errorf("%w: its METADATA has two %s headers", ErrBadWheel, key)
		}
		if value = bytes.TrimSpace(value); len(value) > curBound {
			return nil, tooLong()
		}
		*slot, *cur = cur, string(value)
	}
	if name == nil || version == nil {
		return nil, fmt.Errorf("%w: its METADATA has no Name or no Version", ErrBadWheel)
	}
	m.Name, m.Version, m.RequiresPython = strings.TrimSpace(m.Name), strings.TrimSpace(m.Version), strings.TrimSpace(m.RequiresPython)
	if !isDistName(m.Name, true) {
		return nil, fmt.Errorf("%w: its METADATA's Name %.80q is not a project name", ErrBadWheel, m.Name)
	}
	v, err := NormalizeVersion(m.Version)
	if err != nil {
		return nil, fmt.Errorf("%w: its METADATA's Version: %v", ErrBadWheel, err)
	}
	m.Version = v
	if len(m.RequiresPython) > MaxRequiresPython || !isPrintableASCII(m.RequiresPython) {
		return nil, fmt.Errorf("%w: its METADATA's Requires-Python is not printable ASCII within %d bytes", ErrBadWheel, MaxRequiresPython)
	}
	return &m, nil
}

// isHeaderName reports whether b is an RFC 822 field name: printable ASCII
// but the colon and the space.
func isHeaderName(b []byte) bool {
	if len(b) == 0 {
		return false
	}
	for _, c := range b {
		if c < '!' || c > '~' || c == ':' {
			return false
		}
	}
	return true
}

// isPrintableASCII reports whether s is ASCII from the space to the tilde.
func isPrintableASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < ' ' || s[i] > '~' {
			return false
		}
	}
	return true
}

// checkedReaderAt is the wheel file under archive/zip. While regions is not
// nil, it refuses a read that is not within one of them: zip.NewReader then
// reads only what checkDirectory checked (Plan Q ruling Q38). It also keeps
// the file's own read error, so that it can be told from a malformed
// archive.
type checkedReaderAt struct {
	r       io.ReaderAt
	regions [][2]int64 // sorted and apart; nil: no check
	outside bool       // a read was refused
	err     error      // the file's own error, io.EOF excepted
}

func (c *checkedReaderAt) ReadAt(p []byte, off int64) (int, error) {
	if c.regions != nil {
		end := off + int64(len(p))
		i, _ := slices.BinarySearchFunc(c.regions, off, func(g [2]int64, off int64) int {
			if g[1] <= off {
				return -1
			}
			return 1
		})
		if i == len(c.regions) || off < c.regions[i][0] || end > c.regions[i][1] {
			c.outside = true
			return 0, errors.New("pypi: archive/zip read outside the wheel's checked central directory")
		}
	}
	n, err := c.r.ReadAt(p, off)
	if err != nil && err != io.EOF && c.err == nil {
		c.err = err
	}
	return n, err
}
