package main

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"regexp"
	"slices"
	"strings"
)

// The apt scenario's suites (bench packages spec §3): generated archives
// shaped by a profile of a real one. The profile records Ubuntu noble's
// main/binary-amd64 — how many packages its Packages index lists, the size
// of that index plain and gzipped, the size of the suite's InRelease — and
// the sizes of about fifty .debs spread across the index's distribution.
// The generator writes, per copy, one suite with an index of that many
// stanzas and that size, an InRelease of that size which lists the index in
// its SHA256 table, and a real .deb of the recorded size for each sampled
// package; the other stanzas are listed and never fetched.
//
// What an apt client asks a mirror for is the suite's InRelease, the index
// that InRelease names by hash, and the .debs: the mirror reads InRelease
// whole on every hit, resolves the index through its table, and serves a
// .deb it holds with sendfile. An install here is what a CI job's `apt-get
// update && apt-get install` does (coordinator's ruling K1): InRelease, the
// index by hash, then aptDebsPerInstall .debs.

// aptFormat is the apt package format of the bench.
type aptFormat struct{}

// aptDebsPerInstall is how many .debs one install fetches: a small, a
// middling and a large one of the sample (aptProfile.installs), as a CI job
// installs a few packages at a time. It is fixed, not a flag.
const aptDebsPerInstall = 3

// The component and architecture of every generated suite (spec §3.2): the
// scenario measures one index, as a client of one architecture reads it.
const (
	aptComponent = "main"
	aptArch      = "amd64"
	aptIndexDir  = aptComponent + "/binary-" + aptArch
	// aptVersion is every generated package's version.
	aptVersion = "1.0-1"
	// aptDate is the Date of every generated release file. There is no
	// Valid-Until: a bench suite never expires.
	aptDate = "Fri, 25 Sep 2026 00:00:00 UTC"
)

func (aptFormat) name() string           { return "apt" }
func (aptFormat) defaultProfile() string { return "profiles/apt.json" }
func (aptFormat) lockfile() bool         { return false }

// renderCache: the apt format has none (spec §6). An InRelease hit is read
// from the store whole each time, and an index or a .deb is sent from its
// file.
func (aptFormat) renderCache() renderCache { return renderCache{} }

// aptProfile is the shape of one real suite.
type aptProfile struct {
	V      int    `json:"v"`
	Source string `json:"source"`
	// Entries is the number of stanzas of the Packages index.
	Entries int `json:"entries"`
	// PackagesBytes and PackagesGzBytes are the sizes of the index, plain
	// and gzipped. The generator writes the plain one to exactly its size;
	// the gzip is what gzip makes of it, which lands near the recorded size
	// (the stanzas carry as many hashes as a real one does).
	PackagesBytes   int64 `json:"packages_bytes"`
	PackagesGzBytes int64 `json:"packages_gz_bytes"`
	// InReleaseBytes is the size of the suite's InRelease.
	InReleaseBytes int64 `json:"inrelease_bytes"`
	// Sample are the packages whose .debs are real files: a name and the
	// .deb's size.
	Sample []aptSampled `json:"sample"`
}

type aptSampled struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
}

// packages is the number of installs one copy holds: the sample, three
// .debs an install.
func (p *aptProfile) packages() int { return len(p.Sample) / aptDebsPerInstall }

// footprint: the index plain and gzipped, Release and InRelease of every
// copy, and each sampled .deb once (the copies of a set share their .debs'
// content, hard-linked).
func (p *aptProfile) footprint(copies int) int64 {
	var files int64
	for _, x := range p.Sample {
		files += x.Size
	}
	return int64(copies)*(p.PackagesBytes+p.PackagesGzBytes+2*p.InReleaseBytes) + files
}

// rendered: nothing goes through a render cache.
func (p *aptProfile) rendered() (int, int64) { return 0, 0 }

// installs deals the sample into installs of aptDebsPerInstall .debs: the
// sample sorted by size is cut into as many bands, and install i takes the
// i-th .deb of each band, so that every install fetches a small, a middling
// and a large one.
func (p *aptProfile) installs() [][]aptSampled {
	sorted := slices.Clone(p.Sample)
	slices.SortStableFunc(sorted, func(a, b aptSampled) int { return cmp.Compare(a.Size, b.Size) })
	n := len(sorted) / aptDebsPerInstall
	out := make([][]aptSampled, n)
	for i := range out {
		for band := range aptDebsPerInstall {
			out[i] = append(out[i], sorted[band*n+i])
		}
	}
	return out
}

