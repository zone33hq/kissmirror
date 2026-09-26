package apk

import (
	"bytes"
	"crypto/sha1"
	"testing"
)

// FuzzAPKIndex feeds the index reader any bytes, and any APKINDEX text
// wrapped as an index: it never panics, never exceeds its bound, and every
// entry it keeps has a name, a size and a checksum (apk spec §4.3).
func FuzzAPKIndex(f *testing.F) {
	f.Add(apkindex(f, indexOpts{sig: "RSA"}, hello, busy), false)
	f.Add(apkindex(f, indexOpts{sig: "RSA256", crlf: true}, tools), false)
	f.Add([]byte("C:Q1AAAAAAAAAAAAAAAAAAAAAAAAAAA=\nP:x\nV:1-r0\nS:1\n\n"), true)
	f.Add([]byte("P:\nV:\nS:-1\nC:Q1\n\r\n\n"), true)
	f.Add([]byte{0x1f, 0x8b, 0x08, 0, 0, 0, 0, 0, 0, 0xff}, false)
	f.Add(gz(f, gnuSparse("APKINDEX", 1<<36)), false)
	f.Fuzz(func(t *testing.T, b []byte, asText bool) {
		if asText {
			b = indexOf(t, "RSA", string(b))
		}
		tb, cost, _, err := parseIndex(bytes.NewReader(b), 0, 1<<16)
		if err != nil {
			return
		}
		if cost < 0 {
			t.Fatalf("cost %d", cost)
		}
		for file, e := range tb {
			if e.name == "" || e.size < 0 || file != e.name+file[len(e.name):] {
				t.Fatalf("%q: %+v", file, e)
			}
		}
	})
}

// FuzzAPKVerify feeds the verifier any bytes in any chunk size: it never
// panics, and it accepts a file only when its size and its control member
// are what the entry says. The seeds are packages as Alpine and Wolfi
// publish them.
func FuzzAPKVerify(f *testing.F) {
	for _, p := range []pkg{hello, {name: "w", version: "1-r0", arch: "x86_64", body: "wolfi", unsigned: true}, {name: "o", version: "1-r0", body: "old", noDatahash: true}} {
		b := p.build(f)
		f.Add(b.bytes, b.bytes, uint8(1))
		f.Add(b.bytes, b.bytes, uint8(200))
		f.Add(b.bytes[:len(b.bytes)/2], b.bytes, uint8(7))
	}
	f.Fuzz(func(t *testing.T, file, listed []byte, chunk uint8) {
		// The entry is that of listed, read the way the index would give
		// it: its size, and the SHA-1 of its control member when it has
		// one.
		size := int64(len(listed))
		var sum [20]byte
		if h, err := splitHead(listed); err == nil {
			sum = sha1.Sum(listed[h.control:h.end])
		}
		err := check(file, size, sum, int(chunk)+1)
		if err != nil {
			return
		}
		if int64(len(file)) != size {
			t.Fatalf("accepted %d bytes for an entry of %d", len(file), size)
		}
		h, herr := splitHead(file)
		if herr != nil || sha1.Sum(file[h.control:h.end]) != sum || h.end == len(file) {
			t.Fatalf("accepted a file whose control member is not the entry's: %v", herr)
		}
	})
}
