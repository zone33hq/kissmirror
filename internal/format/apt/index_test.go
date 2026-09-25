package apt

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"runtime"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/jonhicks/kissmirror/internal/store"
	"github.com/ulikunitz/xz"
)

// parsed runs parseIndex over a text and returns what it listed, hashes in
// hex.
func parsed(t *testing.T, text, ext string, kind indexKind) map[string]string {
	t.Helper()
	rd, err := decompress(strings.NewReader(compress(text, ext)), ext)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	err = parseIndex(rd, kind, func(p string, s [32]byte) bool { out[p] = hex.EncodeToString(s[:]); return true })
	if err != nil {
		t.Fatal(err)
	}
	return out
}

const packagesText = `Package: km-hello
Version: 1.0
Architecture: amd64
Description: the hello package
 Filename: pool/main/not/a/field.deb
 .
 SHA256: 0000000000000000000000000000000000000000000000000000000000000000
Filename: pool/main/k/km-hello/km-hello_1.0_amd64.deb
Size: 18
SHA256: AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA

Package: km-data
filename: ./pool/main/k/km-data/km-data_1.0_all.deb
sha256: bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb

Package: no-hash
Filename: pool/main/n/no-hash/no-hash_1_all.deb

Package: bad-path
Filename: pool/../../etc/passwd.deb
SHA256: cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc

Package: docker
Filename: dists/noble/pool/stable/amd64/containerd.io_1.7_amd64.deb
SHA256: dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd`

func TestParsePackagesIndex(t *testing.T) {
	want := map[string]string{
		"pool/main/k/km-hello/km-hello_1.0_amd64.deb":               hexA,
		"pool/main/k/km-data/km-data_1.0_all.deb":                   hexB,
		"dists/noble/pool/stable/amd64/containerd.io_1.7_amd64.deb": strings.Repeat("d", 64),
	}
	for _, ext := range []string{"", ".gz", ".xz"} {
		got := parsed(t, packagesText, ext, packagesIndex)
		if len(got) != len(want) {
			t.Fatalf("%q: %v", ext, got)
		}
		for p, h := range want {
			if got[p] != h {
				t.Errorf("%q: %s = %s, want %s", ext, p, got[p], h)
			}
		}
	}
	// CRLF line ends read the same.
	if got := parsed(t, strings.ReplaceAll(packagesText, "\n", "\r\n"), "", packagesIndex); len(got) != len(want) {
		t.Errorf("CRLF: %v", got)
	}
}

const sourcesText = `Package: km-hello
Binary: km-hello
Directory: pool/main/k/km-hello
Files:
 0123456789abcdef0123456789abcdef 10 km-hello_1.0.dsc
Checksums-Sha256:
 aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa 10 km-hello_1.0.dsc
 bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb 20 km-hello_1.0.orig.tar.xz
 cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc 30 ../escape.tar.xz
 short 1 km-hello_1.0.diff.gz
Checksums-Sha1:
 0123456789abcdef0123456789abcdef01234567 10 km-hello_1.0.dsc

Package: flat
Directory: .
Checksums-Sha256:
 dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd 5 flat_1.dsc
`

func TestParseSourcesIndex(t *testing.T) {
	want := map[string]string{
		"pool/main/k/km-hello/km-hello_1.0.dsc":         hexA,
		"pool/main/k/km-hello/km-hello_1.0.orig.tar.xz": hexB,
		"flat_1.dsc": strings.Repeat("d", 64),
	}
	for _, ext := range []string{"", ".gz", ".xz"} {
		got := parsed(t, sourcesText, ext, sourcesIndex)
		if len(got) != len(want) {
			t.Fatalf("%q: %v", ext, got)
		}
		for p, h := range want {
			if got[p] != h {
				t.Errorf("%q: %s = %s, want %s", ext, p, got[p], h)
			}
		}
	}
}

func TestParseIndexSkipsLongLines(t *testing.T) {
	text := "Package: long\nDepends: " + strings.Repeat("x, ", maxLine) + "\nFilename: pool/l/long_1_all.deb\nSHA256: " + hexA + "\n"
	got := parsed(t, text, "", packagesIndex)
	if got["pool/l/long_1_all.deb"] != hexA {
		t.Errorf("%v", got)
	}
}

func TestDecompressRefusesWhatItCannotRead(t *testing.T) {
	for _, ext := range []string{".bz2", ".zst", ".lzma"} {
		if _, err := decompress(strings.NewReader("x"), ext); err == nil {
			t.Errorf("%s: no error", ext)
		}
	}
	if _, err := decompress(strings.NewReader("not xz"), ".xz"); err == nil {
		t.Error("bad xz: no error")
	}
	rd, err := decompress(strings.NewReader("not gzip at all"), ".gz")
	if err == nil {
		err = parseIndex(rd, packagesIndex, func(string, [32]byte) bool { return true })
	}
	if err == nil {
		t.Error("bad gzip: no error")
	}
}

