package apk

import (
	"bytes"
	"crypto/sha1"
	"runtime"
	"strings"
	"testing"
)

var hello = pkg{name: "km-hello", version: "1.0-r0", arch: "x86_64", body: "KM-APK-OK hello"}

// check feeds a file to the verifier of an index entry in chunks of n bytes,
// and returns the first error, of a Write or of Verify.
func check(b []byte, size int64, sum [20]byte, n int) error {
	v := newVerifier(size, sum)
	for len(b) > 0 {
		c := min(n, len(b))
		if _, err := v.Write(b[:c]); err != nil {
			return err
		}
		b = b[c:]
	}
	return v.Verify()
}

func TestVerifierAcceptsAGoodPackage(t *testing.T) {
	for _, p := range []pkg{hello, {name: "wolfi-thing", version: "2-r1", arch: "aarch64", body: "unsigned", unsigned: true}} {
		b := p.build(t)
		// Every chunk size from 1 to past the file's end: the members'
		// boundaries fall anywhere in a write.
		for n := 1; n <= len(b.bytes)+1; n++ {
			if err := check(b.bytes, int64(len(b.bytes)), b.sum(), n); err != nil {
				t.Fatalf("%s in chunks of %d: %v", p.file(), n, err)
			}
		}
	}
	if v := newVerifier(1, [20]byte{}); v.Name() != "apk" {
		t.Errorf("name %q", v.Name())
	}
}

func TestVerifierRefuses(t *testing.T) {
	good := hello.build(t)
	size := int64(len(good.bytes))
	flip := func(b []byte, i int) []byte {
		b = bytes.Clone(b)
		b[i] ^= 0x01
		return b
	}
	withoutSig := hello
	withoutSig.unsigned = true
	signedOnly := bytes.Clone(good.bytes[:len(good.bytes)-len(good.data)])
	fourth := append(bytes.Clone(good.bytes), gz(t, []byte("a fourth member"))...)
	badHash := hello
	badHash.datahash = strings.Repeat("0", 64)
	notHex := hello
	notHex.datahash = "not a hash"
	// A control member past the inflation bound: a large script, which
	// compresses well, so the file itself stays small.
	big := hello
	big.control = []tarFile{{".post-install", strings.Repeat("#", maxMemberInflated)}}
	for _, c := range []struct {
		name string
		file []byte
		size int64
		sum  [20]byte
		want string
	}{
		{"a wrong size, shorter", good.bytes, size + 1, good.sum(), "the index gives"},
		{"a wrong size, longer", good.bytes, size - 1, good.sum(), "longer than"},
		{"a bad Q1", good.bytes, size, sha1.Sum([]byte("other")), "Q1"},
		{"a bad datahash", badHash.build(t).bytes, int64(len(badHash.build(t).bytes)), badHash.build(t).sum(), "datahash"},
		{"a datahash that does not read", notHex.build(t).bytes, int64(len(notHex.build(t).bytes)), notHex.build(t).sum(), "not a sha256"},
		{"a truncated file", good.bytes[:len(good.bytes)-10], size - 10, good.sum(), "datahash"},
		{"truncated in the control member", good.bytes[:len(good.bytes)-len(good.data)-5], size - int64(len(good.data)) - 5, good.sum(), "ends before its control member"},
		{"two members, no data", signedOnly, int64(len(signedOnly)), good.sum(), "no data member"},
		{"four members", fourth, int64(len(fourth)), good.sum(), "datahash"},
		{"a data byte flipped", flip(good.bytes, len(good.bytes)-20), size, good.sum(), "datahash"},
		{"a control byte flipped", flip(good.bytes, len(good.bytes)-len(good.data)-20), size, good.sum(), ""},
		{"not gzip at all", []byte(strings.Repeat("x", 100)), 100, good.sum(), "not gzip"},
		{"data that is not gzip", append(bytes.Clone(good.bytes[:len(good.bytes)-len(good.data)]), "plain"...), size - int64(len(good.data)) + 5, good.sum(), "not a gzip member"},
		{"a control member past the inflation bound", big.build(t).bytes, int64(len(big.build(t).bytes)), big.build(t).sum(), "inflates past"},
	} {
		t.Run(c.name, func(t *testing.T) {
			for _, n := range []int{1, 7, 512, 1 << 20} {
				err := check(c.file, c.size, c.sum, n)
				if err == nil {
					t.Fatalf("chunks of %d: accepted", n)
				}
				if !strings.Contains(err.Error(), c.want) {
					t.Fatalf("chunks of %d: %v, want %q", n, err, c.want)
				}
			}
		})
	}
	// The control member of a Wolfi package, unsigned, is the first one:
	// the same package signed has another file and the same Q1.
	u := withoutSig.build(t)
	if u.q1() != good.q1() {
		t.Errorf("an unsigned package's Q1 %s, signed %s", u.q1(), good.q1())
	}
}

