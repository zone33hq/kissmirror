package rpm

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"math"

	"github.com/klauspost/compress/zstd"

	"github.com/zone33hq/kissmirror/internal/xz"
)

// The bounds of a compressed index (rpm spec §4.4 step 3).
const (
	// maxXZDict is the largest LZMA2 dictionary an xz index may declare:
	// internal/xz refuses a block that declares more before anything is
	// allocated for it (apt spec §4.4, the same ceiling). createrepo_c
	// writes 8 MiB at most.
	maxXZDict = 64 << 20
	// maxZstdWindow is the largest window a zstd frame may declare. The
	// decoder refuses a frame whose header declares more before it
	// allocates the window, and a single-segment frame whose content is
	// larger (its window is its content). createrepo_c writes 8 MiB at
	// most.
	maxZstdWindow = 64 << 20
	// maxIndexOverhead is how far the compressed bytes of an index may
	// outrun its text: an index of frames, blocks or members that decode to
	// nothing fails within this many bytes (apt spec §4.4, the same guard).
	// A real primary.xml expands several-fold.
	maxIndexOverhead = 1 << 20
	// maxTextRead is the most text one read asks the decoder for, so that
	// what the decoder consumes during a read stays well inside
	// maxIndexOverhead.
	maxTextRead = 64 << 10
)

// The magic numbers an index file opens with.
var (
	gzipMagic = []byte{0x1f, 0x8b}
	xzMagic   = []byte{0xfd, '7', 'z', 'X', 'Z', 0x00}
	zstdMagic = []byte{0x28, 0xb5, 0x2f, 0xfd}
)

var (
	// errTextBound is an index whose text is longer than its bound.
	errTextBound = errors.New("rpm: the index decompresses past its bound")
	// errOverhead is an index whose compressed bytes outrun its text.
	errOverhead = errors.New("rpm: an index whose compressed bytes outrun its text")
)

// textBound is how long the text of a primary index may be for a table of
// budget bytes (rpm spec §4.4 step 3): 64 times it, 4 GiB at the default
// rpm.index_cache, and at least 1 MiB. The spec's 16 times, apk's ratio,
// is too little for RPM, whose primary index is mostly the provides,
// requires and files the table keeps nothing of: Oracle Linux 9's
// baseos/latest primary.xml, the largest of the presets (checked on
// 2026-09-26), is 1.09 GB of text for a table of 3.6 MB, and Rocky Linux
// 9's BaseOS 237 MB for 0.5 MB. The bound is a bound on the time a read
// takes, not on memory: the text is streamed.
func textBound(budget int64) int64 {
	if budget > math.MaxInt64/64 {
		return math.MaxInt64
	}
	return max(64*budget, 1<<20)
}

// decompress returns a reader of an index's text, whichever way it is
// compressed: gzip, xz or zstd, told by the magic number the file opens
// with, since the name an upstream gives it is not what is read; anything
// else is read as it is, and the XML reader refuses it if it is not XML.
// The text is bounded at bound bytes: a byte past it fails the read with
// errTextBound. done releases the decoder.
//
// xz goes through the vendored internal/xz under maxXZDict; zstd through
// github.com/klauspost/compress/zstd, one decoder goroutine at most, and a
// window of maxZstdWindow at most (rpm spec §4.4 step 3). Both, and gzip,
// are read under the overhead guard.
func decompress(r io.Reader, bound int64) (text io.Reader, done func(), err error) {
	br := bufio.NewReader(r)
	head, _ := br.Peek(len(xzMagic))
	g := &overheadGuard{}
	g.in.g, g.in.r = g, br
	done = func() {}
	switch {
	case bytes.HasPrefix(head, gzipMagic):
		zr, err := gzip.NewReader(&g.in)
		if err != nil {
			return nil, nil, fmt.Errorf("rpm: cannot read a gzip index: %w", err)
		}
		g.text = zr
	case bytes.HasPrefix(head, xzMagic):
		xr, err := xz.NewReader(&g.in, maxXZDict)
		if err != nil {
			return nil, nil, fmt.Errorf("rpm: cannot read an xz index: %w", err)
		}
		g.text = xr
	case bytes.HasPrefix(head, zstdMagic):
		zr, err := zstd.NewReader(&g.in,
			zstd.WithDecoderConcurrency(1),
			zstd.WithDecoderLowmem(true),
			zstd.WithDecoderMaxWindow(maxZstdWindow),
			zstd.WithDecoderMaxMemory(maxZstdWindow))
		if err != nil {
			return nil, nil, fmt.Errorf("rpm: cannot read a zstd index: %w", err)
		}
		g.text, done = zr, zr.Close
	default:
		return &boundedText{r: br, left: bound}, done, nil
	}
	return &boundedText{r: g, left: bound}, done, nil
}

// overheadGuard is the text of a compressed index read under
// maxIndexOverhead: in is what the decoder reads the compressed bytes
// through, and text the decoder. It is apt's (apt spec §4.4), copied.
type overheadGuard struct {
	text      io.Reader
	in        guardedInput
	read, out int64 // compressed bytes read, text bytes produced
	tripped   bool
}

// guardedInput is the compressed input of an index, which refuses to read
// further once the bytes read outrun the text by maxIndexOverhead.
type guardedInput struct {
	g *overheadGuard
	r io.Reader
}

func (in *guardedInput) Read(p []byte) (int, error) {
	g := in.g
	if g.read > g.out+maxIndexOverhead {
		g.tripped = true
		return 0, errOverhead
	}
	n, err := in.r.Read(p)
	g.read += int64(n)
	return n, err
}

func (g *overheadGuard) Read(p []byte) (int, error) {
	if len(p) > maxTextRead {
		p = p[:maxTextRead]
	}
	n, err := g.text.Read(p)
	g.out += int64(n)
	// Whatever the decoder makes of its input's refusal, the index is
	// refused.
	if g.tripped {
		return n, errOverhead
	}
	return n, err
}

// boundedText reads text up to left bytes. Once they are read, a byte past
// them fails with errTextBound; a text that ends exactly at the bound ends
// as it would unbounded.
type boundedText struct {
	r    io.Reader
	left int64
}

func (b *boundedText) Read(p []byte) (int, error) {
	if b.left <= 0 {
		var one [1]byte
		if n, err := io.ReadFull(b.r, one[:]); n == 0 {
			return 0, err
		}
		return 0, errTextBound
	}
	if int64(len(p)) > b.left {
		p = p[:b.left]
	}
	n, err := b.r.Read(p)
	b.left -= int64(n)
	return n, err
}
