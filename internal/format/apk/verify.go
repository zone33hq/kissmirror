package apk

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"strings"
)

// maxMemberInflated bounds the inflation of a signature or control member
// (apk spec §4.5): a control part is a few KB, and a member that inflates
// past this is not one.
const maxMemberInflated = 1 << 20

// maxHead bounds the bytes held while the signature and control members are
// looked for: two members inflated to maxMemberInflated each, with room for
// gzip's headers and stored blocks. A file whose control member has not
// ended by then fails.
const maxHead = 4 << 20

// firstTry is how many bytes the verifier waits for before it first looks
// for the end of the control member, and the least it waits for more after
// a look found it cut: an Alpine package's signature and control members
// take about 2 KB, a Wolfi package's control member one to eight.
const firstTry = 4 << 10

// maxSignatures bounds the signature members before the control member:
// abuild-sign prepends one per key, and a package signed by more keys than
// this is not one. Without the bound, a head of thousands of empty members
// would be inflated again at every look.
const maxSignatures = 8

// verifierName is what the sidecar records as verified (apk spec §4.5).
const verifierName = "apk"

// errMore is what splitHead returns while the bytes it was given end inside
// the signature or the control member: the next look needs more of them.
var errMore = errors.New("apk: the control member has not ended yet")

// verifier checks one package file against the entry of the index that
// listed it (apk spec §4.5, §6), fed the bytes in order by the fill.
//
// An apk v2 package file is a concatenation of gzip members: a signature
// member, the control member (.PKGINFO and the scripts), and the data
// member. The index's Q1 is the SHA-1 of the control member's compressed
// bytes, and .PKGINFO's datahash the sha256 of the data member's compressed
// bytes. Wolfi publishes its packages unsigned, with no signature member
// (checked on packages.wolfi.dev on 2026-09-25): the signature member is
// optional, and is told from the control member by its tar's .SIGN. entry.
//
// The verifier holds the bytes until the control member has ended: the
// signature and control members (a few KB), and then keeps nothing: every
// byte after them goes to a sha256 without being inflated. It looks for the
// control member's end each time what it holds has doubled, so that a fill
// that writes a byte at a time costs a linear amount of inflation, not a
// quadratic one.
//
// The data member's end is never looked for: with a datahash, its sha256
// covers every byte after the control member, so a fourth member or
// trailing bytes fail it. A package with no datahash (before apk-tools 2.4)
// is checked on its size and Q1 alone, trailing bytes included.
type verifier struct {
	size int64    // S, the file's size in bytes
	sum  [20]byte // Q1, the SHA-1 of the control member

	n    int64  // bytes written
	head []byte // the bytes held until the control member has ended; nil after
	next int    // how much head must hold before the next look
	err  error  // the first failure: every later call returns it

	found    bool      // the control member has ended, and data counts the rest
	datahash []byte    // from .PKGINFO; nil when it has none
	data     hash.Hash // the sha256 of every byte after the control member
	dataN    int64     // how many
	magic    []byte    // the first two of them, which must open a gzip member
}

// newVerifier returns the verifier of one index entry.
func newVerifier(size int64, sum [20]byte) *verifier {
	return &verifier{size: size, sum: sum, next: firstTry}
}

// Name is what the sidecar's Verified records.
func (v *verifier) Name() string { return verifierName }

// Write takes the next bytes of the file. It fails as soon as the file is
// known bad (longer than the index says, a control member that does not
// inflate or does not match Q1), and the fill stops there, as it does for a
// failed Verify.
func (v *verifier) Write(p []byte) (int, error) {
	if v.err != nil {
		return 0, v.err
	}
	v.n += int64(len(p))
	if v.n > v.size {
		v.err = fmt.Errorf("apk: the file is longer than the %d bytes the index gives", v.size)
		return 0, v.err
	}
	if v.found {
		v.feed(p)
		return len(p), nil
	}
	v.head = append(v.head, p...)
	if len(v.head) >= v.next || len(v.head) >= maxHead || v.n == v.size {
		if err := v.look(); err != nil && !errors.Is(err, errMore) {
			v.err = err
			return 0, err
		}
	}
	return len(p), nil
}

