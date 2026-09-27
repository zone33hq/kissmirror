package rpm

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"hash/crc32"
	"hash/crc64"
	"html"
	"path"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"
)

// ---- RPM repositories, built in Go ----
//
// The format never reads a package file (rpm spec §2): a test package is a
// few bytes that stand for one, and what is under test is the metadata:
// primary.xml as createrepo_c writes it, compressed with gzip, xz or zstd,
// and a repomd.xml naming it by sha256 under a content-addressed name, as
// every preset publishes them (checked on 2026-09-26). Amazon Linux's
// layout, whose packages climb out of their root to a blobstore, is built
// by the same helpers.

// rpmPkg describes a test package.
type rpmPkg struct {
	name, version, release, arch string
	body                         string // the file's bytes
}

func (p rpmPkg) file() string {
	return p.name + "-" + p.version + "-" + p.release + "." + p.arch + ".rpm"
}

func (p rpmPkg) sha256() string { return hexSum(p.body) }

func hexSum(b string) string {
	s := sha256.Sum256([]byte(b))
	return hex.EncodeToString(s[:])
}

// primaryOpts shape a test primary index.
type primaryOpts struct {
	// href maps a package to its location; the default is
	// Packages/<first letter>/<file>, as the RHEL family lays it out.
	href func(rpmPkg) string
	// extra is XML appended inside <metadata>, raw.
	extra string
}

func defaultHref(p rpmPkg) string { return "Packages/" + p.name[:1] + "/" + p.file() }

// primaryXML writes a primary.xml listing the packages, with the elements
// and namespaces createrepo_c writes, a description and requirements the
// reader must read past.
func primaryXML(o primaryOpts, pkgs ...rpmPkg) string {
	href := o.href
	if href == nil {
		href = defaultHref
	}
	var b strings.Builder
	fmt.Fprintf(&b, "<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<metadata xmlns=\"http://linux.duke.edu/metadata/common\" xmlns:rpm=\"http://linux.duke.edu/metadata/rpm\" packages=\"%d\">\n", len(pkgs))
	for _, p := range pkgs {
		fmt.Fprintf(&b, `<package type="rpm">
  <name>%s</name>
  <arch>%s</arch>
  <version epoch="0" ver="%s" rel="%s"/>
  <checksum type="sha256" pkgid="YES">%s</checksum>
  <summary>the %s test package</summary>
  <description>A package &amp; its &lt;description&gt;, on
two lines.</description>
  <packager>KissMirror</packager>
  <url>https://example.org</url>
  <time file="1758844800" build="1758844800"/>
  <size package="%d" installed="%d" archive="%d"/>
  <location href="%s"/>
  <format>
    <rpm:license>MIT</rpm:license>
    <rpm:sourcerpm>%s-%s-%s.src.rpm</rpm:sourcerpm>
    <rpm:header-range start="4504" end="6541"/>
    <rpm:provides>
      <rpm:entry name="%s" flags="EQ" epoch="0" ver="%s" rel="%s"/>
    </rpm:provides>
    <rpm:requires>
      <rpm:entry name="libc.so.6()(64bit)"/>
    </rpm:requires>
    <file>/usr/bin/%s</file>
  </format>
</package>
`, p.name, p.arch, p.version, p.release, p.sha256(), p.name, len(p.body), len(p.body), len(p.body),
			html.EscapeString(href(p)), p.name, p.version, p.release, p.name, p.version, p.release, p.name)
	}
	b.WriteString(o.extra)
	b.WriteString("</metadata>\n")
	return b.String()
}

// compress compresses a text as createrepo_c's --general-compress-type
// does: "gz", "xz", "zst", or "" for none.
func compress(t testing.TB, text, how string) string {
	t.Helper()
	var b bytes.Buffer
	switch how {
	case "gz":
		w := gzip.NewWriter(&b)
		w.Write([]byte(text))
		w.Close()
	case "xz":
		return string(xzFile(xzCheckCRC64, storedBlock(text, 22)))
	case "zst":
		w, err := zstd.NewWriter(&b, zstd.WithEncoderConcurrency(1))
		if err != nil {
			t.Fatal(err)
		}
		w.Write([]byte(text))
		w.Close()
	case "":
		return text
	default:
		t.Fatalf("compression %q", how)
	}
	return b.String()
}

// ext is the file name extension of a compression.
func ext(how string) string {
	if how == "" {
		return ""
	}
	return "." + how
}

// dataFile is one <data> entry of a test repomd.xml: its type, its location
// and its bytes (whose sha256 it is given); a checksum type other than
// sha256 and a raw checksum value may be forced.
type dataFile struct {
	typ, href, body string
	sumType, sum    string
	base            string // an xml:base on its location
}

// repomdXML writes a repomd.xml naming the files, as createrepo_c does.
func repomdXML(revision string, files ...dataFile) string {
	var b strings.Builder
	fmt.Fprintf(&b, "<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<repomd xmlns=\"http://linux.duke.edu/metadata/repo\" xmlns:rpm=\"http://linux.duke.edu/metadata/rpm\">\n  <revision>%s</revision>\n", revision)
	for _, f := range files {
		st, s := f.sumType, f.sum
		if st == "" {
			st = "sha256"
		}
		if s == "" {
			s = hexSum(f.body)
		}
		base := ""
		if f.base != "" {
			base = ` xml:base="` + f.base + `"`
		}
		fmt.Fprintf(&b, "  <data type=%q>\n    <checksum type=%q>%s</checksum>\n    <open-checksum type=\"sha256\">%s</open-checksum>\n    <location%s href=%q/>\n    <timestamp>1758844800</timestamp>\n    <size>%d</size>\n  </data>\n",
			f.typ, st, s, hexSum(f.body+"open"), base, f.href, len(f.body))
	}
	b.WriteString("</repomd>\n")
	return b.String()
}