func TestSplitCompression(t *testing.T) {
	for in, want := range map[string][2]string{
		"main/binary-amd64/Packages.xz":  {"main/binary-amd64/Packages", ".xz"},
		"main/source/Sources.gz":         {"main/source/Sources", ".gz"},
		"main/binary-amd64/Packages":     {"main/binary-amd64/Packages", ""},
		"main/binary-amd64/Packages.zst": {"main/binary-amd64/Packages", ".zst"},
	} {
		if b, e := splitCompression(in); b != want[0] || e != want[1] {
			t.Errorf("%s: %q %q", in, b, e)
		}
	}
}

// allocated returns the bytes the process allocates while fn runs: garbage
// included, so a buffer that grows and is dropped counts too.
func allocated(fn func()) uint64 {
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	fn()
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc
}

// repeated reads a line n times without holding more than it.
type repeated struct {
	line string
	n    int
	off  int
}

// rest is how many bytes are left to read.
func (r *repeated) rest() int { return r.n*len(r.line) - r.off }

func (r *repeated) Read(p []byte) (int, error) {
	k := 0
	for k < len(p) && r.n > 0 {
		c := copy(p[k:], r.line[r.off:])
		k += c
		if r.off += c; r.off == len(r.line) {
			r.off = 0
			r.n--
		}
	}
	if k == 0 {
		return 0, io.EOF
	}
	return k, nil
}

// A Sources stanza lists its files one continuation line each: a stanza of a
// million lines (what a small Sources.xz decompresses to) costs the parser a
// bounded number of files, not a million strings held until the blank line.
func TestParseSourcesBoundsTheFilesOfAStanza(t *testing.T) {
	const lines = 1_000_000
	var got map[string]string
	n := allocated(func() {
		r := io.MultiReader(
			strings.NewReader("Package: km-many\nDirectory: pool/main/k/km-many\nChecksums-Sha256:\n"),
			&repeated{line: " " + hexA + " 10 km-many_1.dsc\n", n: lines},
			strings.NewReader("\n"))
		got = map[string]string{}
		err := parseIndex(r, sourcesIndex, func(p string, s [32]byte) bool { got[p] = hex.EncodeToString(s[:]); return true })
		if err != nil {
			t.Fatal(err)
		}
	})
	if len(got) != 1 || got["pool/main/k/km-many/km-many_1.dsc"] != hexA {
		t.Errorf("listed %v", got)
	}
	if n > 16<<20 {
		t.Errorf("a stanza of %d lines allocated %d MiB", lines, n>>20)
	}

	// Past maxStanzaFiles the lines of a stanza are ignored; a name longer
	// than a key segment is never a file.
	var b strings.Builder
	b.WriteString("Directory: pool/d\nChecksums-Sha256:\n")
	fmt.Fprintf(&b, " %s 1 %s\n", hexB, strings.Repeat("n", store.MaxSegment+1))
	for i := range maxStanzaFiles + 10 {
		fmt.Fprintf(&b, " %s 1 f%d\n", hexA, i)
	}
	got = parsed(t, b.String(), "", sourcesIndex)
	if len(got) != maxStanzaFiles || got["pool/d/f0"] != hexA || got[fmt.Sprintf("pool/d/f%d", maxStanzaFiles-1)] != hexA {
		t.Errorf("listed %d files", len(got))
	}
}

// xzStream builds an xz stream by hand, so that its headers can say what no
// writer would: one block per text, each declaring the LZMA2 dictionary size
// code given and holding its text as one uncompressed chunk; no check.
func xzStream(texts []string, dictCodes []byte) []byte {
	le32 := func(v uint32) []byte { return binary.LittleEndian.AppendUint32(nil, v) }
	pad := func(b []byte) []byte {
		for len(b)%4 != 0 {
			b = append(b, 0)
		}
		return b
	}
	flags := []byte{0, 0}
	out := append([]byte("\xfd7zXZ\x00"), flags...)
	out = append(out, le32(crc32.ChecksumIEEE(flags))...)
	index := []byte{0}
	index = binary.AppendUvarint(index, uint64(len(texts)))
	for i, text := range texts {
		header := []byte{2, 0, 0x21, 1, dictCodes[i], 0, 0, 0}
		header = append(header, le32(crc32.ChecksumIEEE(header))...)
		data := append([]byte{1, byte((len(text) - 1) >> 8), byte(len(text) - 1)}, text...)
		data = append(data, 0)
		index = binary.AppendUvarint(index, uint64(len(header)+len(data)))
		index = binary.AppendUvarint(index, uint64(len(text)))
		out = append(out, header...)
		out = append(out, pad(data)...)
	}
	index = pad(index)
	index = append(index, le32(crc32.ChecksumIEEE(index))...)
	out = append(out, index...)
	back := append(le32(uint32(len(index)/4-1)), flags...)
	out = append(out, le32(crc32.ChecksumIEEE(back))...)
	out = append(out, back...)
	return append(out, "YZ"...)
}

