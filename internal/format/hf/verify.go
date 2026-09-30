package hf

import (
	"bytes"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"hash"
	"strconv"
)

// The two algorithms a file of the Hub is named by (AI spec §6.3): an LFS
// or Xet file by the sha256 of its bytes, any other file by its git blob
// sha1, sha1("blob <size>\x00" + bytes).
const (
	algoSHA256  = "sha256"
	algoGitSHA1 = "gitsha1"
)

// hashVerifier checks a fill against the hash and the size the info gives
// for the file (survey U5b), through the engine's streaming Verifier: the
// size is known before the first byte, so a body that runs past it is cut
// at the first byte over rather than filling the disk until the hash
// fails, and one that stops short or hashes otherwise is discarded as a
// mismatch. Its Name is what the sidecar's Verified records.
type hashVerifier struct {
	algo string
	want []byte
	size int64
	n    int64
	h    hash.Hash
}

// newVerifier builds the verifier of one file. want is the lower-case hex
// the info gives.
func newVerifier(algo, want string, size int64) (*hashVerifier, error) {
	v := &hashVerifier{algo: algo, size: size}
	var n int
	switch algo {
	case algoSHA256:
		v.h, n = sha256.New(), 64
	case algoGitSHA1:
		v.h, n = sha1.New(), 40
		v.h.Write([]byte("blob " + strconv.FormatInt(size, 10) + "\x00"))
	default:
		return nil, fmt.Errorf("hf: no verifier for %q", algo)
	}
	if size < 0 || !isHex(want, n) {
		return nil, fmt.Errorf("hf: %s %q of size %d cannot be checked", algo, want, size)
	}
	v.want, _ = hex.DecodeString(want)
	return v, nil
}

func (v *hashVerifier) Write(p []byte) (int, error) {
	if v.n+int64(len(p)) > v.size {
		return 0, fmt.Errorf("hf: the file runs past the %d bytes its info gives", v.size)
	}
	v.n += int64(len(p))
	return v.h.Write(p)
}

func (v *hashVerifier) Verify() error {
	if v.n != v.size {
		return fmt.Errorf("hf: the file has %d bytes, its info gives %d", v.n, v.size)
	}
	if got := v.h.Sum(nil); !bytes.Equal(got, v.want) {
		return fmt.Errorf("hf: the file's %s is %x, its info gives %x", v.algo, got, v.want)
	}
	return nil
}

func (v *hashVerifier) Name() string { return v.algo }