// aptName is Debian's grammar of a package name (Debian Policy §5.6.1):
// lower case letters, digits, "+", "-" and ".", at least two characters,
// starting with a letter or a digit.
var aptName = regexp.MustCompile(`^[a-z0-9][a-z0-9+.-]+$`)

func (aptFormat) readProfile(path string) (pkgProfile, error) {
	b, _, err := readProfileBytes(path, "apt")
	if err != nil {
		return nil, err
	}
	var p aptProfile
	if err := json.Unmarshal(b, &p); err != nil {
		return nil, fmt.Errorf("loadgen: profile %s: %w", path, err)
	}
	switch {
	case len(p.Sample) < aptDebsPerInstall || len(p.Sample)%aptDebsPerInstall != 0:
		return nil, fmt.Errorf("loadgen: profile %s samples %d packages: an install is %d .debs, so the sample is a non-zero multiple of %d",
			path, len(p.Sample), aptDebsPerInstall, aptDebsPerInstall)
	case p.Entries < len(p.Sample):
		return nil, fmt.Errorf("loadgen: profile %s: an index of %d entries cannot list the %d sampled packages", path, p.Entries, len(p.Sample))
	case p.PackagesBytes <= 0 || p.PackagesGzBytes <= 0 || p.InReleaseBytes <= 0:
		return nil, fmt.Errorf("loadgen: profile %s needs the sizes of Packages, Packages.gz and InRelease", path)
	}
	seen := map[string]bool{}
	for _, x := range p.Sample {
		switch {
		case !aptName.MatchString(x.Name):
			return nil, fmt.Errorf("loadgen: profile %s: %q is not a Debian package name", path, x.Name)
		case seen[x.Name]:
			return nil, fmt.Errorf("loadgen: profile %s: %q appears twice", path, x.Name)
		case x.Size <= 0:
			return nil, fmt.Errorf("loadgen: profile %s: %q needs the size of its .deb", path, x.Name)
		}
		seen[x.Name] = true
	}
	return &p, nil
}

// aptFilename is where the pool keeps a package's .deb, relative to the
// archive's root, as Debian lays it out: pool/<component>/<initial>/
// <source>/<name>_<version>_<arch>.deb, the package being its own source.
func aptFilename(name string) string {
	return "pool/" + aptComponent + "/" + name[:1] + "/" + name + "/" + name + "_" + aptVersion + "_" + aptArch + ".deb"
}

// aptByHash is the by-hash path of an index of the suite, relative to the
// archive's root: what an Acquire-By-Hash client asks for.
func aptByHash(suite, digest string) string {
	return "dists/" + suite + "/" + aptIndexDir + "/by-hash/SHA256/" + strings.TrimPrefix(digest, "sha256:")
}

// aptTree is where the generator writes the archive, under the tree: the
// upstream serves the paths below it as they are.
const aptTree = "apt/"

func (aptFormat) generate(g *pkgGen, pp pkgProfile, set string, copies int) ([]pkgPackage, []pkgObject, error) {
	p := pp.(*aptProfile)
	var packages []pkgPackage
	var shared []pkgObject
	for c := 1; c <= copies; c++ {
		pk, sh, err := aptSuite(g, p, set, c)
		if err != nil {
			return nil, nil, err
		}
		packages, shared = append(packages, pk...), append(shared, sh...)
	}
	return packages, shared, nil
}

