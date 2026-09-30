package maven

import (
	"bytes"
	"strings"
	"testing"

	"github.com/zone33hq/kissmirror/internal/store"
)

// FuzzMavenPath feeds the path parser any path: it never panics, and what
// it sorts into a class holds together (maven spec §4.1). An artifact path
// has a group, an artifactId and a version that are segments of the path,
// and a file that starts with <artifactId>-; a checksum path names its
// suffix; nothing a listing could be is stored.
func FuzzMavenPath(f *testing.F) {
	for _, s := range []string{
		"", "org/", "org/apache/commons/commons-lang3/3.17.0/commons-lang3-3.17.0.jar",
		"org/apache/commons/commons-lang3/3.17.0/commons-lang3-3.17.0.jar.asc.sha1",
		"org/apache/commons/commons-lang3/maven-metadata.xml.sha256",
		"com/acme/widget/1.0-SNAPSHOT/widget-1.0-20260926.101500-3-tests.jar",
		"com/acme/widget/1.0-SNAPSHOT/widget-1.0-SNAPSHOT.pom.md5",
		"com/google/guava/guava/31.1-jre", ".meta/prefixes.txt", ".meta/prefixes.txt.sha1", "archetype-catalog.xml",
		"a/b/c-/c--.x", "a/-SNAPSHOT/-SNAPSHOT/--SNAPSHOT.jar", "a/b/1-SNAPSHOT/b-1-20260926.101500-1",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, p string) {
		l := classify(p)
		segs := strings.Split(p, "/")
		last := segs[len(segs)-1]
		switch l.class {
		case classArtifact, classChecksum, classSnapshot:
			n := len(segs)
			if n < 4 || l.artifact != segs[n-3] || l.version != segs[n-2] || l.file != last ||
				l.group != strings.Join(segs[:n-3], ".") || !strings.HasPrefix(l.file, l.artifact+"-") {
				t.Fatalf("%q: %+v", p, l)
			}
			if l.packageName() != l.group+":"+l.artifact {
				t.Fatalf("%q: package %q", p, l.packageName())
			}
			if (l.class == classChecksum && l.algo == "") || (l.class == classArtifact && l.algo != "") {
				t.Fatalf("%q: class %s with algo %q", p, l.class, l.algo)
			}
			if l.timestamped && !strings.HasSuffix(l.version, snapshotSuffix) {
				t.Fatalf("%q: timestamped outside a snapshot", p)
			}
		case classMetadata:
			if last != metadataName {
				t.Fatalf("%q: metadata", p)
			}
		case classMetadataSum:
			// A directory's metadata, or the root's prefixes (§4.2).
			if (last != metadataName+"."+l.algo && p != prefixesPath+"."+l.algo) || !isSumAlgo(l.algo) {
				t.Fatalf("%q: metadata checksum %q", p, l.algo)
			}
		case classOther:
			if len(segs) != 1 && !strings.HasPrefix(segs[0], ".") {
				t.Fatalf("%q: other below the root", p)
			}
		}
		// A stored class never has a last segment that names a directory.
		if l.class != classListing && store.ValidateKey(p) == nil && dirName(last) {
			t.Fatalf("%q: a directory name in class %s", p, l.class)
		}
		if l.class != classArtifact && l.class != classChecksum && l.class != classSnapshot && l.packageName() != "" {
			t.Fatalf("%q: package %q for class %s", p, l.packageName(), l.class)
		}
	})
}

// FuzzMavenChecksum feeds the checksum reader any bytes (maven spec §4.3):
// it never panics, and it gives either no checksum or exactly the number of
// lowercase hexadecimal digits asked for, which is the first token of the
// file's first 4 KiB.
func FuzzMavenChecksum(f *testing.F) {
	f.Add([]byte("a9993e364706816aba3e25717850c26c9cd0d89d  file.jar\n"), false)
	f.Add([]byte("BA7816BF8F01CFEA414140DE5DAE2223B00361A396177A9CB410FF61F20015AD\r\n"), true)
	f.Add([]byte(""), false)
	f.Add([]byte("<html>"), true)
	f.Add(bytes.Repeat([]byte(" "), maxChecksumRead+64), false)
	f.Fuzz(func(t *testing.T, b []byte, long bool) {
		digits := 40
		if long {
			digits = 64
		}
		got := readChecksum(bytes.NewReader(b), digits)
		if got == "" {
			return
		}
		if len(got) != digits || strings.ToLower(got) != got || !isHex(got) {
			t.Fatalf("readChecksum(%q) = %q", b, got)
		}
		head := b
		if len(head) > maxChecksumRead {
			head = head[:maxChecksumRead]
		}
		if f := strings.Fields(string(head)); len(f) == 0 || strings.ToLower(f[0]) != got {
			t.Fatalf("readChecksum(%q) = %q, not the first token", b, got)
		}
	})
}
