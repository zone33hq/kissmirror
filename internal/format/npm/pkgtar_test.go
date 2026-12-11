package npm

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// tarEntry is one entry of a test tarball.
type tarEntry struct {
	name string
	body string
	flag byte // 0 for a regular file
}

// makeTarball packs entries as npm does: a gzip stream of a tar archive.
func makeTarball(t testing.TB, entries ...tarEntry) []byte {
	t.Helper()
	var b bytes.Buffer
	zw := gzip.NewWriter(&b)
	tw := tar.NewWriter(zw)
	for _, e := range entries {
		h := &tar.Header{Name: e.name, Mode: 0o644, Size: int64(len(e.body)), Typeflag: tar.TypeReg, ModTime: time.Unix(499162500, 0)}
		if e.flag != 0 {
			h.Typeflag = e.flag
			if e.flag != tar.TypeReg {
				h.Size = 0
			}
		}
		if e.flag == tar.TypeSymlink || e.flag == tar.TypeLink {
			h.Linkname = "package/x"
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if h.Size > 0 {
			if _, err := io.WriteString(tw, e.body); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// pkgJSON is a package.json entry.
func pkgJSON(doc string) tarEntry { return tarEntry{name: "package/package.json", body: doc} }

func parseTar(t testing.TB, tgz []byte) (*TarFacts, error) {
	t.Helper()
	return ParsePackageTar(bytes.NewReader(tgz), int64(len(tgz)))
}

// fixtureTarball is the tarball of a captured publish body.
func fixtureTarball(t testing.TB, file string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata/publish", file))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Attachments map[string]struct{ Data string } `json:"_attachments"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	for _, a := range doc.Attachments {
		tgz, err := base64.StdEncoding.DecodeString(a.Data)
		if err != nil {
			t.Fatal(err)
		}
		return tgz
	}
	t.Fatalf("%s has no attachment", file)
	return nil
}

// TestTheTarballsNPMPNPMAndYarnPack reads the tarballs of the captured
// publishes (survey §3): npm 11, pnpm 12 and yarn berry 4.
func TestTheTarballsNPMPNPMAndYarnPack(t *testing.T) {
	for file, want := range map[string]TarFacts{
		"npm-demo-lib.json":   {Name: "demo-lib", Version: "2.0.2", FileCount: 3, UnpackedSize: 123},
		"npm-demo-shape.json": {Name: "demo-shape", Version: "1.0.1", FileCount: 4, UnpackedSize: 367, HasInstallScript: true},
		"pnpm-scoped.json":    {Name: "@corp/pn", Version: "1.1.0", FileCount: 2, UnpackedSize: 105},
		"yarn-scoped.json":    {Name: "@corp/yb", Version: "1.1.0", FileCount: 2, UnpackedSize: 105},
	} {
		f, err := parseTar(t, fixtureTarball(t, file))
		if err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		if *f != want {
			t.Errorf("%s: %+v, want %+v", file, *f, want)
		}
		if err := f.Check(want.Name, want.Version); err != nil {
			t.Errorf("%s: %v", file, err)
		}
	}
}

func TestInstallScriptsAreComputed(t *testing.T) {
	for doc, want := range map[string]bool{
		`{"name":"a","version":"1.0.0"}`:                                      false,
		`{"name":"a","version":"1.0.0","scripts":{"test":"x","prepare":"y"}}`: false,
		`{"name":"a","version":"1.0.0","scripts":{"preinstall":"x"}}`:         true,
		`{"name":"a","version":"1.0.0","scripts":{"install":"x"}}`:            true,
		`{"name":"a","version":"1.0.0","scripts":{"postinstall":"x"}}`:        true,
		`{"name":"a","version":"1.0.0","scripts":{"install":""}}`:             false,
		`{"name":"a","version":"1.0.0","scripts":{"install":1}}`:              false,
	} {
		f, err := parseTar(t, makeTarball(t, pkgJSON(doc)))
		if err != nil {
			t.Fatal(err)
		}
		if f.HasInstallScript != want {
			t.Errorf("%s: hasInstallScript %v", doc, f.HasInstallScript)
		}
	}
	// A binding.gyp at the root is node-gyp rebuild, unless gypfile is false.
	for doc, want := range map[string]bool{
		`{"name":"a","version":"1.0.0"}`:                 true,
		`{"name":"a","version":"1.0.0","gypfile":false}`: false,
		`{"name":"a","version":"1.0.0","gypfile":true}`:  true,
	} {
		gyp := tarEntry{name: "package/binding.gyp", body: "{}"}
		f, err := parseTar(t, makeTarball(t, pkgJSON(doc), gyp))
		if err != nil {
			t.Fatal(err)
		}
		if f.HasInstallScript != want {
			t.Errorf("%s with binding.gyp: hasInstallScript %v", doc, f.HasInstallScript)
		}
	}
	f, err := parseTar(t, makeTarball(t, pkgJSON(`{"name":"a","version":"1.0.0"}`), tarEntry{name: "package/lib/binding.gyp", body: "{}"}))
	if err != nil || f.HasInstallScript {
		t.Errorf("a binding.gyp below the root: %+v, %v", f, err)
	}
	f, err = parseTar(t, makeTarball(t, pkgJSON(`{"name":"a","version":"1.0.0"}`), tarEntry{name: "package/npm-shrinkwrap.json", body: "{}"}))
	if err != nil || !f.HasShrinkwrap {
		t.Errorf("npm-shrinkwrap.json: %+v, %v", f, err)
	}
}

// TestLinksAndDirectoriesAreSkipped: installs ignore links, and neither
// counts as a file.
func TestLinksAndDirectoriesAreSkipped(t *testing.T) {
	f, err := parseTar(t, makeTarball(t,
		tarEntry{name: "package/", flag: tar.TypeDir},
		pkgJSON(`{"name":"a","version":"1.0.0"}`),
		tarEntry{name: "package/s", flag: tar.TypeSymlink},
		tarEntry{name: "package/h", flag: tar.TypeLink},
		tarEntry{name: "package/package.json.bak", body: "xy"},
	))
	if err != nil {
		t.Fatal(err)
	}
	if f.FileCount != 2 || f.UnpackedSize != int64(len(`{"name":"a","version":"1.0.0"}`))+2 {
		t.Errorf("%+v", f)
	}
	// A symlink named package.json is not the package's manifest.
	_, err = parseTar(t, makeTarball(t, tarEntry{name: "package/package.json", flag: tar.TypeSymlink}))
	wantRefusal(t, err, "has no package/package.json")
}

// An entry of the pre-POSIX regular-file type, '\x00', which old packers
// wrote and tar.Writer no longer does, is a file like any other.
func TestALegacyRegularFileIsAFile(t *testing.T) {
	doc := `{"name":"a","version":"1.0.0"}`
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	if err := tw.WriteHeader(&tar.Header{Name: "package/package.json", Mode: 0o644, Size: int64(len(doc)), Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(tw, doc); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	raw := b.Bytes()
	// The typeflag is byte 156 of the header; the checksum, bytes 148 to
	// 155, is the sum of the header's bytes with its own counted as spaces.
	raw[156] = 0
	copy(raw[148:156], "        ")
	var sum int
	for _, c := range raw[:512] {
		sum += int(c)
	}
	copy(raw[148:156], fmt.Sprintf("%06o\x00 ", sum))
	var tgz bytes.Buffer
	zw := gzip.NewWriter(&tgz)
	if _, err := zw.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	f, err := parseTar(t, tgz.Bytes())
	if err != nil || f.FileCount != 1 || f.UnpackedSize != int64(len(doc)) {
		t.Fatalf("%+v, %v", f, err)
	}
}

func wantRefusal(t *testing.T, err error, want string) {
	t.Helper()
	var r *Refusal
	if !errors.Is(err, ErrBadTarball) || !errors.Is(err, ErrRefused) || !errors.As(err, &r) || r.Status != 400 || !strings.Contains(r.Msg, want) {
		t.Errorf("got %v, want a 400 tarball refusal saying %q", err, want)
	}
}

// TestTarballRefusals proves each refusal of ruling R16 with its own
// tarball.
func TestTarballRefusals(t *testing.T) {
	ok := pkgJSON(`{"name":"a","version":"1.0.0"}`)
	for want, tgz := range map[string][]byte{
		"is not gzip-compressed":             []byte("package/package.json"),
		"is not a tar archive":               gzipOf(t, bytes.Repeat([]byte("x"), 1000)),
		"has no package/package.json":        makeTarball(t, tarEntry{name: "package/index.js", body: "x"}),
		"has two package/package.json":       makeTarball(t, ok, pkgJSON(`{"name":"b","version":"1.0.0"}`)),
		"has an entry outside package/":      makeTarball(t, ok, tarEntry{name: "other/x", body: "x"}),
		"outside package/, \"/package/x\"":   makeTarball(t, ok, tarEntry{name: "/package/x", body: "x"}),
		"outside package/, \"./package/x\"":  makeTarball(t, ok, tarEntry{name: "./package/x", body: "x"}),
		"has an entry with a \"..\" segment": makeTarball(t, ok, tarEntry{name: "package/../x", body: "x"}),
		"has an entry named":                 makeTarball(t, ok, tarEntry{name: `package/a\b`, body: "x"}),
		"has an entry of type '3'":           makeTarball(t, ok, tarEntry{name: "package/dev", flag: tar.TypeChar}),
		"has an entry of type '6'":           makeTarball(t, ok, tarEntry{name: "package/fifo", flag: tar.TypeFifo}),
		"larger than 1048576 bytes":          makeTarball(t, pkgJSON(`{"name":"a","version":"1.0.0","x":"`+strings.Repeat("y", 1<<20)+`"}`)),
		"that is not JSON":                   makeTarball(t, pkgJSON(`{"name":"a",`)),
		"nested at most 64 deep":             makeTarball(t, pkgJSON(`{"name":"a","version":"1.0.0","x":`+strings.Repeat("[", 65)+strings.Repeat("]", 65)+`}`)),
		"that is not an object":              makeTarball(t, pkgJSON(`["a"]`)),
		"without a name":                     makeTarball(t, pkgJSON(`{"version":"1.0.0"}`)),
		"without a version":                  makeTarball(t, pkgJSON(`{"name":"a","version":1}`)),
		"has a sparse entry":                 sparseTarball(t),
	} {
		_, err := parseTar(t, tgz)
		wantRefusal(t, err, want)
	}
}

// gzipOf is b gzip-compressed.
func gzipOf(t testing.TB, b []byte) []byte {
	t.Helper()
	var out bytes.Buffer
	zw := gzip.NewWriter(&out)
	zw.Write(b)
	zw.Close()
	return out.Bytes()
}

// sparseTarball is a tarball with a PAX 1.0 sparse entry, which archive/tar
// reads as a file of 1 GiB of holes from 512 bytes of archive (the Plan L
// lesson): refused before any of it is read.
func sparseTarball(t testing.TB) []byte {
	t.Helper()
	var raw bytes.Buffer
	pax := paxRecords([][2]string{
		{"GNU.sparse.major", "1"}, {"GNU.sparse.minor", "0"},
		{"GNU.sparse.name", "package/holes"}, {"GNU.sparse.realsize", "1073741824"},
	})
	raw.Write(rawHeader("package/package.json", '0', 0))
	raw.Write(rawHeader("PaxHeaders/holes", 'x', int64(len(pax))))
	raw.Write(padBlock([]byte(pax)))
	// The sparse map: no data blocks.
	raw.Write(rawHeader("package/holes", '0', 512))
	raw.Write(padBlock([]byte("0\n")))
	raw.Write(make([]byte, 1024))
	return gzipOf(t, raw.Bytes())
}

// paxRecords formats PAX records, "<len> <key>=<value>\n" each, where
// len counts the whole record, itself included.
func paxRecords(recs [][2]string) string {
	var s strings.Builder
	for _, kv := range recs {
		rec := " " + kv[0] + "=" + kv[1] + "\n"
		n := len(rec) + 1
		for n != len(rec)+len(fmt.Sprint(n)) {
			n = len(rec) + len(fmt.Sprint(n))
		}
		s.WriteString(fmt.Sprint(n) + rec)
	}
	return s.String()
}

// rawHeader is a ustar header block written by hand, for the entries
// archive/tar's writer will not write.
func rawHeader(name string, flag byte, size int64) []byte {
	h := make([]byte, 512)
	copy(h[0:], name)
	copy(h[100:], "0000644\x00")
	copy(h[108:], "0000000\x00")
	copy(h[116:], "0000000\x00")
	copy(h[124:], fmt.Sprintf("%011o\x00", size))
	copy(h[136:], "00000000000\x00")
	h[156] = flag
	copy(h[257:], "ustar\x0000")
	copy(h[148:], "        ")
	sum := 0
	for _, c := range h {
		sum += int(c)
	}
	copy(h[148:], fmt.Sprintf("%06o\x00 ", sum))
	return h
}

// padBlock pads b to a multiple of 512 bytes.
func padBlock(b []byte) []byte {
	if r := len(b) % 512; r != 0 {
		b = append(b, make([]byte, 512-r)...)
	}
	return b
}

// TestAGNUSparseEntryIsRefused is the old GNU sparse entry, type 'S'.
func TestAGNUSparseEntryIsRefused(t *testing.T) {
	var raw bytes.Buffer
	raw.Write(rawHeader("package/package.json", '0', 0))
	h := rawHeader("package/holes", 'S', 0)
	copy(h[257:], "ustar  \x00") // the GNU magic
	copy(h[148:], "        ")
	sum := 0
	for _, c := range h {
		sum += int(c)
	}
	copy(h[148:], fmt.Sprintf("%06o\x00 ", sum))
	raw.Write(h)
	raw.Write(make([]byte, 1024))
	_, err := parseTar(t, gzipOf(t, raw.Bytes()))
	wantRefusal(t, err, "has a sparse entry")
}

// TestTheInflationIsBounded: a small tarball of zeros is refused once it
// inflates past 64 MiB, counted as gzip produces it, whether the bytes are
// a file's data skipped unread or anything else.
func TestTheInflationIsBounded(t *testing.T) {
	var raw bytes.Buffer
	zw := gzip.NewWriter(&raw)
	tw := tar.NewWriter(zw)
	tw.WriteHeader(&tar.Header{Name: "package/package.json", Size: 30, Mode: 0o644})
	io.WriteString(tw, `{"name":"a","version":"1.0.0"}`)
	tw.WriteHeader(&tar.Header{Name: "package/zeros", Size: minTarInflated, Mode: 0o644})
	tw.Write(make([]byte, minTarInflated))
	tw.Close()
	zw.Close()
	_, err := parseTar(t, raw.Bytes())
	wantRefusal(t, err, "inflates to more than 67108864 bytes")

	for size, want := range map[int64]int64{
		0: minTarInflated, 256: minTarInflated, 4 << 20: minTarInflated, 5 << 20: 80 << 20,
		64 << 20: MaxTarInflated, 1 << 40: MaxTarInflated,
	} {
		if got := inflateLimit(size); got != want {
			t.Errorf("inflateLimit(%d) = %d, want %d", size, got, want)
		}
	}
}

// TestTheEntriesAreBounded: 100,001 empty files are refused at the
// 100,001st.
func TestTheEntriesAreBounded(t *testing.T) {
	if testing.Short() {
		t.Skip("packs 100,001 entries")
	}
	var raw bytes.Buffer
	zw, _ := gzip.NewWriterLevel(&raw, gzip.BestSpeed)
	tw := tar.NewWriter(zw)
	tw.WriteHeader(&tar.Header{Name: "package/package.json", Size: 30, Mode: 0o644})
	io.WriteString(tw, `{"name":"a","version":"1.0.0"}`)
	for i := 1; i < MaxTarEntries; i++ {
		tw.WriteHeader(&tar.Header{Name: fmt.Sprintf("package/%d", i), Mode: 0o644})
	}
	f, err := parseTar(t, append([]byte(nil), gzipTail(t, &raw, zw, tw)...))
	if err != nil || f.FileCount != MaxTarEntries {
		t.Fatalf("%d entries: %+v, %v", MaxTarEntries, f, err)
	}
	raw.Reset()
	zw, _ = gzip.NewWriterLevel(&raw, gzip.BestSpeed)
	tw = tar.NewWriter(zw)
	for i := 0; i <= MaxTarEntries; i++ {
		tw.WriteHeader(&tar.Header{Name: fmt.Sprintf("package/%d", i), Mode: 0o644})
	}
	_, err = parseTar(t, gzipTail(t, &raw, zw, tw))
	wantRefusal(t, err, "has more than 100000 entries")
}

func gzipTail(t testing.TB, raw *bytes.Buffer, zw *gzip.Writer, tw *tar.Writer) []byte {
	t.Helper()
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return raw.Bytes()
}

// TestCheckComparesNameExactlyAndVersionCleaned is ruling R7 with the
// survey's §3.6 capture: package.json keeps the version as written.
func TestCheckComparesNameExactlyAndVersionCleaned(t *testing.T) {
	for _, raw := range []string{"v3.0.1", " 3.0.1 ", "=3.0.1", "3.0.1+b1", "3.0.1"} {
		f := &TarFacts{Name: "@corp/lib", Version: raw}
		if err := f.Check("@corp/lib", "3.0.1"); err != nil {
			t.Errorf("%q: %v", raw, err)
		}
	}
	wantRefusal(t, (&TarFacts{Name: "@corp/Lib", Version: "3.0.1"}).Check("@corp/lib", "3.0.1"), `is of package "@corp/Lib", not @corp/lib`)
	wantRefusal(t, (&TarFacts{Name: "@corp/lib", Version: "3.0.2"}).Check("@corp/lib", "3.0.1"), `is of version "3.0.2", not 3.0.1`)
	wantRefusal(t, (&TarFacts{Name: "@corp/lib", Version: "x"}).Check("@corp/lib", "3.0.1"), `is of version "x"`)
}

// errReader fails after its bytes.
type errReader struct {
	b   []byte
	err error
}

func (e *errReader) Read(p []byte) (int, error) {
	if len(e.b) == 0 {
		return 0, e.err
	}
	n := copy(p, e.b)
	e.b = e.b[n:]
	return n, nil
}

// TestAFileErrorIsNotARefusal: the staged file's own read error is the
// server's, not the client's.
func TestAFileErrorIsNotARefusal(t *testing.T) {
	boom := errors.New("disk on fire")
	tgz := fixtureTarball(t, "npm-demo-lib.json")
	for _, n := range []int{0, 5, 40} {
		_, err := ParsePackageTar(&errReader{b: tgz[:n], err: boom}, int64(len(tgz)))
		if !errors.Is(err, boom) || errors.Is(err, ErrRefused) {
			t.Errorf("cut at %d: %v", n, err)
		}
	}
}

// TestTarballReadsAreLimited: the fifth read waits for one of four.
func TestTarballReadsAreLimited(t *testing.T) {
	path := filepath.Join(t.TempDir(), "p.tgz")
	if err := os.WriteFile(path, fixtureTarball(t, "npm-demo-lib.json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if f, err := ReadPackageTar(context.Background(), path); err != nil || f.Name != "demo-lib" {
		t.Fatalf("%+v, %v", f, err)
	}
	var releases []func()
	for range maxTarReads {
		r, err := acquireTarRead(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		releases = append(releases, r)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := ReadPackageTar(ctx, path); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a fifth read: %v", err)
	}
	releases[0]()
	if _, err := ReadPackageTar(context.Background(), path); err != nil {
		t.Errorf("after a release: %v", err)
	}
	for _, r := range releases[1:] {
		r()
	}
	if _, err := ReadPackageTar(context.Background(), filepath.Join(t.TempDir(), "none")); err == nil || errors.Is(err, ErrRefused) {
		t.Errorf("a missing file: %v", err)
	}
}