// aptSuite writes copy n of the profile as the suite benchStem(set, n):
// the sampled .debs, the index plain and gzipped, Release and InRelease.
// The shared objects are the suite's InRelease and its Packages.gz (asked
// for by hash), which are what an update fetches, then its Release and
// plain Packages, which the upstream also serves and nothing fetches.
func aptSuite(g *pkgGen, p *aptProfile, set string, n int) ([]pkgPackage, []pkgObject, error) {
	suite := benchStem(set, n)
	// The text of the index — the filler stanzas' names and hashes, the
	// descriptions — is a function of the seed and the suite.
	rnd := rand.New(rand.NewPCG(g.seed, pathSeed(aptTree+suite)))

	debs := map[string]pkgObject{}
	var stanzas []aptStanza
	for _, x := range p.Sample {
		name := suite + "-" + x.Name
		file := aptFilename(name)
		// The content's key leaves the copy out: the copies share it
		// (pkgGen.random).
		o, err := g.random(aptTree+file, aptTree+set+"/"+x.Name, x.Size, "sha1", "sha512")
		if err != nil {
			return nil, nil, err
		}
		o.Path, o.Upstream = file, "/"+file
		debs[x.Name] = o
		stanzas = append(stanzas, aptStanza{name: name, size: x.Size,
			sha1: o.Hashes["sha1"], sha256: strings.TrimPrefix(o.Digest, "sha256:"), sha512: o.Hashes["sha512"]})
	}
	for i := range p.Entries - len(p.Sample) {
		// A package listed and never fetched: sizes taken from the sample
		// in turn, hashes of the right form.
		stanzas = append(stanzas, aptStanza{name: fmt.Sprintf("%s-filler%05d", suite, i+1), size: p.Sample[i%len(p.Sample)].Size,
			sha1: randomHex(rnd, 20), sha256: randomHex(rnd, 32), sha512: randomHex(rnd, 64)})
	}
	slices.SortFunc(stanzas, func(a, b aptStanza) int { return strings.Compare(a.name, b.name) })

	plain := aptPackages(stanzas, p.PackagesBytes, rnd)
	gz, err := gzipped(plain)
	if err != nil {
		return nil, nil, err
	}
	dir := aptTree + "dists/" + suite + "/" + aptIndexDir + "/"
	packagesObj, err := g.document(dir+"Packages", plain)
	if err != nil {
		return nil, nil, err
	}
	packagesObj.Path = "dists/" + suite + "/" + aptIndexDir + "/Packages"
	gzObj, err := g.document(dir+"Packages.gz", gz)
	if err != nil {
		return nil, nil, err
	}
	gzObj.Path = aptByHash(suite, gzObj.Digest)
	gzObj.Upstream = "/" + gzObj.Path

	rel, inrel := aptRelease(suite, []pkgObject{packagesObj, gzObj}, p.InReleaseBytes, rnd)
	relObj, err := g.document(aptTree+"dists/"+suite+"/Release", rel)
	if err != nil {
		return nil, nil, err
	}
	relObj.Path = "dists/" + suite + "/Release"
	inrelObj, err := g.document(aptTree+"dists/"+suite+"/InRelease", inrel)
	if err != nil {
		return nil, nil, err
	}
	inrelObj.Path = "dists/" + suite + "/InRelease"
	inrelObj.Upstream = "/" + inrelObj.Path

	var packages []pkgPackage
	for _, install := range p.installs() {
		names := make([]string, len(install))
		files := make([]pkgObject, len(install))
		for i, x := range install {
			names[i], files[i] = x.Name, debs[x.Name]
		}
		profile := strings.Join(names, ", ")
		packages = append(packages, pkgPackage{Set: set, Name: suite + "/" + profile, Profile: profile, Copy: n,
			Metadata: []pkgObject{inrelObj, gzObj}, Files: files})
	}
	return packages, []pkgObject{inrelObj, gzObj, relObj, packagesObj}, nil
}

// randomHex is n random bytes in hex.
func randomHex(rnd *rand.Rand, n int) string {
	b := make([]byte, n)
	fillRandom(b, rnd)
	return hex.EncodeToString(b)
}

// gzipped is b compressed as an archive compresses its indexes: gzip -9,
// with no name and no time in the header, so that the same text gives the
// same bytes.
func gzipped(b []byte) ([]byte, error) {
	var out bytes.Buffer
	w, err := gzip.NewWriterLevel(&out, gzip.BestCompression)
	if err != nil {
		return nil, fmt.Errorf("loadgen: %w", err)
	}
	if _, err := w.Write(b); err != nil {
		return nil, fmt.Errorf("loadgen: %w", err)
	}
	if err := w.Close(); err != nil {
		return nil, fmt.Errorf("loadgen: %w", err)
	}
	return out.Bytes(), nil
}

