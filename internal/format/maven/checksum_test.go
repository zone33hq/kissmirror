package maven

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestReadChecksum(t *testing.T) {
	sha1Hex := "b6dfe5a2ff7c4fea6cb8e1e3ee4e3bd2b1b2d8a1"
	sha256Hex := "6b4b2d6f5e4b3d1c9a8f7e6d5c4b3a2918f7e6d5c4b3a291807f6e5d4c3b2a19"
	for _, c := range []struct {
		name, body string
		digits     int
		want       string
	}{
		{"alone", sha1Hex, 40, sha1Hex},
		{"newline", sha1Hex + "\n", 40, sha1Hex},
		{"trailing file name", sha1Hex + "  commons-lang3-3.17.0.jar\n", 40, sha1Hex},
		{"upper case", strings.ToUpper(sha1Hex), 40, sha1Hex},
		{"CRLF", sha1Hex + "\r\n", 40, sha1Hex},
		{"leading space", "  \n" + sha1Hex, 40, sha1Hex},
		{"sha256", sha256Hex + " *file.jar", 64, sha256Hex},
		{"empty", "", 40, ""},
		{"blank", " \n\t", 40, ""},
		{"garbage", "<html>not found</html>", 40, ""},
		{"not hex", strings.Repeat("g", 40), 40, ""},
		{"too short", sha1Hex[:39], 40, ""},
		{"too long", sha1Hex + "0", 40, ""},
		{"a sha256 where a sha1 is asked", sha256Hex, 40, ""},
		{"a sha1 where a sha256 is asked", sha1Hex, 64, ""},
		{"the token of another form", "SHA1(file.jar)= " + sha1Hex, 40, ""},
		{"past 4 KiB", strings.Repeat(" ", maxChecksumRead) + sha1Hex, 40, ""},
		{"cut at 4 KiB", strings.Repeat(" ", maxChecksumRead-20) + sha1Hex, 40, ""},
		{"just within 4 KiB", strings.Repeat(" ", maxChecksumRead-40) + sha1Hex, 40, sha1Hex},
	} {
		if got := readChecksum(strings.NewReader(c.body), c.digits); got != c.want {
			t.Errorf("%s: readChecksum = %q, want %q", c.name, got, c.want)
		}
	}
}

func TestComputeSum(t *testing.T) {
	// The digests of "abc", as every reference lists them.
	for algo, want := range map[string]string{
		"sha1":   "a9993e364706816aba3e25717850c26c9cd0d89d",
		"md5":    "900150983cd24fb0d6963f7d28e17f72",
		"sha256": "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad",
		"sha512": "ddaf35a193617abacc417349ae20413112e6fa4e89a97ea20a9eeee64b55d39a2192992a274fc1a836ba3c23a3feebbd454d4423643ce80e2a9ac94fa54ca49f",
		"sha384": "",
	} {
		if got := computeSum(algo, []byte("abc")); got != want {
			t.Errorf("computeSum(%s) = %q, want %q", algo, got, want)
		}
	}
}

// A computed checksum stops reading when the request's context ends (§4.2):
// a client that went away does not leave the mirror hashing a file for it.
func TestStreamSumStopsWithTheRequest(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	r := &cancelAfterRead{r: strings.NewReader(strings.Repeat("x", 1<<20)), cancel: cancel}
	if _, err := streamSum(ctx, "sha1", io.NopCloser(r)); !errors.Is(err, context.Canceled) {
		t.Fatalf("err %v, want context.Canceled", err)
	}
	if r.reads != 1 {
		t.Errorf("read %d times after the request ended, want 1 read before", r.reads)
	}
	sum, err := streamSum(context.Background(), "sha1", io.NopCloser(strings.NewReader("abc")))
	if err != nil || sum != computeSum("sha1", []byte("abc")) {
		t.Errorf("sum %q, %v", sum, err)
	}
}

// cancelAfterRead ends the context after its first read.
type cancelAfterRead struct {
	r      io.Reader
	cancel context.CancelFunc
	reads  int
}

func (c *cancelAfterRead) Read(p []byte) (int, error) {
	c.reads++
	n, err := c.r.Read(p[:min(len(p), 512)])
	c.cancel()
	return n, err
}
