package rpm

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fuzzAllocCeiling is the most a read of n bytes of input may allocate in a
// fuzz target, whose text bound is text: a zstd window, what encoding/xml
// allocates for a text of many short tokens (about 30 bytes per byte), and
// the input's own copies. A read that allocates more grows with its input
// in some way no bound catches, as a field kept across many tokens did
// (rpm spec §4.4 step 3).
func fuzzAllocCeiling(n int, text int64) uint64 {
	return uint64(maxZstdWindow + 64*text + 64*int64(n))
}

// FuzzRPMRepomd feeds the repomd.xml reader any bytes: it never panics,
// stays within its allocation ceiling, and every entry it keeps has a type,
// a clean relative href and a checksum of one of the three types (rpm spec
// §4.2).
func FuzzRPMRepomd(f *testing.F) {
	files, _ := filepath.Glob("testdata/repomd/*.xml")
	for _, name := range files {
		if b, err := os.ReadFile(name); err == nil {
			f.Add(b)
		}
	}
	f.Add([]byte(repomdXML("1", dataFile{typ: "primary", href: "repodata/../x", body: "p", base: "b"})))
	f.Add([]byte("<repomd><data type=\"primary\"><checksum type=\"sha\">zz</checksum><location href=\"/x\"/></data></repomd>"))
	f.Add([]byte("<!DOCTYPE repomd [<!ENTITY a \"b\">]><repomd><!-- > --><![CDATA[ ]]></repomd>"))
	f.Add([]byte("<repomd><data type=\"primary\"><checksum type=\"sha256\">" + strings.Repeat("<![CDATA[0]]>", 60_000) + "</checksum></data></repomd>"))
	f.Fuzz(func(t *testing.T, b []byte) {
		var (
			tb      table
			cost    int64
			skipped int
			err     error
		)
		if n := allocated(func() { tb, cost, skipped, err = parseRepomd(bytes.NewReader(b)) }); n > fuzzAllocCeiling(len(b), maxRepomd) {
			t.Fatalf("%d bytes allocated for %d bytes of input", n, len(b))
		}
		if err != nil {
			return
		}
		if cost < 0 || skipped < 0 {
			t.Fatalf("cost %d, skipped %d", cost, skipped)
		}
		for href, e := range tb.data {
			if e.typ == "" || e.href != href || strings.HasPrefix(href, "/") || strings.HasPrefix(href, "../") || href == ".." ||
				(e.sum.algo != algoSHA256 && e.sum.algo != algoSHA512 && e.sum.algo != algoSHA1) {
				t.Fatalf("%q: %+v", href, e)
			}
		}
		if tb.primary != nil && tb.data[tb.primary.href] != *tb.primary {
			t.Fatalf("primary %+v", tb.primary)
		}
	})
}

// FuzzRPMPrimary feeds the primary reader any bytes, compressed or not: it
// never panics, never exceeds its bounds, stays within its allocation
// ceiling, and every entry it keeps is a path below the repo that could be
// a key, with a checksum (rpm spec §4.4). The budget is the smallest whose
// text bound is the floor, 1 MiB, so that the ceiling is tight.
func FuzzRPMPrimary(f *testing.F) {
	text := primaryXML(primaryOpts{href: func(p rpmPkg) string { return "../x/" + p.file() }}, helloR1, dataPkg)
	for _, how := range []string{"", "gz", "xz", "zst"} {
		f.Add([]byte(compress(f, text, how)), "9/os/")
	}
	f.Add([]byte("<metadata><package><name>a</name><checksum type=\"sha1\">"+strings.Repeat("a", 40)+"</checksum><location xml:base=\"x\" href=\"b.rpm\"/></package></metadata>"), "")
	f.Add([]byte{0x28, 0xb5, 0x2f, 0xfd, 0x00, 0x88, 0, 0, 0}, "")
	f.Add(xzFile(xzCheckNone, storedBlock("<metadata/>", 40)), "r/")
	f.Add([]byte(compress(f, "<metadata><package><name>"+strings.Repeat("<![CDATA[a]]>", 80_000)+"</name></package></metadata>", "zst")), "")
	const budget = 1 << 14
	f.Fuzz(func(t *testing.T, b []byte, root string) {
		var (
			tb      table
			cost    int64
			leftOut int
			err     error
		)
		if n := allocated(func() { tb, cost, leftOut, err = parsePrimary(bytes.NewReader(b), root, 0, budget) }); n > fuzzAllocCeiling(len(b), textBound(budget)) {
			t.Fatalf("%d bytes allocated for %d bytes of input", n, len(b))
		}
		if err != nil {
			return
		}
		if cost < 0 || leftOut < 0 {
			t.Fatalf("cost %d, left out %d", cost, leftOut)
		}
		for p, e := range tb.pkgs {
			if strings.HasPrefix(p, "../") || p == ".." || strings.HasPrefix(p, "/") || e.sum.hex == "" {
				t.Fatalf("%q: %+v", p, e)
			}
		}
	})
}