// aptStanza is one package of the index.
type aptStanza struct {
	name                 string
	size                 int64
	sha1, sha256, sha512 string
}

// head is the stanza up to its Description: the fields an apt client and
// the mirror read (Package, Architecture, Filename, Size, SHA256) and the
// others a real stanza carries, its three hashes among them, which are most
// of what keeps a real index from compressing.
func (s *aptStanza) head() string {
	return "Package: " + s.name + "\nArchitecture: " + aptArch + "\nVersion: " + aptVersion +
		"\nPriority: optional\nSection: misc\nMaintainer: KissMirror bench <bench@kissmirror.invalid>" +
		fmt.Sprintf("\nInstalled-Size: %d", (s.size*3+1023)/1024) +
		"\nFilename: " + aptFilename(s.name) + fmt.Sprintf("\nSize: %d", s.size) +
		"\nSHA1: " + s.sha1 + "\nSHA256: " + s.sha256 + "\nSHA512: " + s.sha512 + "\nDescription: "
}

// aptSummary is the first line of every description, and the whole of one
// when the index has no room for more.
const aptSummary = "a package of the KissMirror bench"

// aptPackages writes the index to size bytes, or to the size of its
// stanzas with the shortest descriptions when that is larger: each stanza
// is its head, a description, and the blank line that ends it; the bytes
// the heads leave are spread over the descriptions, as a real index's
// long descriptions make most of it.
func aptPackages(stanzas []aptStanza, size int64, rnd *rand.Rand) []byte {
	heads := make([]string, len(stanzas))
	base := int64(0)
	for i := range stanzas {
		heads[i] = stanzas[i].head()
		base += int64(len(heads[i]) + len(aptSummary) + len("\n\n"))
	}
	extra := spread(size-base, len(stanzas))
	var b bytes.Buffer
	b.Grow(int(max(size, base)))
	for i := range stanzas {
		b.WriteString(heads[i])
		b.WriteString(aptSummary)
		aptDescription(&b, extra[i], rnd)
		b.WriteString("\n\n")
	}
	return b.Bytes()
}

// aptWords are what the long descriptions are made of, drawn at random:
// enough of them that the text compresses about as a real index's English
// does, few enough that it still compresses.
var aptWords = strings.Fields(`package library data files support tool tools for the and with of
a an to in is this that it provides contains development headers module modules plugin
plugins documentation runtime shared static binary binaries python perl ruby java rust go
server client daemon utility utilities program programs command line interface system
network kernel driver drivers font fonts theme icons language pack translations config
configuration service services test tests example examples manual pages html api bindings
extension extensions framework toolkit graphical desktop gnome kde xfce qt gtk web http
database sql storage file filesystem archive compression image audio video media stream
parser generator compiler debugger profiler editor viewer backend frontend core common
extra dev doc dbg transitional dummy metapackage version upstream debian ubuntu using
from by on or as be can used which also other more new all its such provide allows
implementation standard format formats based written simple fast small high level low
security crypto ssl tls key keys certificate authentication user users group access
cloud virtual machine container image images openstack hardware firmware boot loader`)

// aptPhrase is the chance, in percent, that a description's next word is
// the one after the last in aptWords rather than one drawn at random: the
// phrases a real index repeats from one description to another, which is
// what brings the generated index's gzip near the recorded size.
const aptPhrase = 45

// aptDescription writes n more bytes of a description after its summary:
// continuation lines of words, each line starting with a space, the last
// word cut to fit. Nothing when n is not positive.
func aptDescription(b *bytes.Buffer, n int, rnd *rand.Rand) {
	const width = 72
	if n <= 0 {
		return
	}
	// The first continuation line starts a new line; a byte short of that
	// goes on the summary line.
	if n < 3 {
		b.WriteString(strings.Repeat("x", n))
		return
	}
	b.WriteString("\n ")
	n -= 2
	line, at := 1, rnd.IntN(len(aptWords))
	for n > 0 {
		if rnd.IntN(100) < aptPhrase {
			at = (at + 1) % len(aptWords)
		} else {
			at = rnd.IntN(len(aptWords))
		}
		w := aptWords[at]
		sep := " "
		if line == 1 {
			sep = ""
		} else if line+1+len(w) > width && n > 3 {
			sep = "\n "
		}
		if len(sep)+len(w) > n {
			// The last word: cut to what is left, or, with no room for a
			// separator and a letter, the previous word lengthened.
			if n > len(sep) {
				b.WriteString(sep + w[:n-len(sep)])
			} else {
				b.WriteString(strings.Repeat("x", n))
			}
			return
		}
		b.WriteString(sep + w)
		n -= len(sep) + len(w)
		if sep == "\n " {
			line = 1 + len(w)
		} else {
			line += len(sep) + len(w)
		}
	}
}

