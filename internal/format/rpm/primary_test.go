package rpm

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"errors"
	"io"
	"runtime"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"
)

// The primary reader takes the index compressed with gzip, xz or zstd, or
// not at all, whatever its name says (rpm spec §4.4 step 2): the table maps
// each package's path below the repo to its name and checksum.
func TestPrimaryCompressions(t *testing.T) {
	text := primaryXML(primaryOpts{}, helloR1, dataPkg)
	for _, how := range []string{"gz", "xz", "zst", ""} {
		tb, cost, leftOut, err := parsePrimary(strings.NewReader(compress(t, text, how)), baseOS, 0, 1<<20)
		if err != nil || leftOut != 0 || len(tb.pkgs) != 2 || cost <= 0 {
			t.Fatalf("%q: %v, %d left out, %d entries, cost %d", how, err, leftOut, len(tb.pkgs), cost)
		}
		e := tb.pkgs[baseOS+"Packages/k/"+helloR1.file()]
		if e.name != "km-hello" || e.sum != (checksum{algoSHA256, helloR1.sha256()}) {
			t.Errorf("%q: %+v", how, e)
		}
	}
}

// A location resolves against the root, ".." included, as Amazon Linux's
// climb to its blobstore; one that leaves the repo's path space, is
// absolute, carries a scheme or xml:base, or cannot be a key is left out
// and counted; so is a package with no checksum of a type the format
// verifies with (rpm spec §4.4 step 2).
func TestPrimaryLocations(t *testing.T) {
	const root = "al2023/core/guids/abc/x86_64/"
	blob := func(p rpmPkg) string { return "../../../../blobstore/" + p.sha256() + "/" + p.file() }
	extra := `<package type="rpm"><name>based</name><checksum type="sha256">` + hexSum("b") + `</checksum><location xml:base="https://elsewhere/" href="b.rpm"/></package>
<package type="rpm"><name>up</name><checksum type="sha256">` + hexSum("u") + `</checksum><location href="../../../../../../u.rpm"/></package>
<package type="rpm"><name>abs</name><checksum type="sha256">` + hexSum("a") + `</checksum><location href="/a.rpm"/></package>
<package type="rpm"><name>url</name><checksum type="sha256">` + hexSum("w") + `</checksum><location href="https://x/w.rpm"/></package>
<package type="rpm"><name>ctl</name><checksum type="sha256">` + hexSum("c") + `</checksum><location href="c\\d.rpm"/></package>
<package type="rpm"><name>md5</name><checksum type="md5">` + strings.Repeat("0", 32) + `</checksum><location href="m.rpm"/></package>
<package type="rpm"><name>nosum</name><location href="n.rpm"/></package>
<package type="rpm"><name>noloc</name><checksum type="sha256">` + hexSum("n") + `</checksum></package>
<package type="rpm"><name>sha1</name><checksum type="sha">` + strings.Repeat("A", 40) + `</checksum><location href="./Packages/../s.rpm"/></package>
`
	tb, _, leftOut, err := parsePrimary(strings.NewReader(primaryXML(primaryOpts{href: blob, extra: extra}, helloR1, dataPkg)), root, 0, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if leftOut != 8 || len(tb.pkgs) != 3 {
		t.Fatalf("%d left out, %v", leftOut, tb.pkgs)
	}
	for p, want := range map[string]pkgEntry{
		"al2023/blobstore/" + helloR1.sha256() + "/" + helloR1.file(): {"km-hello", checksum{algoSHA256, helloR1.sha256()}},
		"al2023/blobstore/" + dataPkg.sha256() + "/" + dataPkg.file(): {"km-data", checksum{algoSHA256, dataPkg.sha256()}},
		root + "s.rpm": {"sha1", checksum{algoSHA1, strings.Repeat("a", 40)}},
	} {
		if tb.pkgs[p] != want {
			t.Errorf("%s: %+v, want %+v", p, tb.pkgs[p], want)
		}
	}
	// At the repo's own root, a location may not climb at all.
	tb, _, leftOut, _ = parsePrimary(strings.NewReader(primaryXML(primaryOpts{href: func(p rpmPkg) string { return "../" + p.file() }}, helloR1)), "", 0, 1<<20)
	if leftOut != 1 || len(tb.pkgs) != 0 {
		t.Errorf("above the repo's root: %d left out, %v", leftOut, tb.pkgs)
	}
}

// The budget: entries are added while the table costs no more than it,
// and the read stops at the first one past it (rpm spec §4.4 step 3).
func TestPrimaryBudget(t *testing.T) {
	var pkgs []rpmPkg
	for i := range 50 {
		pkgs = append(pkgs, rpmPkg{name: "p" + strings.Repeat("x", i), version: "1", release: "1", arch: "noarch", body: "b"})
	}
	text := primaryXML(primaryOpts{}, pkgs...)
	whole, cost, _, err := parsePrimary(strings.NewReader(text), "", 0, 1<<20)
	if err != nil || len(whole.pkgs) != 50 {
		t.Fatal(err)
	}
	cut, got, _, err := parsePrimary(strings.NewReader(text), "", 0, cost/2)
	if err != nil || got <= cost/2 || len(cut.pkgs) >= 50 || len(cut.pkgs) == 0 {
		t.Errorf("a budget of half: %v, cost %d of %d, %d entries", err, got, cost, len(cut.pkgs))
	}
}

// The bounds of §4.4 step 3, each proved: the text, a token, the nesting
// depth, the xz dictionary, the zstd window, and compressed bytes that
// decode to nothing. Each is refused, not read.
func TestPrimaryBounds(t *testing.T) {
	// Text past 64 times the budget (1 MiB at least) before any package.
	long := "<metadata>" + strings.Repeat("<x/>", 300_000) + "</metadata>"
	deep := "<metadata>" + strings.Repeat("<package>", maxDepth) + strings.Repeat("</package>", maxDepth) + "</metadata>"
	token := primaryXML(primaryOpts{extra: "<package><description>" + strings.Repeat("d", maxToken+1) + "</description></package>"})
	attr := primaryXML(primaryOpts{extra: `<package><location href="` + strings.Repeat("a", maxToken) + `"/></package>`})
	var member bytes.Buffer
	gzip.NewWriter(&member).Close()
	empty := strings.Repeat(member.String(), 3*maxIndexOverhead/member.Len())
	for name, c := range map[string]struct {
		body string
		want error
	}{
		"text":            {compress(t, long, "gz"), errTextBound},
		"plain text":      {long, errTextBound},
		"depth":           {compress(t, deep, "zst"), errDepth},
		"token":           {compress(t, token, "xz"), errToken},
		"attribute":       {compress(t, attr, "gz"), errToken},
		"empty members":   {empty, errOverhead},
		"xz dictionary":   {string(xzFile(xzCheckNone, storedBlock("<metadata/>", 40))), nil},
		"not XML":         {compress(t, "hello", "gz"), nil},
		"not a primary":   {compress(t, "<repomd/>", "gz"), nil},
		"cut":             {compress(t, "<metadata><package>", "zst"), nil},
		"unknown entity":  {"<metadata><package><name>&x;</name></package></metadata>", nil},
		"corrupt gzip":    {compress(t, primaryXML(primaryOpts{}, helloR1), "gz")[:40], nil},
		"not compression": {"\x28\xb5\x2f\xfd garbage", nil},
	} {
		_, _, _, err := parsePrimary(strings.NewReader(c.body), "", 0, 1024)
		if err == nil || (c.want != nil && !errors.Is(err, c.want)) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}
	// A text of exactly its bound reads.
	ok := "<metadata>" + strings.Repeat(" <x/>", (1<<20-len("<metadata></metadata>"))/5)
	ok += strings.Repeat(" ", 1<<20-len(ok)-len("</metadata>")) + "</metadata>"
	if _, _, _, err := parsePrimary(strings.NewReader(compress(t, ok, "gz")), "", 0, 1024); len(ok) != 1<<20 || err != nil {
		t.Errorf("a text of exactly 1 MiB (%d): %v", len(ok), err)
	}
}

// A zstd frame declaring a window past 64 MiB is refused before any
// allocation (rpm spec §4.4 step 3), and so is a single-segment frame whose
// content, its window, is larger.
func TestZstdWindowRefused(t *testing.T) {
	// A frame header with no content size, not single segment, and a
	// window descriptor of 2^(10+17) = 128 MiB, then a raw block.
	large := append([]byte{0x28, 0xb5, 0x2f, 0xfd, 0x00, 17 << 3}, rawBlock("<metadata/>")...)
	// Single segment, an 8-byte content size of 1 GiB.
	single := append([]byte{0x28, 0xb5, 0x2f, 0xfd, 0xe0}, binary.LittleEndian.AppendUint64(nil, 1<<30)...)
	single = append(single, rawBlock("<metadata/>")...)
	// A window of exactly 64 MiB reads.
	ok := append([]byte{0x28, 0xb5, 0x2f, 0xfd, 0x00, 16 << 3}, rawBlock("<metadata/>")...)
	for name, frame := range map[string][]byte{"128 MiB window": large, "1 GiB single segment": single} {
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		text, done, err := decompress(bytes.NewReader(frame), 1<<30)
		if err == nil {
			_, err = io.Copy(io.Discard, text)
			done()
		}
		runtime.ReadMemStats(&after)
		if !errors.Is(err, zstd.ErrWindowSizeExceeded) && !errors.Is(err, zstd.ErrDecoderSizeExceeded) {
			t.Errorf("%s: %v", name, err)
		}
		if n := after.TotalAlloc - before.TotalAlloc; n > 8<<20 {
			t.Errorf("%s: %d bytes allocated before the refusal", name, n)
		}
	}
	text, done, err := decompress(bytes.NewReader(ok), 1<<30)
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	if b, err := io.ReadAll(text); err != nil || string(b) != "<metadata/>" {
		t.Errorf("a 64 MiB window: %q, %v", b, err)
	}
}

// rawBlock is one last zstd block that holds text as it is.
func rawBlock(text string) []byte {
	h := uint32(len(text))<<3 | 1 // Last_Block, Block_Type raw
	return append([]byte{byte(h), byte(h >> 8), byte(h >> 16)}, text...)
}

// The token bound follows XML's token boundaries (rpm spec §4.4 step 3): a
// '>' inside a quoted attribute, a comment, a CDATA section, a processing
// instruction does not end the markup early, and a long one of each is
// refused; the same markup of a legal length passes. A directive is refused
// whatever its length (TestDirectiveRefused).
func TestTokenBound(t *testing.T) {
	long := strings.Repeat("y", maxToken)
	for _, c := range []struct {
		name, text string
		ok         bool
	}{
		{"short of everything", `<?xml version="1.0"?><!-- c > d --><m a="x>y"><![CDATA[ a > b ]]>text</m>`, true},
		{"attribute past a quoted >", `<m a="x>` + long + `"/>`, false},
		{"comment", `<m><!-- > -` + long + ` --></m>`, false},
		{"CDATA", `<m><![CDATA[ ]> ` + long + `]]></m>`, false},
		{"processing instruction", `<?pi > ` + long + `?><m/>`, false},
		{"directive", `<!DOCTYPE m><m/>`, false},
		{"text", `<m>` + long + `x</m>`, false},
		{"many short tokens", "<m>" + strings.Repeat(`<a b="c>d"/>text<!--c--><![CDATA[x]]>`, 3000) + "</m>", true},
	} {
		for _, chunk := range []int{1, 7, 4096} {
			tb := &tokenBound{r: &chunked{s: c.text, n: chunk}}
			_, err := io.Copy(io.Discard, tb)
			if (err == nil) != c.ok || (err != nil && !errors.Is(err, errToken) && !errors.Is(err, errDirective)) {
				t.Errorf("%s (chunks of %d): %v", c.name, chunk, err)
			}
		}
	}
}

// chunked reads a string n bytes at a time.
type chunked struct {
	s string
	n int
}

func (c *chunked) Read(p []byte) (int, error) {
	if c.s == "" {
		return 0, io.EOF
	}
	n := copy(p[:min(len(p), c.n)], c.s)
	c.s = c.s[n:]
	return n, nil
}

// The content of <format> is not handed to the XML reader (skipFormat):
// the table is the same with it and without it, a token longer than the
// bound inside it costs nothing, and a </format> cut across reads still
// ends it.
func TestFormatSkipped(t *testing.T) {
	text := primaryXML(primaryOpts{}, helloR1, dataPkg)
	long := strings.Replace(text, "<file>/usr/bin/km-hello</file>", "<file>"+strings.Repeat("f", 2*maxToken)+"</file>", 1)
	want, _, _, err := parsePrimary(strings.NewReader(strings.ReplaceAll(text, "<format>", "<format >")), baseOS, 0, 1<<20)
	if err != nil || len(want.pkgs) != 2 {
		t.Fatalf("not skipped: %v %v", want, err)
	}
	for _, chunk := range []int{1, 5, 9, 4096} {
		for _, body := range []string{text, long} {
			tb, _, _, err := parsePrimary(&chunked{s: body, n: chunk}, baseOS, 0, 1<<20)
			if err != nil || len(tb.pkgs) != 2 || tb.pkgs[pkgPath(g1(), helloR1)] != want.pkgs[pkgPath(g1(), helloR1)] {
				t.Errorf("chunks of %d: %v, %v", chunk, tb.pkgs, err)
			}
		}
	}
	// What the XML reader is given.
	var b strings.Builder
	io.Copy(&b, &tokenBound{r: &chunked{s: "<m><format><a>&x;</a></form</format><b/></m>", n: 3}, skipFormat: true})
	if b.String() != "<m><format></format><b/></m>" {
		t.Errorf("handed over %q", b.String())
	}
	// Outside a primary index nothing is skipped.
	b.Reset()
	io.Copy(&b, &tokenBound{r: strings.NewReader("<m><format><a/></format></m>")})
	if b.String() != "<m><format><a/></format></m>" {
		t.Errorf("handed over %q", b.String())
	}
}

// allocated is how many bytes f allocates, counted by the runtime: what the
// memory tests and the fuzz targets bound a read with. A goroutine that runs
// meanwhile counts too, so the bounds leave room for the runtime's own.
func allocated(f func()) uint64 {
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	f()
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc
}

// pattern reads a head, then body again and again up to n bytes in all:
// a large text that is never held in memory whole.
type pattern struct {
	head, body string
	n, off     int64
}

func (p *pattern) Read(b []byte) (int, error) {
	if p.off >= p.n {
		return 0, io.EOF
	}
	b = b[:min(int64(len(b)), p.n-p.off)]
	for i := range b {
		o := p.off + int64(i)
		if o < int64(len(p.head)) {
			b[i] = p.head[o]
		} else {
			b[i] = p.body[(o-int64(len(p.head)))%int64(len(p.body))]
		}
	}
	p.off += int64(len(b))
	return len(b), nil
}

// A directive is refused whole, in either reader (rpm spec §4.4 step 3):
// createrepo_c never writes one, and encoding/xml reads a comment inside
// one as part of it, which the token bound cannot follow. A DOCTYPE with a
// comment inside, then text split by empty comments, would otherwise be
// held by encoding/xml as one directive token up to the text bound.
func TestDirectiveRefused(t *testing.T) {
	chunk := strings.Repeat("a", maxToken-16) + "<!---->"
	var err error
	n := allocated(func() {
		_, _, _, err = parsePrimary(&pattern{head: "<!DOCTYPE a [<!-- >> -->", body: chunk, n: 64 << 20}, "", 0, 1<<20)
	})
	if !errors.Is(err, errDirective) {
		t.Errorf("a DOCTYPE with a comment inside: %v", err)
	}
	if n > 4<<20 {
		t.Errorf("%d bytes allocated before the refusal", n)
	}
	for _, text := range []string{
		`<!DOCTYPE metadata><metadata/>`,
		`<metadata><!ENTITY a "b"></metadata>`,
		`<metadata><!x></metadata>`,
	} {
		if _, _, _, err := parsePrimary(strings.NewReader(text), "", 0, 1<<20); !errors.Is(err, errDirective) {
			t.Errorf("%s: %v", text, err)
		}
	}
	if _, _, _, err := parseRepomd(strings.NewReader(`<!DOCTYPE repomd [<!-- > -->]><repomd/>`)); !errors.Is(err, errDirective) {
		t.Errorf("repomd.xml: %v", err)
	}
}

// The text of each field a reader keeps is bounded at maxField (rpm spec
// §4.4 step 3): encoding/xml hands over one token per CDATA section, and
// one per run of text between comments, so a <name> of many short sections
// would otherwise grow up to the text bound, copied whole at each one. A
// package, or a repomd.xml entry, whose field is longer is left out and
// counted; the others are read.
func TestFieldBound(t *testing.T) {
	ok := primaryXML(primaryOpts{}, helloR1, dataPkg)
	for _, split := range []string{"<![CDATA[aaaaaaaaaaaaaaaa]]>", "aaaaaaaaaaaaaaaa<!---->"} {
		many := strings.Repeat(split, (512<<10)/len(split))
		for field, text := range map[string]string{
			"name":     strings.Replace(ok, "<name>km-hello", "<name>"+many+"km-hello", 1),
			"checksum": strings.Replace(ok, `pkgid="YES">`, `pkgid="YES">`+strings.ReplaceAll(many, "a", " "), 1),
		} {
			var tb table
			var leftOut int
			var err error
			n := allocated(func() { tb, _, leftOut, err = parsePrimary(strings.NewReader(text), baseOS, 0, 1<<20) })
			if err != nil || leftOut != 1 || len(tb.pkgs) != 1 {
				t.Errorf("%s of %q sections: %d kept, %d left out, %v", field, split, len(tb.pkgs), leftOut, err)
			}
			if n > 16<<20 {
				t.Errorf("%s of %q sections: %d bytes allocated", field, split, n)
			}
		}
	}
	long := strings.Repeat("a", maxField+1)
	text := primaryXML(primaryOpts{href: func(p rpmPkg) string { return long + "/" + p.file() }}, helloR1)
	if tb, _, leftOut, err := parsePrimary(strings.NewReader(text), baseOS, 0, 1<<20); err != nil || leftOut != 1 || len(tb.pkgs) != 0 {
		t.Errorf("a location of %d bytes: %d kept, %d left out, %v", len(long), len(tb.pkgs), leftOut, err)
	}
	// repomd.xml: the checksum, the size and the location.
	for _, spoil := range []func(string) string{
		func(s string) string {
			return strings.Replace(s, "<checksum type=\"sha256\">", "<checksum type=\"sha256\">"+strings.Repeat(" <!---->", maxField), 1)
		},
		func(s string) string {
			return strings.Replace(s, "<size>", "<size>"+strings.Repeat("<![CDATA[0]]>", maxField), 1)
		},
		func(s string) string { return strings.Replace(s, `href="repodata/`, `href="repodata/`+long, 1) },
	} {
		text := spoil(repomdXML("1", dataFile{typ: "primary", href: "repodata/p.xml.gz", body: "p"}, dataFile{typ: "filelists", href: "repodata/f.xml.gz", body: "f"}))
		tb, _, skipped, err := parseRepomd(strings.NewReader(text))
		if err != nil || skipped != 1 || len(tb.data) != 1 {
			t.Errorf("%.120s: %d kept, %d skipped, %v", text, len(tb.data), skipped, err)
		}
	}
}
