package apt

import (
	"encoding/hex"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/jonhicks/kissmirror/internal/store"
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