// aptRelease writes the suite's Release and InRelease, InRelease being
// Release inside a clearsigned framing with a fixed placeholder signature
// (spec §3.2: the mirror checks the framing only, and no key exists). The
// SHA256 table lists the indexes, with Acquire-By-Hash: yes, so that the
// mirror fills by hash. InRelease is brought to size bytes as a real one is
// large: by an MD5Sum section of padding lines, which the mirror does not
// read (it reads SHA256 and SHA512 only), and the few bytes left by a
// longer Description.
func aptRelease(suite string, indexes []pkgObject, size int64, rnd *rand.Rand) (release, inRelease []byte) {
	var table strings.Builder
	table.WriteString("SHA256:\n")
	for _, o := range indexes {
		rel := strings.TrimPrefix(o.File, aptTree+"dists/"+suite+"/")
		fmt.Fprintf(&table, " %s %16d %s\n", strings.TrimPrefix(o.Digest, "sha256:"), o.Size, rel)
	}
	table.WriteString("Acquire-By-Hash: yes\n")
	head := "Origin: KissMirror bench\nLabel: KissMirror bench\nSuite: " + suite + "\nCodename: " + suite +
		"\nDate: " + aptDate + "\nArchitectures: " + aptArch + "\nComponents: " + aptComponent +
		"\nDescription: the KissMirror bench's suite " + suite
	build := func(padding int, more int) []byte {
		var b bytes.Buffer
		b.WriteString(head)
		b.WriteString(strings.Repeat(".", more))
		b.WriteString("\n")
		if padding > 0 {
			b.WriteString("MD5Sum:\n")
			for i := range padding {
				fmt.Fprintf(&b, " %s %16d main/bench-padding/%05d\n", randomHex(rnd, 16), 0, i+1)
			}
		}
		b.WriteString(table.String())
		return b.Bytes()
	}
	// One padding line is aptPadLine bytes, and the section's header 8.
	const aptPadLine = 1 + 32 + 1 + 16 + 1 + len("main/bench-padding/00000") + 1
	short := int64(len(clearsign(build(0, 0))))
	deficit := size - short
	lines := 0
	if deficit >= int64(len("MD5Sum:\n")+aptPadLine) {
		lines = int((deficit - int64(len("MD5Sum:\n"))) / int64(aptPadLine))
		deficit -= int64(len("MD5Sum:\n") + lines*aptPadLine)
	}
	release = build(lines, int(max(deficit, 0)))
	return release, clearsign(release)
}

// aptSignature is the placeholder signature block of every InRelease: the
// armour of a detached signature with text that is none, which the mirror
// passes through without reading (apt spec §2) and no bench client checks.
const aptSignature = `-----BEGIN PGP SIGNATURE-----

S2lzc01pcnJvciBiZW5jaDogdGhpcyBpcyBhIHBsYWNlaG9sZGVyLCBub3QgYSBzaWduYXR1cmUu
IE5vIGtleSBzaWduZWQgdGhpcyBzdWl0ZSwgYW5kIG5vIGNsaWVudCBvZiB0aGUgYmVuY2ggY2hl
Y2tzIGl0Lg==
=AAAA
-----END PGP SIGNATURE-----
`

// clearsign wraps a release file in the clearsigned framing of RFC 4880
// §7: the header, a blank line, the text dash-escaped, and the signature.
func clearsign(release []byte) []byte {
	var b bytes.Buffer
	b.WriteString("-----BEGIN PGP SIGNED MESSAGE-----\nHash: SHA512\n\n")
	for _, line := range strings.SplitAfter(string(release), "\n") {
		if strings.HasPrefix(line, "-") {
			b.WriteString("- ")
		}
		b.WriteString(line)
	}
	b.WriteString(aptSignature)
	return b.Bytes()
}
