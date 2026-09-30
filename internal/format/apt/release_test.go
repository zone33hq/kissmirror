package apt

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/store"
)

var (
	hexA = strings.Repeat("a", 64)
	hexB = strings.Repeat("b", 64)
)

// releaseBody is a Release with the fields the format reads and a few it
// ignores, in the order and case archives write them.
const releaseBody = `Origin: Debian
Label: Debian-Security
Suite: stable-security
Codename: bookworm-security
Date: Thu, 25 Sep 2026 10:00:00 UTC
Valid-Until: Thu, 02 Oct 2026 10:00:00 UTC
Acquire-By-Hash: yes
Architectures: amd64 arm64
Components: updates/main
Description: Debian 12 - Security Updates
MD5Sum:
 0123456789abcdef0123456789abcdef 100 main/binary-amd64/Packages
SHA256:
 aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa 100 main/binary-amd64/Packages
 bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb 40 main/binary-amd64/Packages.xz
 not-a-hash 12 main/i18n/Translation-en
 cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc 7 ../escape
`

func TestParseInReleaseStripsTheClearsignFraming(t *testing.T) {
	rf, err := parseInRelease([]byte(clearsign(releaseBody, false)))
	if err != nil {
		t.Fatal(err)
	}
	if rf.Suite != "stable-security" || rf.Codename != "bookworm-security" || !rf.AcquireByHash {
		t.Errorf("fields %+v", rf)
	}
	if want := time.Date(2026, 10, 2, 10, 0, 0, 0, time.UTC); !rf.ValidUntil.Equal(want) {
		t.Errorf("Valid-Until %v, want %v", rf.ValidUntil, want)
	}
	// The two good lines, not the MD5Sum one, not a line whose hash is not a
	// sha256, not a path that could not be a key.
	want := map[string]fileHash{
		"main/binary-amd64/Packages":    {Hex: hexA, Size: 100},
		"main/binary-amd64/Packages.xz": {Hex: hexB, Size: 40},
	}
	if len(rf.SHA256) != len(want) {
		t.Fatalf("SHA256 %+v", rf.SHA256)
	}
	for p, h := range want {
		if rf.SHA256[p] != h {
			t.Errorf("%s: %+v, want %+v", p, rf.SHA256[p], h)
		}
	}
	if rf.SHA512 != nil {
		t.Errorf("no SHA512 section, got %v", rf.SHA512)
	}
}

func TestParseInReleaseUndoesDashEscaping(t *testing.T) {
	// A field whose value starts a line with "-" is dash-escaped by the
	// signer; left escaped, "- -x" would read as a continuation of nothing.
	body := "Suite: kmtest\nSHA256:\n " + hexA + " 1 main/binary-amd64/Packages\n"
	signed := strings.Replace(clearsign(body, false), "Suite: kmtest", "- Suite: kmtest", 1)
	rf, err := parseInRelease([]byte(signed))
	if err != nil {
		t.Fatal(err)
	}
	if rf.Suite != "kmtest" {
		t.Errorf("Suite %q: the escape was not undone", rf.Suite)
	}
	if rf.SHA256["main/binary-amd64/Packages"].Hex != hexA {
		t.Errorf("SHA256 %v", rf.SHA256)
	}
}

func TestParseInReleaseAcceptsCRLF(t *testing.T) {
	rf, err := parseInRelease([]byte(clearsign(releaseBody, true)))
	if err != nil {
		t.Fatal(err)
	}
	if rf.Suite != "stable-security" || rf.SHA256["main/binary-amd64/Packages.xz"].Hex != hexB {
		t.Errorf("CRLF: %+v", rf)
	}
}

func TestParseReleaseWithoutSHA256(t *testing.T) {
	body := "Suite: old\nMD5Sum:\n 0123456789abcdef0123456789abcdef 100 main/binary-amd64/Packages\n"
	for name, parse := range map[string]func([]byte) (*releaseFile, error){
		"InRelease": func(b []byte) (*releaseFile, error) { return parseInRelease([]byte(clearsign(string(b), false))) },
		"Release":   parseRelease,
	} {
		rf, err := parse([]byte(body))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if rf.SHA256 != nil || rf.Suite != "old" {
			t.Errorf("%s: %+v: a missing SHA256 section is nil", name, rf)
		}
	}
	// A section that is there but holds no line that parses is no section.
	rf, err := parseRelease([]byte("Suite: x\nSHA256:\n nonsense\n"))
	if err != nil || rf.SHA256 != nil {
		t.Errorf("%+v, %v", rf, err)
	}
}