// repoTree is one repository as an upstream publishes it under a root.
type repoTree struct {
	root string // "9/BaseOS/x86_64/os/", "" at the repo's root
	pkgs []rpmPkg
	// comp is the compression of the index files: "gz" by default.
	comp string
	// href places the packages; nil is Packages/<letter>/<file>.
	href func(rpmPkg) string
	// plainNames names the index files without their checksum, as Amazon
	// Linux does (repodata/primary.xml.gz).
	plainNames bool
	// unlisted are published without an entry in the index.
	unlisted []rpmPkg
	// sumType is the checksum type repomd.xml gives the index files:
	// sha256 by default.
	sumType string
}

// built is what publish put on the upstream: the repomd.xml and the paths
// of its index files, below the repo.
type built struct {
	repomd           string
	primary, others  string // paths of the primary index and of the other index
	primaryBody      string
	primarySum       string
	primaryHrefBelow string // the primary's href relative to the root
}

// indexName is where an index file lives below the root.
func (d repoTree) indexName(typ, body string) string {
	name := typ + ".xml" + ext(d.comp)
	if d.plainNames {
		return "repodata/" + name
	}
	return "repodata/" + hexSum(body) + "-" + name
}

// publish puts a repository on an upstream: every package file, its index
// files and its repomd.xml. A file already there is kept, as an upstream
// keeps the files of the generation before.
func (u *fakeUpstream) publish(t testing.TB, d repoTree) built {
	t.Helper()
	if d.comp == "" {
		d.comp = "gz"
	}
	href := d.href
	if href == nil {
		href = defaultHref
	}
	for _, p := range append(append([]rpmPkg(nil), d.pkgs...), d.unlisted...) {
		u.put(path.Join(d.root, href(p)), p.body)
	}
	primary := compress(t, primaryXML(primaryOpts{href: href}, d.pkgs...), d.comp)
	other := compress(t, "<otherdata packages=\"0\"/>\n", d.comp)
	pn, on := d.indexName("primary", primary), d.indexName("other", other)
	u.put(d.root+pn, primary)
	u.put(d.root+on, other)
	entry := func(typ, href, body string) dataFile {
		f := dataFile{typ: typ, href: href, body: body, sumType: d.sumType}
		if d.sumType != "" {
			h := newHash(d.sumType)
			h.Write([]byte(body))
			f.sum = hex.EncodeToString(h.Sum(nil))
		}
		return f
	}
	repomd := repomdXML(fmt.Sprint(len(d.pkgs)), entry("primary", pn, primary), entry("other", on, other))
	u.put(d.root+repomdRel, repomd)
	return built{repomd: repomd, primary: d.root + pn, others: d.root + on, primaryBody: primary, primarySum: hexSum(primary), primaryHrefBelow: pn}
}

// ---- xz files, built by hand as apt's tests build them ----
//
// An LZMA2 stream of uncompressed chunks is valid xz, so that no xz writer
// is a dependency of the module (internal/format/apt/archive_test.go).

type xzBlock struct {
	dictCode byte
	data     []byte
	text     string
}

// storedBlock holds a text as uncompressed LZMA2 chunks of at most 64 KiB,
// the first of which resets the dictionary.
func storedBlock(text string, dictCode byte) xzBlock {
	var data []byte
	control := byte(1)
	for rest := text; len(rest) > 0; control = 2 {
		n := min(len(rest), 1<<16)
		data = append(data, control, byte((n-1)>>8), byte(n-1))
		data = append(data, rest[:n]...)
		rest = rest[n:]
	}
	return xzBlock{dictCode: dictCode, data: append(data, 0), text: text}
}

const (
	xzCheckNone  = 0
	xzCheckCRC64 = 4
)

// xzFile builds one xz stream of the blocks given. Only the CRC64 and no
// check are written.
func xzFile(check byte, blocks ...xzBlock) []byte {
	le32 := func(v uint32) []byte { return binary.LittleEndian.AppendUint32(nil, v) }
	pad := func(b []byte) []byte {
		for len(b)%4 != 0 {
			b = append(b, 0)
		}
		return b
	}
	flags := []byte{0, check}
	out := append([]byte("\xfd7zXZ\x00"), flags...)
	out = append(out, le32(crc32.ChecksumIEEE(flags))...)
	index := []byte{0}
	index = binary.AppendUvarint(index, uint64(len(blocks)))
	for _, b := range blocks {
		header := []byte{0, 0, 0x21, 1, b.dictCode}
		for (len(header)+4)%4 != 0 {
			header = append(header, 0)
		}
		header[0] = byte((len(header)+4)/4 - 1)
		header = append(header, le32(crc32.ChecksumIEEE(header))...)
		var sum []byte
		if check == xzCheckCRC64 {
			sum = binary.LittleEndian.AppendUint64(nil, crc64ECMA(b.text))
		}
		index = binary.AppendUvarint(index, uint64(len(header)+len(b.data)+len(sum)))
		index = binary.AppendUvarint(index, uint64(len(b.text)))
		out = append(out, header...)
		out = append(out, pad(append([]byte(nil), b.data...))...)
		out = append(out, sum...)
	}
	index = pad(index)
	index = append(index, le32(crc32.ChecksumIEEE(index))...)
	out = append(out, index...)
	back := append(le32(uint32(len(index)/4-1)), flags...)
	out = append(out, le32(crc32.ChecksumIEEE(back))...)
	out = append(out, back...)
	return append(out, "YZ"...)
}

var crc64Table = crc64.MakeTable(crc64.ECMA)

func crc64ECMA(s string) uint64 { return crc64.Checksum([]byte(s), crc64Table) }