// look looks for the end of the control member in what is held. Once found,
// the control member is checked against Q1 and the bytes after it go to the
// data hash.
func (v *verifier) look() error {
	h, err := splitHead(v.head)
	switch {
	case errors.Is(err, errMore) && len(v.head) >= maxHead:
		return fmt.Errorf("apk: no control member ends in the first %d bytes", maxHead)
	case errors.Is(err, errMore):
		v.next = len(v.head) + max(len(v.head), firstTry)
		return err
	case err != nil:
		return err
	}
	if sha1.Sum(v.head[h.control:h.end]) != v.sum {
		return errors.New("apk: the control member does not match the index's checksum (Q1)")
	}
	v.found, v.datahash, v.data = true, h.datahash, sha256.New()
	rest := v.head[h.end:]
	v.head = nil
	v.feed(rest)
	return nil
}

// feed hashes bytes of the data member.
func (v *verifier) feed(p []byte) {
	if len(v.magic) < 2 {
		v.magic = append(v.magic, p[:min(len(p), 2-len(v.magic))]...)
	}
	v.data.Write(p)
	v.dataN += int64(len(p))
}

// Verify is called once the fill has written the last byte.
func (v *verifier) Verify() error {
	if v.err != nil {
		return v.err
	}
	if !v.found {
		if err := v.look(); err != nil {
			if errors.Is(err, errMore) {
				err = errors.New("apk: the file ends before its control member does")
			}
			v.err = err
			return err
		}
	}
	switch {
	case v.n != v.size:
		v.err = fmt.Errorf("apk: the file is %d bytes, the index gives %d", v.n, v.size)
	case v.dataN == 0:
		v.err = errors.New("apk: the file has no data member after its control member")
	case !bytes.Equal(v.magic, []byte{0x1f, 0x8b}):
		v.err = errors.New("apk: what follows the control member is not a gzip member")
	case v.datahash != nil && !bytes.Equal(v.data.Sum(nil), v.datahash):
		v.err = errors.New("apk: the data member does not match the datahash of .PKGINFO")
	}
	return v.err
}

// head is where the members before the data are in a file's first bytes:
// the control member is b[control:end], and the data member starts at end.
type head struct {
	control, end int
	datahash     []byte // nil when .PKGINFO has none
}

// splitHead finds the signature members, if any, and the control member at
// the start of b. It returns errMore when b ends inside one of them. One
// gzip reader inflates them all, reset for each.
func splitHead(b []byte) (head, error) {
	off := 0
	var zr gzip.Reader
	for sigs := 0; ; sigs++ {
		end, content, err := member(&zr, b, off)
		if err != nil {
			return head{}, err
		}
		if isSignature(content) {
			if sigs == maxSignatures {
				return head{}, fmt.Errorf("apk: the file has more than %d signature members", maxSignatures)
			}
			off = end
			continue
		}
		dh, err := datahashOf(content)
		if err != nil {
			return head{}, err
		}
		return head{control: off, end: end, datahash: dh}, nil
	}
}

// member inflates the gzip member that starts at b[off:] through zr, reset
// for it, bounded to maxMemberInflated, and returns the offset of its end
// and its content. A member that b cuts gives errMore; one that is not gzip,
// or that inflates past the bound, an error.
func member(zr *gzip.Reader, b []byte, off int) (int, []byte, error) {
	if off >= len(b) {
		return 0, nil, errMore
	}
	// A reader with ReadByte: gzip and flate then read exactly the member's
	// bytes and not one past them, so that where the reader stops is where
	// the member ends.
	r := &byteReader{b: b, off: off}
	if err := zr.Reset(r); err != nil {
		return 0, nil, cut(err, "apk: a member of the file is not gzip")
	}
	zr.Multistream(false)
	var out bytes.Buffer
	n, err := io.Copy(&out, io.LimitReader(zr, maxMemberInflated+1))
	switch {
	case err != nil:
		return 0, nil, cut(err, "apk: a member of the file does not inflate")
	case n > maxMemberInflated:
		return 0, nil, fmt.Errorf("apk: a signature or control member inflates past %d bytes", maxMemberInflated)
	}
	// io.Copy stopped at the LimitReader's end or at the member's: read on
	// once so that gzip checks the trailer and stops after it.
	if _, err := zr.Read(make([]byte, 1)); err != io.EOF {
		return 0, nil, cut(err, "apk: a member of the file does not end where its trailer says")
	}
	return r.off, out.Bytes(), nil
}

