package pypi

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/store"
)

// zipEntry is one file of a test wheel.
type zipEntry struct {
	name, body string
}

// buildZip writes a deterministic zip of the entries, deflated, as
// test/e2e/fixture/wheels.go does.
func buildZip(t testing.TB, entries ...zipEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for _, e := range entries {
		fw, err := w.CreateHeader(&zip.FileHeader{Name: e.name, Method: zip.Deflate, Modified: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)})
		if err == nil {
			_, err = io.WriteString(fw, e.body)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// zopeMetadata is a METADATA as setuptools writes it for zope.interface,
// with a folded header and a description body.
const zopeMetadata = "Metadata-Version: 2.1\r\n" +
	"Name: zope.interface\r\n" +
	"Version: 7.0.1\r\n" +
	"Summary: Interfaces for Python\r\n" +
	"Home-page: https://github.com/zopefoundation/zope.interface\r\n" +
	"License: ZPL 2.1\r\n" +
	"Keywords: interface,components,plugins\r\n" +
	"Classifier: Development Status :: 5 - Production/Stable\r\n" +
	"Classifier: Programming Language :: Python :: 3\r\n" +
	"Requires-Python: >=3.8,\r\n" +
	"\t!=3.9.0\r\n" +
	"Description-Content-Type: text/x-rst\r\n" +
	"Requires-Dist: setuptools\r\n" +
	"Provides-Extra: test\r\n" +
	"\r\n" +
	"====================\r\n" +
	"``zope.interface``\r\n" +
	"====================\r\n" +
	"Name: not-a-header, this is the body\r\n"

// zopeWheel is a wheel of zope.interface 7.0.1 as its file name d says.
func zopeWheel(t testing.TB, metadata string) ([]byte, Dist) {
	t.Helper()
	d, err := ParseDistFilename("zope.interface-7.0.1-cp312-cp312-macosx_11_0_arm64.whl")
	if err != nil {
		t.Fatal(err)
	}
	return buildZip(t,
		zipEntry{"zope/interface/__init__.py", "# zope.interface\n"},
		zipEntry{"zope.interface-7.0.1.dist-info/METADATA", metadata},
		zipEntry{"zope.interface-7.0.1.dist-info/WHEEL", "Wheel-Version: 1.0\nRoot-Is-Purelib: false\n"},
		zipEntry{"zope.interface-7.0.1.dist-info/RECORD", ""},
	), d
}

func TestParseWheelMetadata(t *testing.T) {
	wheel, d := zopeWheel(t, zopeMetadata)
	m, err := ParseWheelMetadata(bytes.NewReader(wheel), int64(len(wheel)), d)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(zopeMetadata))
	if m.Name != "zope.interface" || m.Version != "7.0.1" || m.RequiresPython != ">=3.8, !=3.9.0" ||
		string(m.Metadata) != zopeMetadata || m.SHA256 != hex.EncodeToString(sum[:]) {
		t.Errorf("got %+v", m)
	}

	// From a file on disk, as the upload's Check reads the staged file.
	path := filepath.Join(t.TempDir(), d.Filename)
	if err := os.WriteFile(path, wheel, 0o600); err != nil {
		t.Fatal(err)
	}
	if m, err := ReadWheelMetadata(path, d); err != nil || m.Name != "zope.interface" {
		t.Errorf("ReadWheelMetadata: %+v, %v", m, err)
	}
	if _, err := ReadWheelMetadata(path+".missing", d); err == nil || errors.Is(err, ErrBadWheel) {
		t.Errorf("a missing file: %v; want the file's own error", err)
	}
}

// TestParseWheelMetadataNames checks that the .dist-info directory, the
// METADATA and the file name are compared normalised, as pip compares them:
// setuptools, flit, hatch and maturin spell the name each their way.
func TestParseWheelMetadataNames(t *testing.T) {
	for _, tc := range []struct{ file, dir, name, version string }{
		{"zope_interface-7.0.1-py3-none-any.whl", "zope_interface-7.0.1.dist-info", "zope.interface", "7.0.1"},
		{"Zope.Interface-7.0.1-py3-none-any.whl", "Zope.Interface-7.0.1.dist-info", "Zope-Interface", "7.0.1"},
		{"foo-1.0rc1-py3-none-any.whl", "foo-1.0rc1.dist-info", "foo", "1.0RC1"},
		{"foo-1!2.0+abc-1-py3-none-any.whl", "foo-1!2.0+abc.dist-info", "FOO", "1!2.0+ABC"},
	} {
		d, err := ParseDistFilename(tc.file)
		if err != nil {
			t.Fatal(err)
		}
		wheel := buildZip(t, zipEntry{tc.dir + "/METADATA", "Name: " + tc.name + "\nVersion: " + tc.version + "\n"})
		if _, err := ParseWheelMetadata(bytes.NewReader(wheel), int64(len(wheel)), d); err != nil {
			t.Errorf("%s: %v", tc.file, err)
		}
	}
}

func TestParseWheelMetadataRefusals(t *testing.T) {
	const meta = "Name: foo\nVersion: 1.0\n"
	for _, tc := range []struct {
		name    string
		entries []zipEntry
	}{
		{"no METADATA", []zipEntry{{"foo-1.0.dist-info/WHEEL", "x"}}},
		{"no .dist-info", []zipEntry{{"foo/__init__.py", ""}}},
		{"METADATA not at the top level", []zipEntry{{"lib/foo-1.0.dist-info/METADATA", meta}}},
		{"METADATA under a backslash path", []zipEntry{{"foo-1.0.dist-info\\METADATA", meta}}},
		{"two .dist-info directories", []zipEntry{{"foo-1.0.dist-info/METADATA", meta}, {"bar-1.0.dist-info/METADATA", "Name: bar\nVersion: 1.0\n"}}},
		{"a second .dist-info without METADATA", []zipEntry{{"foo-1.0.dist-info/METADATA", meta}, {"foo-2.0.dist-info/RECORD", ""}}},
		{"two METADATA entries", []zipEntry{{"foo-1.0.dist-info/METADATA", meta}, {"foo-1.0.dist-info/METADATA", meta}}},
		{"a directory of another project", []zipEntry{{"bar-1.0.dist-info/METADATA", "Name: foo\nVersion: 1.0\n"}}},
		{"a directory of another version", []zipEntry{{"foo-2.0.dist-info/METADATA", meta}}},
		{"a directory with no version", []zipEntry{{"foo.dist-info/METADATA", meta}}},
		{"another Name", []zipEntry{{"foo-1.0.dist-info/METADATA", "Name: bar\nVersion: 1.0\n"}}},
		{"another Version", []zipEntry{{"foo-1.0.dist-info/METADATA", "Name: foo\nVersion: 1.1\n"}}},
		{"no Name", []zipEntry{{"foo-1.0.dist-info/METADATA", "Version: 1.0\n"}}},
		{"no Version", []zipEntry{{"foo-1.0.dist-info/METADATA", "Name: foo\n"}}},
		{"Name only in the body", []zipEntry{{"foo-1.0.dist-info/METADATA", "Version: 1.0\n\nName: foo\n"}}},
		{"two Names", []zipEntry{{"foo-1.0.dist-info/METADATA", "Name: foo\nname: foo\nVersion: 1.0\n"}}},
		{"two Requires-Python", []zipEntry{{"foo-1.0.dist-info/METADATA", meta + "Requires-Python: >=3\nRequires-Python: >=3\n"}}},
		{"an invalid Version", []zipEntry{{"foo-1.0.dist-info/METADATA", "Name: foo\nVersion: one\n"}}},
		{"an invalid Name", []zipEntry{{"foo-1.0.dist-info/METADATA", "Name: foo!\nVersion: 1.0\n"}}},
		{"a line that is not a header", []zipEntry{{"foo-1.0.dist-info/METADATA", "Name: foo\nVersion: 1.0\nnot a header\n"}}},
		{"a first line folded", []zipEntry{{"foo-1.0.dist-info/METADATA", " Name: foo\nVersion: 1.0\n"}}},
		{"a control character in Requires-Python", []zipEntry{{"foo-1.0.dist-info/METADATA", meta + "Requires-Python: >=3\x1b[31m\n"}}},
		{"Requires-Python past its bound", []zipEntry{{"foo-1.0.dist-info/METADATA", meta + "Requires-Python: >" + strings.Repeat("=", MaxRequiresPython) + "\n"}}},
	} {
		wheel := buildZip(t, tc.entries...)
		d, _ := ParseDistFilename("foo-1.0-py3-none-any.whl")
		if _, err := ParseWheelMetadata(bytes.NewReader(wheel), int64(len(wheel)), d); !errors.Is(err, ErrBadWheel) {
			t.Errorf("%s: %v; want ErrBadWheel", tc.name, err)
		}
	}
	// Requires-Python at its bound is kept.
	at := ">" + strings.Repeat("=", MaxRequiresPython-1)
	wheel := buildZip(t, zipEntry{"foo-1.0.dist-info/METADATA", meta + "Requires-Python: " + at + "\n"})
	d, _ := ParseDistFilename("foo-1.0-py3-none-any.whl")
	if m, err := ParseWheelMetadata(bytes.NewReader(wheel), int64(len(wheel)), d); err != nil || m.RequiresPython != at {
		t.Errorf("Requires-Python of %d bytes: %v", len(at), err)
	}
	// Not a zip, and not a wheel.
	if _, err := ParseWheelMetadata(strings.NewReader("PK not really"), 13, d); !errors.Is(err, ErrBadWheel) {
		t.Errorf("not a zip: %v", err)
	}
	s, _ := ParseDistFilename("foo-1.0.tar.gz")
	wheel = buildZip(t, zipEntry{"foo-1.0.dist-info/METADATA", meta})
	if _, err := ParseWheelMetadata(bytes.NewReader(wheel), int64(len(wheel)), s); !errors.Is(err, ErrBadWheel) {
		t.Errorf("an sdist: %v", err)
	}
}

// TestParseWheelMetadataSizeBound proves MaxMetadata: a METADATA of exactly
// that many bytes is read, one byte more is refused.
func TestParseWheelMetadataSizeBound(t *testing.T) {
	d, _ := ParseDistFilename("foo-1.0-py3-none-any.whl")
	head := "Name: foo\nVersion: 1.0\n\n"
	for _, size := range []int{MaxMetadata, MaxMetadata + 1} {
		wheel := buildZip(t, zipEntry{"foo-1.0.dist-info/METADATA", head + strings.Repeat("d", size-len(head))})
		_, err := ParseWheelMetadata(bytes.NewReader(wheel), int64(len(wheel)), d)
		if size == MaxMetadata && err != nil {
			t.Errorf("a METADATA of %d bytes: %v", size, err)
		}
		if size > MaxMetadata && !errors.Is(err, ErrBadWheel) {
			t.Errorf("a METADATA of %d bytes: %v; want ErrBadWheel", size, err)
		}
	}
}

// TestMaxMetadataFitsTheRecord proves why MaxMetadata is not the 1 MiB of
// store.MaxRecordFormat but some three quarters of it, less 8 KiB: the
// record's format document of Plan Q ruling Q11, with the largest METADATA
// base64-encoded and the worst Requires-Python (every byte one that JSON
// escapes to six), still fits the record.
func TestMaxMetadataFitsTheRecord(t *testing.T) {
	doc, err := json.Marshal(map[string]string{
		"requires_python": strings.Repeat("<", MaxRequiresPython),
		"metadata":        base64.StdEncoding.EncodeToString(make([]byte, MaxMetadata)),
		"metadata_sha256": strings.Repeat("0", 64),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(doc) > store.MaxRecordFormat {
		t.Errorf("the format document takes %d bytes, past store.MaxRecordFormat (%d)", len(doc), store.MaxRecordFormat)
	}
}

// rawEntry writes one entry of pre-deflated bytes with the header it is
// given, lies included: what a hostile wheel can do.
func rawEntry(t testing.TB, w *zip.Writer, name string, declared uint64, inflated []byte) {
	t.Helper()
	var comp bytes.Buffer
	fw, _ := flate.NewWriter(&comp, flate.BestCompression)
	fw.Write(inflated)
	fw.Close()
	out, err := w.CreateRaw(&zip.FileHeader{
		Name: name, Method: zip.Deflate, CRC32: crc32.ChecksumIEEE(inflated),
		CompressedSize64: uint64(comp.Len()), UncompressedSize64: declared,
	})
	if err == nil {
		_, err = out.Write(comp.Bytes())
	}
	if err != nil {
		t.Fatal(err)
	}
}

// TestParseWheelMetadataZipBomb proves a METADATA that declares a size past
// MaxMetadata is refused, and one that declares less than it inflates to
// (a zip bomb: 64 MiB of zeros in 64 KB) is cut at the bound and refused.
func TestParseWheelMetadataZipBomb(t *testing.T) {
	d, _ := ParseDistFilename("foo-1.0-py3-none-any.whl")
	bomb := append([]byte("Name: foo\nVersion: 1.0\n\n"), make([]byte, 64<<20)...)
	for _, tc := range []struct {
		name     string
		declared uint64
		inflated []byte
	}{
		{"over-declared", 1 << 40, []byte("Name: foo\nVersion: 1.0\n")},
		{"honest bomb", uint64(len(bomb)), bomb},
		{"under-declared bomb", 100, bomb},
		{"declared at the bound", MaxMetadata, bomb},
	} {
		var buf bytes.Buffer
		w := zip.NewWriter(&buf)
		rawEntry(t, w, "foo-1.0.dist-info/METADATA", tc.declared, tc.inflated)
		w.Close()
		if _, err := ParseWheelMetadata(bytes.NewReader(buf.Bytes()), int64(buf.Len()), d); !errors.Is(err, ErrBadWheel) {
			t.Errorf("%s: %v; want ErrBadWheel", tc.name, err)
		}
	}
}

// TestParseWheelMetadataEntriesBound proves MaxWheelEntries: a wheel of that
// many entries is read, one more is refused.
func TestParseWheelMetadataEntriesBound(t *testing.T) {
	d, _ := ParseDistFilename("foo-1.0-py3-none-any.whl")
	for _, n := range []int{MaxWheelEntries, MaxWheelEntries + 1} {
		var buf bytes.Buffer
		w := zip.NewWriter(&buf)
		for i := 0; i < n-1; i++ {
			w.CreateHeader(&zip.FileHeader{Name: fmt.Sprintf("foo/m%d.py", i), Method: zip.Store})
		}
		fw, _ := w.Create("foo-1.0.dist-info/METADATA")
		io.WriteString(fw, "Name: foo\nVersion: 1.0\n")
		w.Close()
		_, err := ParseWheelMetadata(bytes.NewReader(buf.Bytes()), int64(buf.Len()), d)
		if n == MaxWheelEntries && err != nil {
			t.Errorf("%d entries: %v", n, err)
		}
		if n > MaxWheelEntries && !errors.Is(err, ErrBadWheel) {
			t.Errorf("%d entries: %v; want ErrBadWheel", n, err)
		}
	}
}

// TestParseWheelMetadataDirectoryBound proves maxCentralDirectory: a
// central directory of 36 MiB (fewer entries than MaxWheelEntries, with long
// names) is refused having read no more than the bound; archive/zip alone
// would have read and held all of it. The wheel is written to a file: it
// takes 72 MiB with its local headers.
func TestParseWheelMetadataDirectoryBound(t *testing.T) {
	d, _ := ParseDistFilename("foo-1.0-py3-none-any.whl")
	f, err := os.Create(filepath.Join(t.TempDir(), "foo-1.0-py3-none-any.whl"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	w := zip.NewWriter(f)
	long := strings.Repeat("n", 60000)
	for i := 0; i < 36<<20/60000+1; i++ {
		w.CreateHeader(&zip.FileHeader{Name: fmt.Sprintf("foo/%s%d", long, i), Method: zip.Store})
	}
	fw, _ := w.Create("foo-1.0.dist-info/METADATA")
	io.WriteString(fw, "Name: foo\nVersion: 1.0\n")
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	st, _ := f.Stat()
	r := &countingReaderAt{r: f}
	_, err = ParseWheelMetadata(r, st.Size(), d)
	if !errors.Is(err, ErrBadWheel) || !strings.Contains(err.Error(), "central directory") {
		t.Errorf("a 36 MiB central directory: %v; want its refusal", err)
	}
	if r.n > maxCentralDirectory+zipTail+directorySlack {
		t.Errorf("read %d bytes, past the bound", r.n)
	}
}

// TestParseMetadataHeaderLinesBound proves maxMetadataHeaderLines: that
// many header lines are read, one more is refused.
func TestParseMetadataHeaderLinesBound(t *testing.T) {
	for _, n := range []int{maxMetadataHeaderLines, maxMetadataHeaderLines + 1} {
		doc := "Name: foo\nVersion: 1.0\n" + strings.Repeat("Classifier: x\n", n-2) + "\nbody\n"
		_, err := parseMetadataHeaders([]byte(doc))
		if n == maxMetadataHeaderLines && err != nil {
			t.Errorf("%d lines: %v", n, err)
		}
		if n > maxMetadataHeaderLines && !errors.Is(err, ErrBadWheel) {
			t.Errorf("%d lines: %v; want ErrBadWheel", n, err)
		}
	}
}

// TestParseMetadataFoldedValueBound proves each kept header's own bound
// holds across folded lines: a folded Requires-Python of exactly
// MaxRequiresPython bytes is kept, one byte more is refused, and so are a
// folded Name past MaxFilename and a folded Version past MaxVersion.
func TestParseMetadataFoldedValueBound(t *testing.T) {
	const meta = "Name: foo\nVersion: 1.0\n"
	// "x", 126 folds of "x", then one of last: 1 + 2*126 + 1 + len(last).
	folded := "Requires-Python: x\n" + strings.Repeat(" x\n", 126)
	m, err := parseMetadataHeaders([]byte(meta + folded + " xx\n"))
	if err != nil || len(m.RequiresPython) != MaxRequiresPython {
		t.Errorf("a folded Requires-Python of %d bytes: %+v, %v", MaxRequiresPython, m, err)
	}
	for _, tc := range []struct {
		name, doc string
		bound     int
	}{
		{"Requires-Python", meta + folded + " xxx\n", MaxRequiresPython},
		{"Name", "Name: foo\n" + strings.Repeat("\tbar\n", MaxFilename/4) + "Version: 1.0\n", MaxFilename},
		{"Version", "Name: foo\nVersion: 1.0\n" + strings.Repeat(" 0\n", MaxVersion/2), MaxVersion},
	} {
		_, err := parseMetadataHeaders([]byte(tc.doc))
		want := fmt.Sprintf("%s header is longer than %d bytes", tc.name, tc.bound)
		if !errors.Is(err, ErrBadWheel) || !strings.Contains(err.Error(), want) {
			t.Errorf("a folded %s past its bound: %v; want ErrBadWheel saying %q", tc.name, err, want)
		}
	}
}

// A kept header folded over thousands of lines (some 760 KiB of METADATA,
// deflating to about a kilobyte in a wheel) was appended to line by line:
// 3.6 GiB allocated before the Name was refused. It is refused once the
// value passes its bound, having allocated little (Plan Q Task 5 review I1).
func TestParseMetadataFoldedValueMemory(t *testing.T) {
	fold := " " + strings.Repeat("a", 75) + "\n"
	for _, head := range []string{"Name: foo\n", "Version: 1.0\n", "Requires-Python: >=3\n"} {
		doc := []byte(head + strings.Repeat(fold, maxMetadataHeaderLines-10) + "\n")
		var err error
		alloc := allocated(func() { _, err = parseMetadataHeaders(doc) })
		if !errors.Is(err, ErrBadWheel) {
			t.Errorf("%q folded: %v; want ErrBadWheel", head, err)
		}
		if alloc > 1<<20 {
			t.Errorf("%q folded: %d KiB allocated reading the headers", head, alloc>>10)
		}
	}
	// The same through a wheel, where the METADATA deflates to little.
	d, _ := ParseDistFilename("foo-1.0-py3-none-any.whl")
	wheel := buildZip(t, zipEntry{"foo-1.0.dist-info/METADATA", "Name: foo\n" + strings.Repeat(fold, maxMetadataHeaderLines-10) + "Version: 1.0\n\n"})
	var err error
	alloc := allocated(func() { _, err = ParseWheelMetadata(bytes.NewReader(wheel), int64(len(wheel)), d) })
	if !errors.Is(err, ErrBadWheel) {
		t.Errorf("a wheel of %d bytes with a folded Name: %v; want ErrBadWheel", len(wheel), err)
	}
	if alloc > 16<<20 {
		t.Errorf("a wheel of %d bytes with a folded Name: %d MiB allocated", len(wheel), alloc>>20)
	}
}

// TestParseWheelMetadataReadError proves the file's own read error is not
// a refusal of the wheel.
func TestParseWheelMetadataReadError(t *testing.T) {
	d, _ := ParseDistFilename("foo-1.0-py3-none-any.whl")
	broken := errors.New("disk on fire")
	_, err := ParseWheelMetadata(failingReaderAt{broken}, 1000, d)
	if !errors.Is(err, broken) || errors.Is(err, ErrBadWheel) {
		t.Errorf("got %v; want the read error, not ErrBadWheel", err)
	}
}

type countingReaderAt struct {
	r io.ReaderAt
	n int
}

func (c *countingReaderAt) ReadAt(p []byte, off int64) (int, error) {
	n, err := c.r.ReadAt(p, off)
	c.n += n
	return n, err
}

type failingReaderAt struct{ err error }

func (f failingReaderAt) ReadAt([]byte, int64) (int, error) { return 0, f.err }

// craftedDirectory is a zip that is nothing but a central directory of
// minimal headers (1-byte names) of about dirSize bytes, whose end record
// declares declared entries, its real count cut to 16 bits by default, as
// a plain end record holds it (Plan Q review I3).
func craftedDirectory(dirSize int, declared func(n int) uint16) []byte {
	var z bytes.Buffer
	n := 0
	for z.Len() < dirSize-200 {
		h := make([]byte, dirHeaderLen)
		binary.LittleEndian.PutUint32(h[0:], dirHeaderSig)
		binary.LittleEndian.PutUint16(h[28:], 1)
		z.Write(h)
		z.WriteByte('a')
		n++
	}
	cd := z.Len()
	e := make([]byte, dirEndLen)
	binary.LittleEndian.PutUint32(e[0:], dirEndSig)
	binary.LittleEndian.PutUint16(e[8:], declared(n))
	binary.LittleEndian.PutUint16(e[10:], declared(n))
	binary.LittleEndian.PutUint32(e[12:], uint32(cd))
	z.Write(e)
	return z.Bytes()
}

// A central directory of 32 MiB of minimal headers is some 700,000 entries,
// which archive/zip would read and hold (180 MiB) whatever count the end
// record declares: it is refused from the end record and a count of its
// headers, having allocated a few kilobytes (Plan Q review I3, ruling Q32).
func TestParseWheelMetadataCraftedDirectoryMemory(t *testing.T) {
	d, _ := ParseDistFilename("foo-1.0-py3-none-any.whl")
	for name, declared := range map[string]func(int) uint16{
		"the count cut to 16 bits": func(n int) uint16 { return uint16(n) },
		"a count within the bound": func(int) uint16 { return 50000 },
	} {
		z := craftedDirectory(32<<20, declared)
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		_, err := ParseWheelMetadata(bytes.NewReader(z), int64(len(z)), d)
		runtime.ReadMemStats(&after)
		if !errors.Is(err, ErrBadWheel) {
			t.Errorf("%s: %v; want ErrBadWheel", name, err)
		}
		if alloc := after.TotalAlloc - before.TotalAlloc; alloc > 16<<20 {
			t.Errorf("%s: %d MiB allocated reading the directory", name, alloc>>20)
		}
	}
}

// A directory whose end record declares a size past maxCentralDirectory is
// refused before a header of it is read (a count past MaxWheelEntries needs
// a zip64 end record: TestCheckDirectoryZip64); so is one whose headers do not fill the size it declares, or whose
// count is not the declared one.
func TestCheckDirectoryRefusals(t *testing.T) {
	good := buildZip(t, zipEntry{"foo-1.0.dist-info/METADATA", "Name: foo\nVersion: 1.0\n"}, zipEntry{"foo/a.py", ""})
	if zd, err := checkDirectory(bytes.NewReader(good), int64(len(good))); err != nil || zd.entries != 2 {
		t.Fatalf("a wheel: %+v %v", zd, err)
	}
	endAt := bytes.LastIndex(good, []byte{0x50, 0x4b, 0x05, 0x06})
	edit := func(f func(end []byte)) []byte {
		z := append([]byte(nil), good...)
		f(z[endAt:])
		return z
	}
	for name, c := range map[string]struct {
		z    []byte
		want string
	}{
		"size": {edit(func(e []byte) { binary.LittleEndian.PutUint32(e[12:], maxCentralDirectory+1) }), "larger than"},
		"a short size": {edit(func(e []byte) {
			binary.LittleEndian.PutUint32(e[12:], binary.LittleEndian.Uint32(e[12:])-1)
			binary.LittleEndian.PutUint32(e[16:], binary.LittleEndian.Uint32(e[16:])+1)
		}), "malformed"},
		"a count":          {edit(func(e []byte) { binary.LittleEndian.PutUint16(e[10:], 1) }), "declares 1"},
		"past its end":     {edit(func(e []byte) { binary.LittleEndian.PutUint32(e[16:], uint32(endAt)) }), "does not end where"},
		"no end record":    {good[:endAt], "no end of central directory"},
		"zip64 no locator": {edit(func(e []byte) { binary.LittleEndian.PutUint16(e[10:], 0xffff) }), "no zip64 locator"},
		// archive/zip reads a directory size of 0xffff as a zip64 marker
		// (Plan Q ruling Q38).
		"size 0xffff, no locator": {edit(func(e []byte) { binary.LittleEndian.PutUint32(e[12:], 0xffff) }), "no zip64 locator"},
		// Data before the archive, or a gap before the end record: the
		// directory is not where archive/zip reads it (Plan Q re-review N1).
		"prepended data": {append(make([]byte, 100), good...), "does not end where"},
		"a gap":          {append(append(append([]byte(nil), good[:endAt]...), 0), good[endAt:]...), "does not end where"},
		// archive/zip takes the last signature, even one whose comment
		// runs past the end; so does checkDirectory, and refuses it.
		"a later signature": {append(append([]byte(nil), good...), 0x50, 0x4b, 0x05, 0x06, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1, 0), "runs past"},
	} {
		r := &countingReaderAt{r: bytes.NewReader(c.z)}
		_, err := checkDirectory(r, int64(len(c.z)))
		if !errors.Is(err, ErrBadWheel) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v; want %q", name, err, c.want)
		}
	}
}

// A zip64 wheel's counts are read from its zip64 end record, which must
// be where archive/zip reads it and agree with the end record (Plan Q
// ruling Q38).
func TestCheckDirectoryZip64(t *testing.T) {
	good := buildZip(t, zipEntry{"foo-1.0.dist-info/METADATA", "Name: foo\nVersion: 1.0\n"}, zipEntry{"foo/a.py", ""})
	d, _ := ParseDistFilename("foo-1.0-py3-none-any.whl")
	endAt := bytes.LastIndex(good, []byte{0x50, 0x4b, 0x05, 0x06})
	end := good[endAt:]
	entries := binary.LittleEndian.Uint16(end[10:])
	size := binary.LittleEndian.Uint32(end[12:])
	offset := binary.LittleEndian.Uint32(end[16:])
	build := func(f func(zip64 []byte, end []byte)) []byte {
		var z bytes.Buffer
		z.Write(good[:endAt])
		z64 := zip64End(int64(endAt), uint64(entries), uint64(size), uint64(offset), 0, 1)
		e := endRecord(0xffff, 0xffffffff, 0xffffffff)
		f(z64, e)
		z.Write(z64)
		z.Write(e)
		return z.Bytes()
	}
	z := build(func([]byte, []byte) {})
	if zd, err := checkDirectory(bytes.NewReader(z), int64(len(z))); err != nil || zd.entries != uint64(entries) {
		t.Fatalf("zip64: %+v %v", zd, err)
	}
	if _, err := ParseWheelMetadata(bytes.NewReader(z), int64(len(z)), d); err != nil {
		t.Fatalf("zip64 wheel: %v", err)
	}
	// Python's zipfile writes the 32-bit fields that fit, not markers.
	z = build(func(_ []byte, e []byte) { binary.LittleEndian.PutUint32(e[12:], size) })
	if _, err := checkDirectory(bytes.NewReader(z), int64(len(z))); err != nil {
		t.Fatalf("zip64 with a 32-bit size: %v", err)
	}
	for name, c := range map[string]struct {
		f    func(z64, e []byte)
		want string
	}{
		"past the bound": {func(z64, _ []byte) { binary.LittleEndian.PutUint64(z64[32:], MaxWheelEntries+1) }, "more than"},
		"disk 1":         {func(z64, _ []byte) { binary.LittleEndian.PutUint32(z64[dir64EndLen+4:], 1) }, "more than one disk"},
		"two disks":      {func(z64, _ []byte) { binary.LittleEndian.PutUint32(z64[dir64EndLen+16:], 2) }, "more than one disk"},
		"a record after": {func(z64, _ []byte) { binary.LittleEndian.PutUint64(z64[dir64EndLen+8:], uint64(endAt+1)) }, "not before its locator"},
		"no record":      {func(z64, _ []byte) { z64[0] = 0 }, "no zip64 end of central directory record"},
		"another count":  {func(_, e []byte) { binary.LittleEndian.PutUint16(e[10:], entries+1) }, "disagree"},
		"another size":   {func(_, e []byte) { binary.LittleEndian.PutUint32(e[12:], size+1) }, "disagree"},
		"another offset": {func(_, e []byte) { binary.LittleEndian.PutUint32(e[16:], offset+1) }, "disagree"},
		"the size quirk": {func(z64, e []byte) { binary.LittleEndian.PutUint32(e[12:], 0xffff) }, "disagree"},
		"a zip64 gap":    {func(z64, _ []byte) { binary.LittleEndian.PutUint64(z64[48:], uint64(offset)-1) }, "does not end where"},
		// An offset and a size whose sum wraps round to the end record.
		"a wrapped offset": {func(z64, _ []byte) {
			binary.LittleEndian.PutUint64(z64[40:], uint64(size)+uint64(offset)+1)
			binary.LittleEndian.PutUint64(z64[48:], ^uint64(0))
		}, "does not end where"},
	} {
		z := build(c.f)
		if _, err := checkDirectory(bytes.NewReader(z), int64(len(z))); !errors.Is(err, ErrBadWheel) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v; want %q", name, err, c.want)
		}
	}
}

// While regions are set, the reader under archive/zip refuses a read that
// is not within one of them (Plan Q ruling Q38).
func TestCheckedReaderAt(t *testing.T) {
	file := bytes.NewReader(make([]byte, 1000))
	for _, c := range []struct {
		off, n int64
		ok     bool
	}{
		{100, 50, true}, {100, 100, true}, {150, 10, true}, {90, 20, false}, {190, 20, false},
		{250, 10, false}, {300, 700, true}, {299, 2, false}, {0, 10, false}, {990, 10, true},
	} {
		cr := &checkedReaderAt{r: file, regions: mergeRegions([][2]int64{{300, 1000}, {100, 200}, {150, 180}})}
		_, err := cr.ReadAt(make([]byte, c.n), c.off)
		if (err == nil) != c.ok || cr.outside == c.ok {
			t.Errorf("[%d, %d): %v, outside %v; want allowed %v", c.off, c.off+c.n, err, cr.outside, c.ok)
		}
	}
	cr := &checkedReaderAt{r: file}
	if _, err := cr.ReadAt(make([]byte, 10), 0); err != nil {
		t.Errorf("no regions: %v", err)
	}
}

// At most maxWheelReads uploads read a wheel's METADATA at once; the next
// waits for one of them, or for its client to give up (Plan Q ruling Q32).
func TestWheelReadsAreBounded(t *testing.T) {
	var releases []func()
	for i := 0; i < maxWheelReads; i++ {
		release, err := acquireWheelRead(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		releases = append(releases, release)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := acquireWheelRead(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the fifth read: %v", err)
	}
	got := make(chan error, 1)
	go func() {
		release, err := acquireWheelRead(context.Background())
		if err == nil {
			release()
		}
		got <- err
	}()
	select {
	case err := <-got:
		t.Fatalf("the fifth read did not wait: %v", err)
	case <-time.After(20 * time.Millisecond):
	}
	releases[0]()
	if err := <-got; err != nil {
		t.Fatal(err)
	}
	for _, release := range releases[1:] {
		release()
	}
}

// sparseFile is a file of size bytes, zeros but for the parts written at
// their offsets: a large crafted wheel without the memory.
type sparseFile struct {
	size  int64
	parts map[int64][]byte
}

func (s sparseFile) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 || off >= s.size {
		return 0, io.EOF
	}
	n := len(p)
	if int64(n) > s.size-off {
		n = int(s.size - off)
	}
	clear(p[:n])
	for at, b := range s.parts {
		lo, hi := max(off, at), min(off+int64(n), at+int64(len(b)))
		if lo < hi {
			copy(p[lo-off:hi-off], b[lo-at:hi-at])
		}
	}
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

// directoryHeader is a central directory header with a name of nameLen
// bytes; a bad one declares a compressed size of 0xffffffff with no zip64
// extra, which archive/zip refuses to parse and checkDirectory counts.
func directoryHeader(nameLen int, bad bool) []byte {
	h := make([]byte, dirHeaderLen+nameLen)
	binary.LittleEndian.PutUint32(h, dirHeaderSig)
	if bad {
		binary.LittleEndian.PutUint32(h[20:], 0xffffffff)
	}
	binary.LittleEndian.PutUint16(h[28:], uint16(nameLen))
	for i := dirHeaderLen; i < len(h); i++ {
		h[i] = 'a'
	}
	return h
}

// endRecord is an end of central directory record.
func endRecord(entries uint16, size, offset uint32) []byte {
	e := make([]byte, dirEndLen)
	binary.LittleEndian.PutUint32(e, dirEndSig)
	binary.LittleEndian.PutUint16(e[8:], entries)
	binary.LittleEndian.PutUint16(e[10:], entries)
	binary.LittleEndian.PutUint32(e[12:], size)
	binary.LittleEndian.PutUint32(e[16:], offset)
	return e
}

// zip64End is a zip64 end record and its locator, the record at recAt.
func zip64End(recAt int64, entries, size, offset uint64, disk, disks uint32) []byte {
	b := make([]byte, dir64EndLen+dir64LocLen)
	binary.LittleEndian.PutUint32(b, dir64EndSig)
	binary.LittleEndian.PutUint64(b[32:], entries)
	binary.LittleEndian.PutUint64(b[40:], size)
	binary.LittleEndian.PutUint64(b[48:], offset)
	loc := b[dir64EndLen:]
	binary.LittleEndian.PutUint32(loc, dir64LocSig)
	binary.LittleEndian.PutUint32(loc[4:], disk)
	binary.LittleEndian.PutUint64(loc[8:], uint64(recAt))
	binary.LittleEndian.PutUint32(loc[16:], disks)
	return b
}

// allocated is what f allocates, in bytes.
func allocated(f func()) uint64 {
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	f()
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc
}

// Prepended data (Plan Q re-review N1 (a)): the end record declares a
// directory at offset 0 whose first header archive/zip cannot parse, so it
// reads the directory at the end record's offset less its size instead,
// where 131,200 small headers wait (a count equal to the declared one
// modulo 65,536). checkDirectory counted the other region; the reader now
// refuses a directory that does not end where its end record starts, and
// archive/zip reads nothing it did not check (Plan Q ruling Q38).
func TestParseWheelMetadataPrependedDirectory(t *testing.T) {
	d, _ := ParseDistFilename("foo-1.0-py3-none-any.whl")
	const size, k = 8 << 20, 128 // 128 headers of 64 KiB
	var z bytes.Buffer
	for i := 0; i < k; i++ {
		z.Write(directoryHeader(65536-dirHeaderLen, i == 0))
	}
	for i := 0; i < k+2*65536; i++ {
		z.Write(directoryHeader(1, false))
	}
	z.Write(make([]byte, 2*size-z.Len()))
	z.Write(endRecord(k, size, 0))
	var err error
	alloc := allocated(func() { _, err = ParseWheelMetadata(bytes.NewReader(z.Bytes()), int64(z.Len()), d) })
	if !errors.Is(err, ErrBadWheel) {
		t.Errorf("got %v; want ErrBadWheel", err)
	}
	if alloc > 16<<20 {
		t.Errorf("%d MiB allocated reading the directory", alloc>>20)
	}
}

// archive/zip reads a 32-bit directory size of 0xffff as a zip64 marker
// (Plan Q re-review N1 (b)) and preallocates its entries from the zip64
// end record's count, bounded only by the file's size: 80 MiB for a 300
// MiB upload. checkDirectory follows the same marker, and bounds that
// count (Plan Q ruling Q38).
func TestParseWheelMetadataZip64SizeQuirk(t *testing.T) {
	d, _ := ParseDistFilename("foo-1.0-py3-none-any.whl")
	const size = 300 << 20
	recAt := int64(size - dirEndLen - dir64LocLen - dir64EndLen)
	f := sparseFile{size: size, parts: map[int64][]byte{
		0:     directoryHeader(0xffff-dirHeaderLen, false),
		recAt: append(zip64End(recAt, size/31, 0xffff, 0, 0, 1), endRecord(1, 0xffff, 0)...),
	}}
	var err error
	alloc := allocated(func() { _, err = ParseWheelMetadata(f, size, d) })
	if !errors.Is(err, ErrBadWheel) {
		t.Errorf("got %v; want ErrBadWheel", err)
	}
	if alloc > 16<<20 {
		t.Errorf("%d MiB allocated reading the directory", alloc>>20)
	}
}

// archive/zip stops at the first header it cannot parse, and accepts the
// headers before it when their count equals the declared one modulo
// 65,536: here the METADATA's header alone, of 65,537 that checkDirectory
// counted. The wheel is refused unless archive/zip reads every header that
// was counted (Plan Q ruling Q38).
func TestParseWheelMetadataEveryCountedEntry(t *testing.T) {
	good := buildZip(t, zipEntry{"foo-1.0.dist-info/METADATA", "Name: foo\nVersion: 1.0\n"})
	d, _ := ParseDistFilename("foo-1.0-py3-none-any.whl")
	end := good[bytes.LastIndex(good, []byte{0x50, 0x4b, 0x05, 0x06}):]
	size := int64(binary.LittleEndian.Uint32(end[12:]))
	offset := int64(binary.LittleEndian.Uint32(end[16:]))
	var z bytes.Buffer
	z.Write(good[:offset+size])
	for i := 0; i < 65536; i++ {
		z.Write(directoryHeader(1, i == 0))
	}
	recAt := int64(z.Len())
	z.Write(zip64End(recAt, 65537, uint64(recAt-offset), uint64(offset), 0, 1))
	z.Write(endRecord(0xffff, 0xffffffff, 0xffffffff))
	_, err := ParseWheelMetadata(bytes.NewReader(z.Bytes()), int64(z.Len()), d)
	if !errors.Is(err, ErrBadWheel) || !strings.Contains(err.Error(), "65537") {
		t.Errorf("got %v; want ErrBadWheel naming the 65537 entries", err)
	}
}
