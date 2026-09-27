package maven

import (
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"hash"
	"io"
	"strings"
)

// maxChecksumRead is how much of a checksum file is read (§4.3 step 2): a
// checksum is 40 or 64 digits, and what some publishers append after it
// (the file name) is ignored. A file that is longer is not read past this.
const maxChecksumRead = 4 << 10

// anchorAlgos are the checksum files an artifact is verified through, in
// the order they are asked for (§4.3 step 1), with the number of hexadecimal
// digits each takes.
var anchorAlgos = []anchorAlgo{{"sha256", 64}, {"sha1", 40}}

// anchorAlgo is a checksum file an artifact is verified through: its suffix
// without the ".", and the number of hexadecimal digits it holds.
type anchorAlgo struct {
	algo   string
	digits int
}

// readChecksum reads the checksum an upstream's checksum file gives (§4.3
// step 2): the first whitespace-separated token of its first 4 KiB, when it
// is exactly digits hexadecimal digits, in either case. It is returned in
// lower case. Anything else is "" (no checksum), never a check that passes.
func readChecksum(r io.Reader, digits int) string {
	b, err := io.ReadAll(io.LimitReader(r, maxChecksumRead))
	if err != nil {
		return ""
	}
	fields := strings.Fields(string(b))
	if len(fields) == 0 {
		return ""
	}
	tok := fields[0]
	if len(tok) != digits || !isHex(tok) {
		return ""
	}
	return strings.ToLower(tok)
}

// isHex reports whether s is made of hexadecimal digits, of either case.
func isHex(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
			return false
		}
	}
	return true
}

// newSum returns the hash of one of sumAlgos, for a metadata checksum the
// mirror computes (§4.2), or nil for any other name.
func newSum(algo string) hash.Hash {
	switch algo {
	case "sha1":
		return sha1.New()
	case "md5":
		return md5.New()
	case "sha256":
		return sha256.New()
	case "sha512":
		return sha512.New()
	}
	return nil
}

// digest is the lowercase hexadecimal digest of what r reads, in one of
// sumAlgos: what a metadata checksum file holds (§4.2), computed as a
// stream, so that no file is held in memory for it. An algorithm the
// format does not know gives "".
func digest(algo string, r io.Reader) (string, error) {
	h := newSum(algo)
	if h == nil {
		return "", nil
	}
	if _, err := io.Copy(h, r); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