// A package may carry a signature member per key, up to maxSignatures of
// them; past that the file is refused, rather than its head inflated again
// at every look (apk spec §4.5).
func TestVerifierSignatureMembers(t *testing.T) {
	good := hello.build(t)
	sig := gz(t, tarStream(t, tarFile{".SIGN.RSA.km-other.rsa.pub", "another key"}))
	with := func(n int) []byte {
		// good already carries one.
		return append(bytes.Repeat(sig, n-1), good.bytes...)
	}
	for _, n := range []int{2, maxSignatures} {
		b := with(n)
		if err := check(b, int64(len(b)), good.sum(), 512); err != nil {
			t.Errorf("%d signature members: %v", n, err)
		}
	}
	empty := gz(t, tarStream(t, tarFile{".SIGN.RSA.x", ""}))
	for _, b := range [][]byte{with(maxSignatures + 1), append(bytes.Repeat(empty, 5000), good.bytes...)} {
		for _, n := range []int{7, 1 << 20} {
			err := check(b, int64(len(b)), good.sum(), n)
			if err == nil || !strings.Contains(err.Error(), "signature members") {
				t.Errorf("%d bytes in chunks of %d: %v", len(b), n, err)
			}
		}
	}
}

// A package older than apk-tools 2.4 has no datahash: it is checked on its
// size and Q1 only (apk spec §4.5), so a changed data member passes, and a
// changed size or control member does not.
func TestVerifierWithoutDatahash(t *testing.T) {
	old := hello
	old.noDatahash = true
	b := old.build(t)
	if err := check(b.bytes, int64(len(b.bytes)), b.sum(), 3); err != nil {
		t.Fatal(err)
	}
	// A data byte flipped, past the member's gzip magic: the size and the
	// control member are the same.
	other := bytes.Clone(b.bytes)
	other[len(other)-10] ^= 0x01
	if err := check(other, int64(len(b.bytes)), b.sum(), 3); err != nil {
		t.Errorf("a package with no datahash is checked on more than its size and Q1: %v", err)
	}
	if err := check(b.bytes, int64(len(b.bytes))+1, b.sum(), 3); err == nil {
		t.Error("a wrong size passes")
	}
	// Nor is anything after the data member looked at: a fourth member
	// passes, since no datahash covers it.
	fourth := append(bytes.Clone(b.bytes), gz(t, []byte("a fourth member"))...)
	if err := check(fourth, int64(len(fourth)), b.sum(), 3); err != nil {
		t.Errorf("a fourth member after a package with no datahash: %v", err)
	}
}

// Once a Write failed, every later call fails the same way: the fill stops
// at the first error, and a Verify called anyway must not pass.
func TestVerifierFailureSticks(t *testing.T) {
	b := hello.build(t)
	v := newVerifier(int64(len(b.bytes)), sha1.Sum([]byte("other")))
	var first error
	for i := 0; i < len(b.bytes) && first == nil; i += 100 {
		_, first = v.Write(b.bytes[i:min(i+100, len(b.bytes))])
	}
	if first == nil {
		t.Fatal("a bad Q1 was written whole")
	}
	if _, err := v.Write([]byte("x")); err != first {
		t.Errorf("a later write: %v", err)
	}
	if err := v.Verify(); err != first {
		t.Errorf("Verify: %v", err)
	}
}

// The verifier holds the signature and control members only: once they
// have ended, it keeps nothing of the data it hashes.
func TestVerifierKeepsNoData(t *testing.T) {
	p := hello
	p.body = strings.Repeat("incompressible? no, but large ", 1<<14)
	b := p.build(t)
	v := newVerifier(int64(len(b.bytes)), b.sum())
	for i := 0; i < len(b.bytes); i += 1000 {
		if _, err := v.Write(b.bytes[i:min(i+1000, len(b.bytes))]); err != nil {
			t.Fatal(err)
		}
		if v.found && v.head != nil {
			t.Fatal("the verifier holds bytes after the control member")
		}
	}
	if !v.found {
		t.Fatal("the control member was never found")
	}
	if err := v.Verify(); err != nil {
		t.Fatal(err)
	}
}

func TestParseQ1(t *testing.T) {
	good := hello.build(t)
	if sum, ok := parseQ1(good.q1()); !ok || sum != good.sum() {
		t.Errorf("%s: %x, %v", good.q1(), sum, ok)
	}
	for _, c := range []string{"", "Q1", "Q2" + good.q1()[2:], good.q1()[:29], good.q1() + "=", "Q1!!!!!!!!!!!!!!!!!!!!!!!!!!!!", "Q1" + strings.Repeat("A", 28), "d41d8cd98f00b204e9800998ecf8427e"} {
		if _, ok := parseQ1(c); ok {
			t.Errorf("%q reads as a Q1", c)
		}
	}
}

// A GNU sparse PKGINFO with a huge realsize would allocate without bound if
// datahashOf did not limit its read. The fix prevents the allocation (apk spec §4.5).
func TestVerifierRefusesSparseControl(t *testing.T) {
	// Control member with a sparse PKGINFO of 2 GiB realsize, compressed to just
	// over 500 bytes.
	control := gz(t, gnuSparse(".PKGINFO", 1<<31))
	data := gz(t, []byte("x"))
	file := append(bytes.Clone(control), data...)

	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	before := m.TotalAlloc

	err := check(file, int64(len(file)), [20]byte{}, 512)

	runtime.ReadMemStats(&m)
	after := m.TotalAlloc
	alloced := int64(after - before)

	if err == nil {
		t.Fatal("accepted a sparse PKGINFO")
	}
	if !strings.Contains(err.Error(), "sha256") && !strings.Contains(err.Error(), "inflates") && !strings.Contains(err.Error(), "too large") {
		t.Errorf("unexpected error: %v", err)
	}
	if alloced > 64<<20 {
		t.Errorf("allocated %d MiB, wanted < 64 MiB", alloced>>20)
	}
}
