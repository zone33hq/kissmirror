package main

import (
	"bytes"
	"compress/gzip"
	"crypto/sha1" //nolint:gosec // the SHA1 a stanza quotes
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// aptTinyProfile writes a profile of one suite of twelve stanzas, six of
// them sampled (two installs), small enough for a unit test and with sizes
// the generator reaches exactly.
func aptTinyProfile(t *testing.T, dir string) string {
	t.Helper()
	p := filepath.Join(dir, "apt-tiny.json")
	if err := os.WriteFile(p, []byte(`{"v": 1, "source": "test", "entries": 12,
		"packages_bytes": 14000, "packages_gz_bytes": 4000, "inrelease_bytes": 3000,
		"sample": [
			{"name": "zlib1g", "size": 6000},
			{"name": "libc6", "size": 70000},
			{"name": "tzdata", "size": 1},
			{"name": "python3.12", "size": 30000},
			{"name": "g++", "size": 900},
			{"name": "bash", "size": 12000}
		]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func mustAPTProfile(t *testing.T, path string) *aptProfile {
	t.Helper()
	p, err := aptFormat{}.readProfile(path)
	if err != nil {
		t.Fatal(err)
	}
	return p.(*aptProfile)
}

// TestTheCommittedAPTProfiles: apt.json is noble's main/binary-amd64 as
// recorded on 2026-09-25 (spec §3.1), with fifty-one .deb sizes spread from
// a couple of kilobytes to tens of megabytes; apt-small.json is the same
// suite at a few hundred stanzas with fifteen of those packages, as they
// are there; the embedded copies answer away from the repository.
func TestTheCommittedAPTProfiles(t *testing.T) {
	full := mustAPTProfile(t, "profiles/apt.json")
	small := mustAPTProfile(t, "profiles/apt-small.json")
	if full.Entries != 6099 || full.PackagesBytes != 7165069 || full.PackagesGzBytes != 1808488 || full.InReleaseBytes != 255850 ||
		len(full.Sample) != 51 || full.packages() != 17 {
		t.Errorf("apt.json = %d entries, %d/%d bytes, InRelease %d, %d sampled", full.Entries, full.PackagesBytes,
			full.PackagesGzBytes, full.InReleaseBytes, len(full.Sample))
	}
	if !strings.Contains(full.Source, "recorded 2026-09-25") || !strings.Contains(full.Source, "archive.ubuntu.com") {
		t.Errorf("apt.json: source %q", full.Source)
	}
	sizes := make([]int64, len(full.Sample))
	byName := map[string]int64{}
	for i, x := range full.Sample {
		sizes[i] = x.Size
		byName[x.Name] = x.Size
	}
	if !slices.IsSorted(sizes) || sizes[0] > 4<<10 || sizes[len(sizes)-1] < 10<<20 {
		t.Errorf("apt.json's sample is not spread from kilobytes to megabytes: %v", sizes)
	}
	if small.Entries < 100 || small.Entries >= 1000 || len(small.Sample) != 15 || small.InReleaseBytes != full.InReleaseBytes ||
		!strings.Contains(small.Source, "2026-09-25") {
		t.Errorf("apt-small.json = %d entries, %d sampled, InRelease %d, source %q", small.Entries, len(small.Sample),
			small.InReleaseBytes, small.Source)
	}
	for _, x := range small.Sample {
		if byName[x.Name] != x.Size {
			t.Errorf("apt-small's %s is not apt.json's", x.Name)
		}
	}
	if f := (aptFormat{}); f.defaultProfile() != "profiles/apt.json" || f.lockfile() || f.renderCache() != (renderCache{}) {
		t.Errorf("profile %s, lockfile %v, render cache %+v", f.defaultProfile(), f.lockfile(), f.renderCache())
	}
	if _, err := copiesFor(aptFormat{}, full, workingSetOverflow); err == nil || !strings.Contains(err.Error(), "no render cache") {
		t.Errorf("an overflow working set of apt: %v", err)
	}
	t.Chdir(t.TempDir())
	for _, name := range []string{"apt-small", "profiles/apt-small.json"} {
		if p := mustAPTProfile(t, name); len(p.Sample) != 15 {
			t.Errorf("%s: the embedded apt-small samples %d packages", name, len(p.Sample))
		}
	}
	if _, err := (aptFormat{}).readProfile("profiles/npm-small.json"); err == nil {
		t.Error("an npm profile was read as apt's")
	}
}

func TestAnAPTProfileIsChecked(t *testing.T) {
	dir := t.TempDir()
	sample := func(names ...string) string {
		var s []string
		for _, n := range names {
			s = append(s, `{"name": "`+n+`", "size": 10}`)
		}
		return "[" + strings.Join(s, ",") + "]"
	}
	sizes := `"packages_bytes": 1000, "packages_gz_bytes": 100, "inrelease_bytes": 1000`
	for name, body := range map[string]string{
		"version":  `{"v": 2, "entries": 3, ` + sizes + `, "sample": ` + sample("a1", "b1", "c1") + `}`,
		"empty":    `{"v": 1, "entries": 3, ` + sizes + `, "sample": []}`,
		"four":     `{"v": 1, "entries": 4, ` + sizes + `, "sample": ` + sample("a1", "b1", "c1", "d1") + `}`,
		"entries":  `{"v": 1, "entries": 2, ` + sizes + `, "sample": ` + sample("a1", "b1", "c1") + `}`,
		"name":     `{"v": 1, "entries": 3, ` + sizes + `, "sample": ` + sample("a1", "B1", "c1") + `}`,
		"twice":    `{"v": 1, "entries": 3, ` + sizes + `, "sample": ` + sample("a1", "a1", "c1") + `}`,
		"sizes":    `{"v": 1, "entries": 3, "packages_bytes": 1000, "inrelease_bytes": 1000, "sample": ` + sample("a1", "b1", "c1") + `}`,
		"deb size": `{"v": 1, "entries": 3, ` + sizes + `, "sample": [{"name": "a1", "size": 0}, {"name": "b1", "size": 1}, {"name": "c1", "size": 1}]}`,
	} {
		p := filepath.Join(dir, strings.ReplaceAll(name, " ", "-")+".json")
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := (aptFormat{}).readProfile(p); err == nil {
			t.Errorf("%s: the profile was accepted", name)
		}
	}
}

// TestAnAPTInstallIsASmallAMiddlingAndALargeDeb: the sample is dealt into
// installs of three, one from each third of the sizes, every sampled
// package in exactly one install.
func TestAnAPTInstallIsASmallAMiddlingAndALargeDeb(t *testing.T) {
	p := mustAPTProfile(t, "profiles/apt.json")
	installs := p.installs()
	if len(installs) != 17 {
		t.Fatalf("%d installs", len(installs))
	}
	seen := map[string]bool{}
	for i, in := range installs {
		if len(in) != aptDebsPerInstall || in[0].Size > in[1].Size || in[1].Size > in[2].Size {
			t.Errorf("install %d = %v", i, in)
		}
		if i > 0 && installs[i-1][2].Size > in[2].Size {
			t.Errorf("install %d's large .deb is smaller than install %d's", i, i-1)
		}
		for _, x := range in {
			if seen[x.Name] {
				t.Errorf("%s is in two installs", x.Name)
			}
			seen[x.Name] = true
		}
	}
	if len(seen) != len(p.Sample) {
		t.Errorf("%d of %d sampled packages installed", len(seen), len(p.Sample))
	}
}

// aptStanzas parses a Packages index into its stanzas' fields; a
// continuation line is appended to its field.
func aptStanzas(t *testing.T, b []byte) []map[string]string {
	t.Helper()
	var out []map[string]string
	for _, para := range strings.Split(strings.TrimSuffix(string(b), "\n\n"), "\n\n") {
		m := map[string]string{}
		last := ""
		for _, line := range strings.Split(para, "\n") {
			if strings.HasPrefix(line, " ") {
				m[last] += "\n" + line
				continue
			}
			k, v, ok := strings.Cut(line, ": ")
			if !ok {
				t.Fatalf("a stanza line %q", line)
			}
			m[k], last = v, k
		}
		out = append(out, m)
	}
	return out
}

// aptSigned splits a clearsigned InRelease into its text, undoing the
// dash-escaping, and fails on a framing the mirror would refuse
// (internal/format/apt/release.go, parseInRelease).
func aptSigned(t *testing.T, b []byte) []byte {
	t.Helper()
	head, rest, ok := bytes.Cut(b, []byte("\n\n"))
	sig := bytes.Index(rest, []byte("-----BEGIN PGP SIGNATURE-----\n"))
	if !ok || string(head) != "-----BEGIN PGP SIGNED MESSAGE-----\nHash: SHA512" || sig < 0 ||
		!bytes.HasSuffix(rest, []byte("-----END PGP SIGNATURE-----\n")) {
		t.Fatalf("not a clearsigned message:\n%s", b)
	}
	var text bytes.Buffer
	for _, line := range strings.SplitAfter(string(rest[:sig]), "\n") {
		text.WriteString(strings.TrimPrefix(line, "- "))
	}
	return text.Bytes()
}

func aptFileHashes(t *testing.T, tree string, o pkgObject) (b []byte, s256, s1, s512 string) {
	t.Helper()
	b = mustReadFile(t, filepath.Join(tree, o.File))
	a, c, d := sha256.Sum256(b), sha1.Sum(b), sha512.Sum512(b) //nolint:gosec // as the stanza
	return b, hex.EncodeToString(a[:]), hex.EncodeToString(c[:]), hex.EncodeToString(d[:])
}

// TestTheGeneratedAPTSuitesAreConsistent (spec §8): per copy, a suite whose
// Packages has the recorded number of stanzas and size, whose Packages.gz
// is that text, whose sampled stanzas name each .deb's file, size and
// hashes, whose Release lists both indexes' sizes and sha256 with
// Acquire-By-Hash, and whose InRelease is that Release clearsigned, to the
// recorded size. The manifest names what a client asks for: InRelease,
// the gzipped index by hash, and the .debs by their Filename.
func TestTheGeneratedAPTSuitesAreConsistent(t *testing.T) {
	dir := t.TempDir()
	tree := filepath.Join(dir, "tree")
	prof := mustAPTProfile(t, aptTinyProfile(t, dir))
	tr, err := writePkgSet(tree, aptFormat{}, prof, "apt-tiny", 1, warmSet, 2, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	shared := tr.Sets[warmSet].Shared
	if len(tr.Packages) != 4 || len(shared) != 8 {
		t.Fatalf("%d packages and %d shared objects, want 4 and 8", len(tr.Packages), len(shared))
	}
	for c := 1; c <= 2; c++ {
		suite := fmt.Sprintf("bench%d", c)
		inrel, gzObj, rel, plainObj := shared[4*(c-1)], shared[4*(c-1)+1], shared[4*(c-1)+2], shared[4*(c-1)+3]
		dists := "dists/" + suite + "/"
		if inrel.Path != dists+"InRelease" || inrel.Upstream != "/"+inrel.Path || rel.Path != dists+"Release" || rel.Upstream != "" ||
			plainObj.Path != dists+"main/binary-amd64/Packages" || plainObj.Upstream != "" ||
			gzObj.Path != dists+"main/binary-amd64/by-hash/SHA256/"+strings.TrimPrefix(gzObj.Digest, "sha256:") ||
			gzObj.Upstream != "/"+gzObj.Path || gzObj.File != "apt/"+dists+"main/binary-amd64/Packages.gz" {
			t.Errorf("%s: shared %+v", suite, shared[4*(c-1):4*c])
		}
		plain, _, _, _ := aptFileHashes(t, tree, plainObj)
		if int64(len(plain)) != prof.PackagesBytes {
			t.Errorf("%s: Packages is %d bytes, want %d", suite, len(plain), prof.PackagesBytes)
		}
		zr, err := gzip.NewReader(bytes.NewReader(mustReadFile(t, filepath.Join(tree, gzObj.File))))
		if err != nil {
			t.Fatal(err)
		}
		unzipped, err := io.ReadAll(zr)
		if err != nil || !bytes.Equal(unzipped, plain) {
			t.Errorf("%s: Packages.gz is not Packages (%v)", suite, err)
		}
		stanzas := aptStanzas(t, plain)
		if len(stanzas) != prof.Entries {
			t.Errorf("%s: %d stanzas, want %d", suite, len(stanzas), prof.Entries)
		}
		byName := map[string]map[string]string{}
		for _, s := range stanzas {
			byName[s["Package"]] = s
			if s["Architecture"] != "amd64" || s["Filename"] != aptFilename(s["Package"]) || len(s["SHA256"]) != 64 ||
				len(s["SHA1"]) != 40 || len(s["SHA512"]) != 128 || !strings.HasPrefix(s["Description"], aptSummary) {
				t.Errorf("%s: stanza %v", suite, s)
			}
		}

		// The release file: its table against the indexes, framed.
		rb, _, _, _ := aptFileHashes(t, tree, rel)
		ib, _, _, _ := aptFileHashes(t, tree, inrel)
		if int64(len(ib)) != prof.InReleaseBytes || !bytes.Equal(aptSigned(t, ib), rb) {
			t.Errorf("%s: InRelease of %d bytes (want %d), its text the Release: %v", suite, len(ib), prof.InReleaseBytes,
				bytes.Equal(aptSigned(t, ib), rb))
		}
		_, table, _ := strings.Cut(string(rb), "\nSHA256:\n")
		want := fmt.Sprintf(" %s %16d main/binary-amd64/Packages\n %s %16d main/binary-amd64/Packages.gz\nAcquire-By-Hash: yes\n",
			strings.TrimPrefix(plainObj.Digest, "sha256:"), plainObj.Size, strings.TrimPrefix(gzObj.Digest, "sha256:"), gzObj.Size)
		if table != want || !strings.Contains(string(rb), "\nSuite: "+suite+"\n") || strings.Contains(string(rb), "Valid-Until") {
			t.Errorf("%s: the SHA256 table is\n%s\nwant\n%s", suite, table, want)
		}
		for _, o := range []pkgObject{inrel, rel, plainObj, gzObj} {
			if _, s256, _, _ := aptFileHashes(t, tree, o); "sha256:"+s256 != o.Digest {
				t.Errorf("%s: the manifest's digest is not the file's", o.File)
			}
		}

		// The installs: InRelease and the index, then three .debs.
		for _, pk := range tr.packagesOf(warmSet)[2*(c-1) : 2*c] {
			if len(pk.Metadata) != 2 || pk.Metadata[0].Digest != inrel.Digest || pk.Metadata[1].Path != gzObj.Path || len(pk.Files) != aptDebsPerInstall ||
				pk.Name != suite+"/"+pk.Profile || pk.Copy != c {
				t.Errorf("%s: package %+v", suite, pk)
			}
			for _, deb := range pk.Files {
				b, s256, s1, s512 := aptFileHashes(t, tree, deb)
				s := byName[strings.TrimSuffix(aptLastSegment(deb.Path), "_1.0-1_amd64.deb")]
				if s == nil || s["Filename"] != deb.Path || deb.Upstream != "/"+deb.Path || deb.File != "apt/"+deb.Path ||
					s["Size"] != strconv.Itoa(len(b)) || int64(len(b)) != deb.Size || s["SHA256"] != s256 || "sha256:"+s256 != deb.Digest ||
					s["SHA1"] != s1 || s["SHA512"] != s512 {
					t.Errorf("%s: %s and its stanza %v disagree", suite, deb.Path, s)
				}
			}
		}
	}
	if docs, n := prof.rendered(); docs != 0 || n != 0 || prof.packages() != 2 {
		t.Errorf("rendered %d, %d; %d packages", docs, n, prof.packages())
	}
}

func aptLastSegment(p string) string { return p[strings.LastIndexByte(p, '/')+1:] }

func aptTestRand() *rand.Rand { return rand.New(rand.NewPCG(1, 2)) }

// TestTheCommittedAPTSuitesHaveTheRecordedSizes: the committed profiles
// generate an index and an InRelease of exactly the recorded sizes, and a
// Packages.gz within 5 % of the recorded one — gzip decides that size, and
// the descriptions' repeated phrases are tuned to bring it there.
func TestTheCommittedAPTSuitesHaveTheRecordedSizes(t *testing.T) {
	if testing.Short() {
		t.Skip("writes the full profile's 47 MB of .debs")
	}
	for _, name := range []string{"profiles/apt.json", "profiles/apt-small.json"} {
		p := mustAPTProfile(t, name)
		tr, err := writePkgSet(t.TempDir(), aptFormat{}, p, name, 1, warmSet, 1, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		s := tr.Sets[warmSet].Shared
		inrel, gz, plain := s[0], s[1], s[3]
		off := float64(gz.Size)/float64(p.PackagesGzBytes) - 1
		if inrel.Size != p.InReleaseBytes || plain.Size != p.PackagesBytes || off < -0.05 || off > 0.05 {
			t.Errorf("%s: InRelease %d (want %d), Packages %d (want %d), Packages.gz %d (recorded %d, %+.1f %%)", name,
				inrel.Size, p.InReleaseBytes, plain.Size, p.PackagesBytes, gz.Size, p.PackagesGzBytes, 100*off)
		}
	}
}

// TestAPTGenerationIsDeterministicAndRoundsAreDisjoint: the same seed gives
// the same digests and a second generation writes nothing, another seed
// gives other .debs, and a cold round's suites share no file and no digest
// with the warm set.
func TestAPTGenerationIsDeterministicAndRoundsAreDisjoint(t *testing.T) {
	dir := t.TempDir()
	prof := mustAPTProfile(t, aptTinyProfile(t, dir))
	digests := func(tree string, seed uint64, set string, out io.Writer) map[string]string {
		tr, err := writePkgSet(tree, aptFormat{}, prof, "apt-tiny", seed, set, 2, out)
		if err != nil {
			t.Fatal(err)
		}
		m := map[string]string{}
		for _, o := range tr.Sets[set].Shared {
			m[o.File] = o.Digest
		}
		for _, pk := range tr.packagesOf(set) {
			for _, o := range pk.objects() {
				m[o.File] = o.Digest
			}
		}
		return m
	}
	a := digests(filepath.Join(dir, "a"), 1, warmSet, io.Discard)
	var again strings.Builder
	a2 := digests(filepath.Join(dir, "a"), 1, warmSet, &again)
	b := digests(filepath.Join(dir, "b"), 1, warmSet, io.Discard)
	c := digests(filepath.Join(dir, "c"), 2, warmSet, io.Discard)
	cold := digests(filepath.Join(dir, "a"), 1, coldSet(1), io.Discard)
	if len(a) != 2*(4+6) {
		t.Fatalf("%d files, want 20 (two suites of four documents and six .debs)", len(a))
	}
	if !strings.Contains(again.String(), "generated 0 files") {
		t.Errorf("a second generation wrote again: %s", again.String())
	}
	seen := map[string]bool{}
	for file, d := range a {
		if b[file] != d || a2[file] != d {
			t.Errorf("%s: %s then %s from the same seed", file, d, b[file])
		}
		if c[file] == d {
			t.Errorf("%s: the same bytes from another seed", file)
		}
		seen[d] = true
	}
	for file, d := range cold {
		if _, ok := a[file]; ok || seen[d] || !strings.Contains(file, "cold1-bench") {
			t.Errorf("%s of the cold round is also in the warm set", file)
		}
	}
}

func TestAPTDescriptionsAndReleasesAreExact(t *testing.T) {
	var b bytes.Buffer
	for n := -1; n < 300; n++ {
		b.Reset()
		aptDescription(&b, n, aptTestRand())
		if b.Len() != max(n, 0) || strings.HasSuffix(b.String(), " ") || strings.Contains(b.String(), "\n \n") {
			t.Fatalf("aptDescription(%d) = %q (%d bytes)", n, b.String(), b.Len())
		}
	}
	idx := []pkgObject{{File: "apt/dists/s/main/binary-amd64/Packages", Size: 1, Digest: "sha256:" + strings.Repeat("a", 64)}}
	short, _ := aptRelease("s", idx, 0, aptTestRand())
	for size := int64(len(clearsign(short))); size < int64(len(clearsign(short)))+400; size++ {
		if _, in := aptRelease("s", idx, size, aptTestRand()); int64(len(in)) != size {
			t.Fatalf("aptRelease to %d bytes: %d", size, len(in))
		}
	}
}