// cut tells bytes that end too soon from bytes that are wrong: the first is
// errMore, the second the error of msg.
func cut(err error, msg string) error {
	if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) {
		return errMore
	}
	return fmt.Errorf("%s: %w", msg, err)
}

// isSignature reports whether a member's tar is a signature: its first
// entry is .SIGN.<algorithm>.<key>, as abuild-sign writes it.
func isSignature(content []byte) bool {
	hdr, err := tar.NewReader(bytes.NewReader(content)).Next()
	return err == nil && strings.HasPrefix(hdr.Name, ".SIGN.")
}

// datahashOf reads the datahash of the .PKGINFO in a control member's tar:
// nil when it has none (a package older than apk-tools 2.4). A control part
// with no .PKGINFO, or a tar that stops before one, has none either: Q1 is
// what vouches for the control member, and one with no datahash vouches for
// no data. A datahash that is not 64 hex digits fails.
//
// Go's archive/tar synthesizes the zeros of sparse entries' holes, so a
// .PKGINFO with a fabricated huge realsize would inflate without bound: the
// read is limited to maxMemberInflated, and an entry whose hdr.Size exceeds
// that or the inflated member is refused (apk spec §4.5).
func datahashOf(content []byte) ([]byte, error) {
	tr := tar.NewReader(bytes.NewReader(content))
	for {
		hdr, err := tr.Next()
		if err != nil {
			return nil, nil
		}
		if hdr.Name != ".PKGINFO" {
			continue
		}
		// Refuse entries with fabricated sizes past the bound.
		if hdr.Size > int64(len(content)) || hdr.Size > maxMemberInflated {
			return nil, fmt.Errorf("apk: the .PKGINFO entry in the control member is too large")
		}
		info, err := io.ReadAll(io.LimitReader(tr, maxMemberInflated+1))
		if err != nil {
			return nil, nil
		}
		if int64(len(info)) > maxMemberInflated {
			return nil, fmt.Errorf("apk: the .PKGINFO of the control member inflates past %d bytes", maxMemberInflated)
		}
		for _, line := range strings.Split(string(info), "\n") {
			k, val, ok := strings.Cut(line, "=")
			if !ok || strings.TrimSpace(k) != "datahash" {
				continue
			}
			dh, err := hex.DecodeString(strings.TrimSpace(val))
			if err != nil || len(dh) != sha256.Size {
				return nil, fmt.Errorf("apk: the datahash of .PKGINFO is not a sha256: %q", strings.TrimSpace(val))
			}
			return dh, nil
		}
		return nil, nil
	}
}

// byteReader reads a slice from an offset, a byte at a time when asked.
type byteReader struct {
	b   []byte
	off int
}

func (r *byteReader) Read(p []byte) (int, error) {
	if r.off >= len(r.b) {
		return 0, io.EOF
	}
	n := copy(p, r.b[r.off:])
	r.off += n
	return n, nil
}

func (r *byteReader) ReadByte() (byte, error) {
	if r.off >= len(r.b) {
		return 0, io.EOF
	}
	r.off++
	return r.b[r.off-1], nil
}

// parseQ1 reads an index's C field: "Q1" and the base64 of a SHA-1 (apk
// spec §4.3). Any other form gives false.
func parseQ1(c string) ([20]byte, bool) {
	var sum [20]byte
	b64, ok := strings.CutPrefix(c, "Q1")
	if !ok || len(b64) != 28 {
		return sum, false
	}
	b, err := base64.StdEncoding.Strict().DecodeString(b64)
	if err != nil || len(b) != len(sum) {
		return sum, false
	}
	copy(sum[:], b)
	return sum, true
}