// readXZ decompresses an index the way the lookup does.
func readXZ(b []byte) (string, error) {
	rd, err := decompress(bytes.NewReader(b), ".xz")
	if err != nil {
		return "", err
	}
	out, err := io.ReadAll(rd)
	return string(out), err
}

// Every xz stream a writer makes reads back: one block or many, each check,
// streams concatenated with padding, dictionaries up to the ceiling.
func TestDecompressReadsWhatXZWritersMake(t *testing.T) {
	text := strings.Repeat(packagesText+"\n\n", 200)
	write := func(c xz.WriterConfig) []byte {
		var b bytes.Buffer
		w, err := c.NewWriter(&b)
		if err != nil {
			t.Fatal(err)
		}
		io.WriteString(w, text)
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		return b.Bytes()
	}
	for name, c := range map[string]xz.WriterConfig{
		"default":     {},
		"blocks":      {BlockSize: 1 << 10},
		"crc32":       {CheckSum: xz.CRC32, BlockSize: 3000},
		"sha256":      {CheckSum: xz.SHA256},
		"no check":    {NoCheckSum: true, BlockSize: 5000},
		"64 MiB dict": {DictCap: maxXZDict},
	} {
		b := write(c)
		if got, err := readXZ(b); err != nil || got != text {
			t.Errorf("%s: %d bytes, %v", name, len(got), err)
		}
		// The same stream twice, with stream padding between them.
		two := append(append(append([]byte(nil), b...), 0, 0, 0, 0), b...)
		if got, err := readXZ(two); err != nil || got != text+text {
			t.Errorf("%s, two streams: %d bytes, %v", name, len(got), err)
		}
	}
	if got, err := readXZ(xzStream([]string{"a", "b", "c"}, []byte{0, 12, 28})); err != nil || got != "abc" {
		t.Errorf("hand-built: %q, %v", got, err)
	}
}

// The dictionary an xz block asks for is allocated whole before a byte is
// decoded: a stream of a few hundred bytes may ask for 4 GiB. Past maxXZDict
// (code 28, 64 MiB; code 29 is 96 MiB) the stream is refused before the
// decoder sees the block, in the first block or any later one.
func TestDecompressRefusesAHugeXZDictionary(t *testing.T) {
	good := xzStream([]string{"ok"}, []byte{0})
	for name, b := range map[string][]byte{
		"first block":  xzStream([]string{"x"}, []byte{36}), // 1 GiB
		"later block":  xzStream([]string{"x", "y"}, []byte{0, 36}),
		"later stream": append(append([]byte(nil), good...), xzStream([]string{"x"}, []byte{40})...), // 4 GiB - 1
		"past ceiling": xzStream([]string{"x"}, []byte{29}),
		"not a size":   xzStream([]string{"x"}, []byte{41}),
	} {
		var err error
		if n := allocated(func() { _, err = readXZ(b) }); n > 32<<20 {
			t.Errorf("%s: allocated %d MiB", name, n>>20)
		}
		if err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

// FuzzParseIndex: whatever the text, the parser returns without panicking,
// and every file it lists has a path that can be a key.
// A parse whose add says stop reads no further: the lookup's budget
// (apt.index_cache) bounds what a huge index costs, not only what is kept.
func TestParseIndexStopsWhenAskedTo(t *testing.T) {
	for _, c := range []struct {
		text string
		kind indexKind
	}{{packagesText, packagesIndex}, {sourcesText, sourcesIndex}} {
		r := io.MultiReader(strings.NewReader(c.text+"\n\n"), iotest.ErrReader(errors.New("read past the stop")))
		calls := 0
		err := parseIndex(r, c.kind, func(string, [32]byte) bool { calls++; return false })
		if err != nil || calls != 1 {
			t.Errorf("kind %d: %d calls, %v", c.kind, calls, err)
		}
	}
}

func FuzzParseIndex(f *testing.F) {
	f.Add(packagesText, false)
	f.Add(sourcesText, true)
	f.Add("Filename:\nSHA256:\n", false)
	f.Add("Directory: ..\nChecksums-Sha256:\n "+hexA+" 1 x\n", true)
	f.Add("\n\n \n\t\n:\n", true)
	f.Fuzz(func(t *testing.T, text string, sources bool) {
		kind := packagesIndex
		if sources {
			kind = sourcesIndex
		}
		err := parseIndex(strings.NewReader(text), kind, func(p string, _ [32]byte) bool {
			if store.ValidateKey(p) != nil || strings.HasPrefix(p, "./") {
				t.Fatalf("listed %q", p)
			}
			return true
		})
		if err != nil {
			t.Fatalf("a string reader cannot fail: %v", err)
		}
	})
}
