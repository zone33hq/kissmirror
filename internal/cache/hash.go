package cache

import (
	"crypto/sha1"
	"crypto/sha512"
	"fmt"
	"hash"
	"strings"
)

// hashDigits is the length in hexadecimal digits of each algorithm a fill
// checks (npm spec §4.4): sha256 for pypi and the registries, sha512 for an
// npm integrity string, sha1 for an npm shasum, which older documents give
// alone.
var hashDigits = map[string]int{"sha256": 64, "sha512": 128, "sha1": 40}

// expected is the hash a fill checks its bytes against, as Resolve gave it:
// "<algo>:<hex>". The zero value is "no hash", and the bytes are stored
// unverified.
type expected struct {
	algo string // sha256, sha512 or sha1; "" for none
	hex  string // lower case
}

// parseHash reads the hash of a Resolve. "" is no hash. Anything else must be
// one of the three algorithms and exactly as many hexadecimal digits as it
// has; the digits may be upper case, as some pypi pages write them, and are
// kept in lower case, which is how they are compared. A hash that does not
// read is an error, never a check that is skipped: bytes nobody verified
// would be stored as if they had been. The value comes from an upstream's
// index, so it is quoted and cut short in the message.
func parseHash(s string) (expected, error) {
	if s == "" {
		return expected{}, nil
	}
	algo, digits, _ := strings.Cut(s, ":")
	n, known := hashDigits[algo]
	if !known {
		return expected{}, fmt.Errorf("cache: the hash %.80q is not one a fill checks (sha256, sha512 or sha1)", s)
	}
	if len(digits) != n || !isHex(digits) {
		return expected{}, fmt.Errorf("cache: the hash %.80q is not a %s: it takes %d hexadecimal digits", s, algo, n)
	}
	return expected{algo: algo, hex: strings.ToLower(digits)}, nil
}

// String is the hash as Resolve writes it, for the error of a mismatch.
func (x expected) String() string { return x.algo + ":" + x.hex }

// extra returns the hash to compute beside the store's own sha256, which
// every fill computes for the sidecar: nil when there is nothing to check, or
// when the index's hash is that sha256 already.
func (x expected) extra() hash.Hash {
	switch x.algo {
	case "sha512":
		return sha512.New()
	case "sha1":
		return sha1.New()
	}
	return nil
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
