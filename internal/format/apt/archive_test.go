package apt

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/binary"
	"hash/crc32"
	"hash/crc64"
	"io"
	"strings"
)

// The helpers that build archive files in memory: the parsers' tests and
// the format's fake upstream both use them.

// clearsign wraps a text the way gpg --clearsign does, with a fake
// signature, dash-escaping the lines that start with "-".
func clearsign(text string, crlf bool) string {
	var b strings.Builder
	b.WriteString(beginSigned + "\nHash: SHA512\n\n")
	for _, line := range strings.SplitAfter(text, "\n") {
		if strings.HasPrefix(line, "-") {
			b.WriteString("- ")
		}
		b.WriteString(line)
	}
	b.WriteString(beginSignature + "\n\niHUEARYKAB0WIQRmYWtlIHNpZ25hdHVyZSBmb3IgdGVzdHMAAAA=\n=fake\n-----END PGP SIGNATURE-----\n")
	if crlf {
		return strings.ReplaceAll(b.String(), "\n", "\r\n")
	}
	return b.String()
}

func compress(text, ext string) string {
	var b bytes.Buffer
	switch ext {
	case ".gz":
		w := gzip.NewWriter(&b)
		io.WriteString(w, text)
		w.Close()
	case ".xz":
		// One block, the 8 MiB dictionary of Debian's indexes (code 22), a
		// CRC64 like xz's default; an empty text is a stream of no blocks,
		// as xz writes it.
		if text == "" {
			return string(xzFile(xzCheckCRC64))
		}
		return string(xzFile(xzCheckCRC64, storedBlock(text, 22)))
	default:
		return text
	}
	return b.String()
}

// The xz files of the tests are built by hand (the xz file format, 1.2.1),
// so that no xz writer is a dependency of the module and so that a header
// can say what no writer would. An LZMA2 stream of uncompressed chunks is
// valid xz; real compressed chunks come from fixtures made with the xz
// command.

// xzBlock is one block of an xz stream: the dictionary size code its LZMA2
// filter declares, its LZMA2 data with the end marker, and the text that
// data decodes to (for the check and the index). deltas is how many delta
// filters (distance 1, which change nothing in the data they are given
// here) come before the LZMA2 filter, at most three.
type xzBlock struct {
	dictCode byte
	data     []byte
	text     string
	deltas   int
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

// The check IDs of the stream flags.
const (
	xzCheckNone   = 0
	xzCheckCRC32  = 1
	xzCheckCRC64  = 4
	xzCheckSHA256 = 10
)

// xzCheck is a block's check of its text.
func xzCheck(id byte, text string) []byte {
	switch id {
	case xzCheckCRC32:
		return binary.LittleEndian.AppendUint32(nil, crc32.ChecksumIEEE([]byte(text)))
	case xzCheckCRC64:
		return binary.LittleEndian.AppendUint64(nil, crc64.Checksum([]byte(text), crc64.MakeTable(crc64.ECMA)))
	case xzCheckSHA256:
		s := sha256.Sum256([]byte(text))
		return s[:]
	}
	return nil
}

// xzFile builds one xz stream of the blocks given, each checked with check.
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
		header := []byte{0, byte(b.deltas)}
		for range b.deltas {
			header = append(header, 0x03, 1, 0)
		}
		header = append(header, 0x21, 1, b.dictCode)
		for (len(header)+4)%4 != 0 {
			header = append(header, 0)
		}
		header[0] = byte((len(header)+4)/4 - 1)
		header = append(header, le32(crc32.ChecksumIEEE(header))...)
		sum := xzCheck(check, b.text)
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

// xzStream is one stream of one stored block per text, each declaring the
// dictionary size code given; no check.
func xzStream(texts []string, dictCodes []byte) []byte {
	blocks := make([]xzBlock, len(texts))
	for i, text := range texts {
		blocks[i] = storedBlock(text, dictCodes[i])
	}
	return xzFile(xzCheckNone, blocks...)
}

// deltaBlocks is one stream of k empty blocks, each with three delta filters
// before its LZMA2 (the re-review's probe): 26 bytes a block, its index
// entry included, that decode to nothing (upstream xi2/xz kept a delta
// filter's state for each filter of each block for as long as the stream
// lasted; internal/xz reuses them).
func deltaBlocks(k int) []byte {
	blocks := make([]xzBlock, k)
	for i := range blocks {
		blocks[i] = storedBlock("", 0)
		blocks[i].deltas = 3
	}
	return xzFile(xzCheckNone, blocks...)
}
