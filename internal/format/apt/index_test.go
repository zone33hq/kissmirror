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

	"github.com/zone33hq/kissmirror/internal/store"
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
	if _, err := decompress(strings.NewReader("not xz"), ".xz"); err == nil || !strings.HasPrefix(err.Error(), "apt: ") {
		t.Errorf("bad xz: %v", err)
	}
	// A header the decoder refuses is the package's error, as xz's is.
	if _, err := decompress(strings.NewReader("not gzip at all"), ".gz"); err == nil || !strings.HasPrefix(err.Error(), "apt: ") {
		t.Errorf("bad gzip header: %v", err)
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

// readXZ decompresses an index the way the lookup does.
func readXZ(b []byte) (string, error) {
	rd, err := decompress(bytes.NewReader(b), ".xz")
	if err != nil {
		return "", err
	}
	out, err := io.ReadAll(rd)
	return string(out), err
}

// lzma2Hello is "hello " 50 times as raw LZMA2 from the xz command, one
// compressed chunk and the end marker:
//
//	printf 'hello %.0s' $(seq 50) | xz --format=raw --lzma2=dict=4KiB -c | xxd -p
const lzma2Hello = "e0012b000e5d00341949ee8de95fc1f0b21594000000"

// xzHello is the same text as a whole xz file from the xz command: three
// blocks of compressed chunks, each checked with SHA256:
//
//	printf 'hello %.0s' $(seq 50) | xz -c --check=sha256 --block-size=100 --lzma2=dict=4KiB | xxd -p
const xzHello = "fd377a585a00000ae1fb0ca102c0146421010000f374a306e00063000c5d00341949ee8de959a6c72f000000d8edc0c9aced054e60670a78ab2afde937fd66e3076ef78fbb41027cc08eadf002c0146421010000f374a306e00063000c5d0037880906942300413f53000000d3bd6bcd573e444f2be12ad6e02ee0fa4c56948fba3fa6557f3280b099ab766d02c0146421010000f374a306e00063000c5d003661b840683335eebb000000002de174d0ec90a260ba95618eee48d7616d4e50758e96459bc99fa12d1379f370000340644064406490cf4c59b6e9df1c02000000000a595a"

func unhex(s string) []byte {
	b, err := hex.DecodeString(s)
	if err != nil {
		panic(err)
	}
	return b
}

// Every xz file the archives publish reads back: one block or many, stored
// or compressed chunks, each check, streams concatenated with padding,
// dictionaries up to the ceiling.
func TestDecompressReadsXZ(t *testing.T) {
	text := strings.Repeat(packagesText+"\n\n", 400) // past one 64 KiB chunk
	blocks := func(size int, code byte) []xzBlock {
		var bs []xzBlock
		for rest := text; len(rest) > 0; {
			n := min(len(rest), size)
			bs = append(bs, storedBlock(rest[:n], code))
			rest = rest[n:]
		}
		return bs
	}
	hello := strings.Repeat("hello ", 50)
	cases := map[string]struct {
		b    []byte
		text string
	}{
		"xz command":  {unhex(xzHello), hello},
		"compressed":  {xzFile(xzCheckCRC32, xzBlock{dictCode: 0, data: unhex(lzma2Hello), text: hello}), hello},
		"64 MiB dict": {xzFile(xzCheckCRC64, storedBlock(text, 28)), text},
		"empty":       {xzFile(xzCheckCRC64), ""},
	}
	for name, check := range map[string]byte{"no check": xzCheckNone, "crc32": xzCheckCRC32, "crc64": xzCheckCRC64, "sha256": xzCheckSHA256} {
		cases[name] = struct {
			b    []byte
			text string
		}{xzFile(check, blocks(len(text), 22)...), text}
		cases[name+", blocks"] = struct {
			b    []byte
			text string
		}{xzFile(check, blocks(3000, 22)...), text}
	}
	for name, c := range cases {
		if got, err := readXZ(c.b); err != nil || got != c.text {
			t.Errorf("%s: %d bytes, %v", name, len(got), err)
		}
		// The same stream twice, with stream padding between them.
		two := append(append(append([]byte(nil), c.b...), 0, 0, 0, 0), c.b...)
		if got, err := readXZ(two); err != nil || got != c.text+c.text {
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
// block is decoded, in the first block or any later one.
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

// desyncedXZ is a stream whose one LZMA2 chunk declares more compressed
// bytes than its data takes: a decoder that stops at the uncompressed size
// without checking the compressed size was consumed reads the rest of the
// declared bytes as the end of the block's data, block padding and a second
// block, whose header asks for a 1 GiB dictionary; a reader of the framing
// alone skips them all as the chunk's payload (the re-review's proof of
// concept against the framing guard of round 1).
func desyncedXZ() []byte {
	le32 := func(v uint32) []byte { return binary.LittleEndian.AppendUint32(nil, v) }
	l2 := unhex(lzma2Hello)
	packed := int(l2[3])<<8 | int(l2[4]) + 1
	body := l2[6 : 6+packed]
	flags := []byte{0, 0}
	out := append([]byte("\xfd7zXZ\x00"), flags...)
	out = append(out, le32(crc32.ChecksumIEEE(flags))...)
	blockHeader := func(code byte) []byte {
		h := []byte{2, 0, 0x21, 1, code, 0, 0, 0}
		return append(h, le32(crc32.ChecksumIEEE(h))...)
	}
	out = append(out, blockHeader(0)...)
	// What the chunk's declared size hides: the end marker, block padding,
	// a block asking for 1 GiB and its data.
	hidden := []byte{0}
	for (6+packed+len(hidden))%4 != 0 {
		hidden = append(hidden, 0)
	}
	hidden = append(hidden, blockHeader(36)...)
	hidden = append(hidden, 1, 0, 0, 'x', 0, 0, 0, 0)
	chunk := append([]byte(nil), l2[:6]...)
	p := packed + len(hidden) - 1
	chunk[3], chunk[4] = byte(p>>8), byte(p)
	out = append(out, chunk...)
	out = append(out, body...)
	out = append(out, hidden...)
	// Past the declared bytes: the end marker, padding, an empty index and
	// a footer's worth of zeros.
	out = append(out, 0)
	for n := 6 + packed + len(hidden) + 1; n%4 != 0; n++ {
		out = append(out, 0)
	}
	out = append(out, 0, 0)
	return append(out, make([]byte, 2+4+12)...)
}

// A chunk that declares more compressed bytes than it takes is refused,
// and nothing it hides is decoded: no dictionary past the first.
func TestDecompressRefusesADesyncedXZChunk(t *testing.T) {
	var err error
	if n := allocated(func() { _, err = readXZ(desyncedXZ()) }); n > 32<<20 {
		t.Errorf("allocated %d MiB", n>>20)
	}
	if err == nil {
		t.Error("no error")
	}
}

// A reader allocates one dictionary, not one per block: 200 one-byte blocks
// that each declare 64 MiB, a stream of a few KiB, read in one allocation
// of the dictionary at most (the re-review's second proof of concept: a
// dictionary per block allocated 12 808 MiB).
func TestDecompressAllocatesOneDictionaryPerReader(t *testing.T) {
	const k = 200
	texts := make([]string, k)
	codes := make([]byte, k)
	for i := range texts {
		texts[i], codes[i] = "x", 28
	}
	b := xzStream(texts, codes)
	var got string
	var err error
	if n := allocated(func() { got, err = readXZ(b) }); n > maxXZDict+32<<20 {
		t.Errorf("%d bytes of xz allocated %d MiB", len(b), n>>20)
	}
	if err != nil || got != strings.Repeat("x", k) {
		t.Errorf("%d bytes, %v", len(got), err)
	}
}

// Compressed bytes that decode to nothing are refused once they outrun the
// text by maxIndexOverhead: xz blocks of delta filters around an empty LZMA2
// (the re-review's probe: 100 000 blocks, 2.4 MB, held 91 MB and decoded to
// no text without an error, when upstream xi2/xz kept every block's filter
// states), and gzip members of no text, which cost only time.
func TestDecompressRefusesCompressedBytesThatOutrunTheText(t *testing.T) {
	emptyGz := compress("", ".gz")
	for name, c := range map[string]struct {
		b   []byte
		ext string
	}{
		"xz delta blocks":    {deltaBlocks(400_000), ".xz"},
		"gzip empty members": {[]byte(strings.Repeat(emptyGz, 400_000)), ".gz"},
	} {
		var err error
		n := allocated(func() {
			var rd io.Reader
			if rd, err = decompress(bytes.NewReader(c.b), c.ext); err == nil {
				_, err = io.Copy(io.Discard, rd)
			}
		})
		if n > 64<<20 {
			t.Errorf("%s: %d bytes allocated %d MiB", name, len(c.b), n>>20)
		}
		if err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	// Delta blocks within the overhead, then a text: read as xz reads them.
	b := append(deltaBlocks(1000), compress(packagesText, ".xz")...)
	if got, err := readXZ(b); err != nil || got != packagesText {
		t.Errorf("a few delta blocks: %d bytes, %v", len(got), err)
	}
}

// lzma2A200 is "a" 200 times as raw LZMA2 from the xz command, one
// compressed chunk and the end marker:
//
//	printf 'a%.0s' $(seq 200) | xz --format=raw -c | xxd -p
const lzma2A200 = "e000c700065d0030ef6600000000"

// A reader holds one filter state per filter of a block, reused from block
// to block, not one per filter of every block read: 50 000 blocks of three
// delta filters, each carrying 200 bytes of text (so the overhead guard
// never trips), held 42 MiB and allocated 55 MiB until the reader was
// dropped when every block's delta states were kept (upstream xi2/xz; the
// re-review's third probe: 170 MiB live for 200 000 blocks); now about
// 40 KiB held and 9 MiB allocated, the closures of each block's chain.
func TestDecompressReusesFilterStatesPerBlock(t *testing.T) {
	const k = 50_000
	text := strings.Repeat("a", 200)
	blocks := make([]xzBlock, k)
	for i := range blocks {
		blocks[i] = xzBlock{dictCode: 0, data: unhex(lzma2A200), text: text, deltas: 3}
	}
	b := xzFile(xzCheckNone, blocks...)
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	rd, err := decompress(bytes.NewReader(b), ".xz")
	if err != nil {
		t.Fatal(err)
	}
	n, err := io.Copy(io.Discard, rd)
	runtime.GC()
	runtime.ReadMemStats(&after)
	runtime.KeepAlive(rd)
	if err != nil || n != int64(k*len(text)) {
		t.Fatalf("%d bytes, %v", n, err)
	}
	if held := int64(after.HeapAlloc) - int64(before.HeapAlloc); held > 4<<20 {
		t.Errorf("%d bytes of xz in %d blocks held %d MiB", len(b), k, held>>20)
	}
	if alloc := after.TotalAlloc - before.TotalAlloc; alloc > 24<<20 {
		t.Errorf("%d bytes of xz in %d blocks allocated %d MiB", len(b), k, alloc>>20)
	}
}

// FuzzDecompressXZ: whatever the bytes, decompressing them returns without
// panicking, and allocates no more than a dictionary at the ceiling and what
// maxIndexOverhead lets through. Each input's text is read up to 1 MiB.
func FuzzDecompressXZ(f *testing.F) {
	f.Add(unhex(xzHello))
	f.Add(xzFile(xzCheckCRC32, xzBlock{dictCode: 0, data: unhex(lzma2Hello), text: strings.Repeat("hello ", 50)}))
	f.Add(xzFile(xzCheckSHA256, storedBlock("a", 0), storedBlock("bc", 1)))
	f.Add([]byte(compress(packagesText, ".xz")))
	f.Add(desyncedXZ())
	f.Add(xzStream([]string{"x"}, []byte{40}))
	f.Add(deltaBlocks(100))
	f.Fuzz(func(t *testing.T, b []byte) {
		n := allocated(func() {
			rd, err := decompress(bytes.NewReader(b), ".xz")
			if err != nil {
				return
			}
			io.Copy(io.Discard, io.LimitReader(rd, 1<<20))
		})
		if n > maxXZDict+64<<20 {
			t.Fatalf("%d bytes of xz allocated %d MiB", len(b), n>>20)
		}
	})
}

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

// FuzzParseIndex: whatever the text, the parser returns without panicking,
// and every file it lists has a path that can be a key.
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