func TestParseReleaseFields(t *testing.T) {
	for _, c := range []struct {
		name, body string
		check      func(*releaseFile) bool
	}{
		{"case-insensitive names", "suite: a\nACQUIRE-BY-HASH: Yes\n", func(rf *releaseFile) bool { return rf.Suite == "a" && rf.AcquireByHash }},
		{"by-hash no", "Suite: a\nAcquire-By-Hash: no\n", func(rf *releaseFile) bool { return !rf.AcquireByHash }},
		{"one-digit day", "Valid-Until: Sat, 4 Oct 2026 08:32:17 UTC\n", func(rf *releaseFile) bool {
			return rf.ValidUntil.Equal(time.Date(2026, 10, 4, 8, 32, 17, 0, time.UTC))
		}},
		{"numeric zone", "Valid-Until: Sat, 04 Oct 2026 10:32:17 +0200\n", func(rf *releaseFile) bool {
			return rf.ValidUntil.Equal(time.Date(2026, 10, 4, 8, 32, 17, 0, time.UTC))
		}},
		{"unreadable date", "Valid-Until: soon\n", func(rf *releaseFile) bool { return rf.ValidUntil.IsZero() }},
		{"comments and leading blank lines", "\n\n# a comment\nSuite: a\n", func(rf *releaseFile) bool { return rf.Suite == "a" }},
		{"first paragraph only", "Suite: a\n\nSuite: b\n", func(rf *releaseFile) bool { return rf.Suite == "a" }},
		{"SHA512", "SHA512:\n " + strings.Repeat("c", 128) + " 3 main/binary-amd64/Packages\n", func(rf *releaseFile) bool {
			return rf.SHA512[strings.Repeat("c", 128)] == "main/binary-amd64/Packages"
		}},
		{"tab continuation", "SHA256:\n\t" + hexA + " 3 main/source/Sources\n", func(rf *releaseFile) bool {
			return rf.SHA256["main/source/Sources"].Hex == hexA
		}},
	} {
		rf, err := parseRelease([]byte(c.body))
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if !c.check(rf) {
			t.Errorf("%s: %+v", c.name, rf)
		}
	}
}

func TestParseReleaseRefusesWhatIsNotARelease(t *testing.T) {
	for _, body := range []string{"", "\n\n", " continuation first\n", "no colon here\n"} {
		if rf, err := parseRelease([]byte(body)); err == nil {
			t.Errorf("%q parsed: %+v", body, rf)
		}
	}
	for _, body := range []string{
		"Suite: unsigned\n",                                                         // a Release served as InRelease
		beginSigned + "\nHash: SHA512\n\nSuite: a\n",                                // no signature block
		beginSigned + "\nHash: SHA512\n",                                            // no signed text
		beginSigned + "\nnot a header\n\nSuite: a\n" + beginSignature + "\n",        // a malformed armor header
		"garbage\n" + beginSigned + "\nHash: SHA512\n\nSuite: a\n" + beginSignature, // text before the framing
	} {
		if rf, err := parseInRelease([]byte(body)); err == nil {
			t.Errorf("%q parsed: %+v", body, rf)
		}
	}
}

// FuzzParseInRelease: whatever the bytes, the parser returns without
// panicking, and what it returns holds only what the format may use: valid
// hashes, and paths that could be keys.
func FuzzParseInRelease(f *testing.F) {
	f.Add([]byte(clearsign(releaseBody, false)))
	f.Add([]byte(clearsign(releaseBody, true)))
	f.Add([]byte(clearsign("Suite: a\nSHA512:\n "+strings.Repeat("c", 128)+" 3 a/b\n", false)))
	f.Add([]byte(beginSigned + "\n\n- - x\n" + beginSignature))
	f.Add([]byte(releaseBody))
	f.Fuzz(func(t *testing.T, b []byte) {
		for _, parse := range []func([]byte) (*releaseFile, error){parseInRelease, parseRelease} {
			rf, err := parse(b)
			if err != nil {
				if rf != nil {
					t.Fatal("an error with a result")
				}
				continue
			}
			for p, h := range rf.SHA256 {
				if !isSHA256Hex(h.Hex) || h.Size < 0 || store.ValidateKey(p) != nil {
					t.Fatalf("SHA256 entry %q %+v", p, h)
				}
			}
			for hx, p := range rf.SHA512 {
				if !isSHA512Hex(hx) || store.ValidateKey(p) != nil {
					t.Fatalf("SHA512 entry %q %q", hx, p)
				}
			}
			if rf.SHA256 != nil && len(rf.SHA256) == 0 {
				t.Fatal("an empty SHA256 table must be nil")
			}
			for p, h := range rf.SHA512ByPath {
				if !isSHA512Hex(h.Hex) || h.Size < 0 || store.ValidateKey(p) != nil || rf.SHA512[h.Hex] == "" {
					t.Fatalf("SHA512 entry %q %+v", p, h)
				}
			}
			if table, algo := rf.table(); (table == nil) != (algo == "") || (table != nil && len(table) == 0) {
				t.Fatalf("table %v, algo %q", table, algo)
			}
		}
	})
}

// The table a suite's index files are resolved through (§4.3) is its SHA256
// section, or its SHA512 section when it has none (AI spec §4.1: NVIDIA's
// container toolkit repository lists SHA512 only); a file with neither has
// none.
func TestReleaseTable(t *testing.T) {
	c := strings.Repeat("c", 128)
	for _, tc := range []struct {
		name, body, algo string
		want             map[string]fileHash
	}{
		{"SHA256 and SHA512", "SHA256:\n " + hexA + " 3 Packages\nSHA512:\n " + c + " 3 Packages\n", "SHA256",
			map[string]fileHash{"Packages": {Hex: hexA, Size: 3}}},
		{"SHA512 only", "SHA512:\n " + c + " 3 Packages\n " + c[:127] + "d 5 Packages.xz\n", "SHA512",
			map[string]fileHash{"Packages": {Hex: c, Size: 3}, "Packages.xz": {Hex: c[:127] + "d", Size: 5}}},
		{"MD5Sum only", "MD5Sum:\n " + strings.Repeat("0", 32) + " 3 Packages\n", "", nil},
		{"an empty SHA512 section", "Suite: a\nSHA512:\n", "", nil},
	} {
		rf, err := parseRelease([]byte(tc.body))
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		table, algo := rf.table()
		if algo != tc.algo || !reflect.DeepEqual(table, tc.want) {
			t.Errorf("%s: %q %+v, want %q %+v", tc.name, algo, table, tc.algo, tc.want)
		}
	}
}
