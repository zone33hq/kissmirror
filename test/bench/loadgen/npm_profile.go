package main

import (
	"bytes"
	"crypto/sha1" //nolint:gosec // the dist.shasum of a version nobody downloads, as the registry writes one
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// The npm scenario's packages (bench packages spec §3): generated
// packuments shaped by a profile of real ones. The profile records, for a
// dozen packages across the range, the number of versions, the size of the
// full and of the abbreviated document the registry serves, and the size of
// the latest version's tarball; the generator writes documents of exactly
// those sizes, with the versions a real one has and the fields an installer
// reads, and one real tarball per package. The mirror's work on a packument
// hit — a render-cache lookup and a splice of every dist.tarball — grows
// with the document and its versions, which is what the shapes are for.

// npmFormat is the npm package format of the bench.
type npmFormat struct{}

// The npm render cache (internal/format/npm/npm.go: renderedDocs,
// renderedBytes): 256 rendered documents or 128 MiB, whichever is reached
// first. Repeated here rather than imported, as cacheHeader is.
const (
	npmRenderedDocs  = 256
	npmRenderedBytes = 128 << 20
)

func (npmFormat) name() string           { return "npm" }
func (npmFormat) defaultProfile() string { return "profiles/npm.json" }
func (npmFormat) lockfile() bool         { return true }
func (npmFormat) renderCache() renderCache {
	return renderCache{Documents: npmRenderedDocs, Bytes: npmRenderedBytes, What: "documents"}
}

// npmProfile is the shape of a set of real npm packages.
type npmProfile struct {
	V        int                 `json:"v"`
	Packages []npmProfilePackage `json:"packages"`
}

type npmProfilePackage struct {
	Name     string `json:"name"`
	Source   string `json:"source"`
	Versions int    `json:"versions"`
	// Full and Abbreviated are the sizes of the two documents, as served to
	// Accept: application/json and to npm's install Accept.
	Full        int64 `json:"full"`
	Abbreviated int64 `json:"abbreviated"`
	// Tarball is the size of the latest version's tarball.
	Tarball int64 `json:"tarball"`
}

func (p *npmProfile) packages() int { return len(p.Packages) }

// footprint: both documents of every copy, and each tarball once (the
// copies of a set share their tarballs' content, hard-linked).
func (p *npmProfile) footprint(copies int) int64 {
	var docs, files int64
	for _, x := range p.Packages {
		docs += x.Full + x.Abbreviated
		files += x.Tarball
	}
	return int64(copies)*docs + files
}

// rendered is the abbreviated documents, which are what an install asks for
// and what the render cache holds for the bench.
func (p *npmProfile) rendered() (int, int64) {
	var n int64
	for _, x := range p.Packages {
		n += x.Abbreviated
	}
	return len(p.Packages), n
}

// npmName is the grammar of a package name of the profile: npm's own
// (lower case, no leading dot or underscore), with or without a scope.
var npmName = regexp.MustCompile(`^(@[a-z0-9][a-z0-9._-]*/)?[a-z0-9][a-z0-9._-]*$`)

func (npmFormat) readProfile(path string) (pkgProfile, error) {
	b, _, err := readProfileBytes(path, "npm")
	if err != nil {
		return nil, err
	}
	var p npmProfile
	if err := json.Unmarshal(b, &p); err != nil {
		return nil, fmt.Errorf("loadgen: profile %s: %w", path, err)
	}
	if len(p.Packages) == 0 {
		return nil, fmt.Errorf("loadgen: profile %s names no package", path)
	}
	seen := map[string]bool{}
	for _, x := range p.Packages {
		switch {
		case !npmName.MatchString(x.Name):
			return nil, fmt.Errorf("loadgen: profile %s: %q is not an npm package name", path, x.Name)
		case seen[npmBenchName(warmSet, 1, x.Name)]:
			return nil, fmt.Errorf("loadgen: profile %s: %q appears twice", path, x.Name)
		case x.Versions < 1 || x.Full <= 0 || x.Abbreviated <= 0 || x.Tarball <= 0:
			return nil, fmt.Errorf("loadgen: profile %s: %q needs versions and the sizes of both documents and the tarball", path, x.Name)
		}
		seen[npmBenchName(warmSet, 1, x.Name)] = true
	}
	return &p, nil
}

// npmBenchName is the name of copy n of a profile's package in a set
// (spec §3.2): bench<c>-<name>, and for a scoped one @bench<c>-<scope>/<name>
// — the scope carries the copy, so that @babel/core and @angular/core stay
// two packages, and the name keeps its scoped shape.
func npmBenchName(set string, n int, name string) string {
	stem := benchStem(set, n)
	if scope, rest, ok := strings.Cut(strings.TrimPrefix(name, "@"), "/"); ok && strings.HasPrefix(name, "@") {
		return "@" + stem + "-" + scope + "/" + rest
	}
	return stem + "-" + name
}

// npmUnscoped is a name without its scope: what a tarball's file name
// starts with.
func npmUnscoped(name string) string {
	if i := strings.IndexByte(name, '/'); i >= 0 {
		return name[i+1:]
	}
	return name
}

// npmPlaceholder stands where the upstream's base URL goes in a stored
// document: the upstream puts the address it was asked at in its place on
// every answer (npm_upstream.go), as the registry writes its own host, and a
// client puts it back in place of the mirror's base before it hashes what it
// was served (npm_install.go). It is a URL, so a stored document is a valid
// packument on its own.
const npmPlaceholder = "http://kissmirror-bench.invalid"

// npmCreated is every date a generated document holds.
const npmCreated = "2026-09-25T00:00:00.000Z"

// npmVersion is the i-th version of a package, from 1.0.0 on; the last is
// the latest.
func npmVersion(i int) string { return fmt.Sprintf("%d.%d.%d", 1+i/100, (i/10)%10, i%10) }

func (npmFormat) generate(g *pkgGen, pp pkgProfile, set string, copies int) ([]pkgPackage, []pkgObject, error) {
	p := pp.(*npmProfile)
	var out []pkgPackage
	for c := 1; c <= copies; c++ {
		for _, x := range p.Packages {
			pk, err := npmPackage(g, x, set, c)
			if err != nil {
				return nil, nil, err
			}
			out = append(out, pk)
		}
	}
	return out, nil, nil
}

// npmPackage writes one package: its latest version's tarball, then its
// abbreviated and full documents, which quote the tarball's hashes.
func npmPackage(g *pkgGen, x npmProfilePackage, set string, n int) (pkgPackage, error) {
	name := npmBenchName(set, n, x.Name)
	latest := npmVersion(x.Versions - 1)
	file := npmUnscoped(name) + "-" + latest + ".tgz"
	// The content's key leaves the copy out: the copies share it (pkgGen.random).
	tarball, err := g.random("npm/"+name+"/-/"+file, "npm/"+set+"/"+x.Name+"/tarball", x.Tarball, "sha512", "sha1")
	if err != nil {
		return pkgPackage{}, err
	}
	tarball.Path, tarball.Upstream = name+"/-/"+file, "/"+name+"/-/"+file

	sha512sum, err := hex.DecodeString(tarball.Hashes["sha512"])
	if err != nil {
		return pkgPackage{}, fmt.Errorf("loadgen: %w", err)
	}
	d := npmDocs{name: name, versions: make([]npmDocVersion, x.Versions)}
	for i := range d.versions {
		v := npmDocVersion{version: npmVersion(i)}
		if i == x.Versions-1 {
			v.integrity = "sha512-" + base64.StdEncoding.EncodeToString(sha512sum)
			v.shasum = tarball.Hashes["sha1"]
		} else {
			// A version nobody downloads: hashes of the right form, of its
			// name, so that the document reads as the registry's does.
			key := []byte(name + "@" + v.version)
			s := sha512.Sum512(key)
			s1 := sha1.Sum(key) //nolint:gosec // see the import
			v.integrity = "sha512-" + base64.StdEncoding.EncodeToString(s[:])
			v.shasum = hex.EncodeToString(s1[:])
		}
		v.tarball = npmPlaceholder + "/" + name + "/-/" + npmUnscoped(name) + "-" + v.version + ".tgz"
		d.versions[i] = v
	}
	abbrev, full := d.render(x.Abbreviated, x.Full)
	ab, err := g.document("npm/"+name+"/abbreviated.json", abbrev)
	if err != nil {
		return pkgPackage{}, err
	}
	ab.Path, ab.Upstream, ab.Rendered = name, "/"+name, true
	fu, err := g.document("npm/"+name+"/full.json", full)
	if err != nil {
		return pkgPackage{}, err
	}
	// Nothing asks the mirror for the full document: no Upstream to count.
	fu.Path = name
	return pkgPackage{Set: set, Name: name, Profile: x.Name, Copy: n,
		Metadata: []pkgObject{ab, fu}, Files: []pkgObject{tarball}}, nil
}

// npmDocs is what a package's two documents are written from.
type npmDocs struct {
	name     string
	versions []npmDocVersion
}

type npmDocVersion struct {
	version, integrity, shasum, tarball string
	deps                                []byte // the dependencies object, the same in both documents
}

// render writes the abbreviated document to abbrevSize bytes and the full
// one to fullSize, as the registry derives the one from the other: the
// abbreviated one holds, per version, the name, the version, the
// dependencies and the dist; the full one holds the same and more. The
// abbreviated document is brought to its size with dependencies (what makes
// real ones large), the full one with each version's description. A size
// smaller than the document with nothing added gives that document.
func (d *npmDocs) render(abbrevSize, fullSize int64) (abbrev, full []byte) {
	for i := range d.versions {
		d.versions[i].deps = []byte("{}")
	}
	for i, extra := range spread(abbrevSize-int64(len(d.abbreviated())), len(d.versions)) {
		d.versions[i].deps = npmDeps(extra)
	}
	abbrev = d.abbreviated()
	descriptions := make([]int, len(d.versions))
	copy(descriptions, spread(fullSize-int64(len(d.full(descriptions))), len(d.versions)))
	return abbrev, d.full(descriptions)
}

// spread cuts total into n near-equal parts, the first ones one larger;
// nothing when total is not positive.
func spread(total int64, n int) []int {
	out := make([]int, n)
	if total <= 0 || n == 0 {
		return out
	}
	for i := range out {
		out[i] = int(total / int64(n))
		if int64(i) < total%int64(n) {
			out[i]++
		}
	}
	return out
}

// npmDepEntry is one generated dependency, "dep-00001":"^1.0.0".
const npmDepEntry = len(`"dep-00001":"^1.0.0"`)

// npmDeps is a dependencies object exactly 2+extra bytes long: entries of
// npmDepEntry bytes, the last one's name lengthened by what is left, or, for
// fewer bytes than one entry, spaces inside the braces (valid JSON, which
// the mirror copies as it is).
func npmDeps(extra int) []byte {
	if extra < npmDepEntry {
		return []byte("{" + strings.Repeat(" ", extra) + "}")
	}
	k := (extra + 1) / (npmDepEntry + 1) // k entries and k-1 commas
	left := extra - (k*(npmDepEntry+1) - 1)
	var b bytes.Buffer
	b.WriteByte('{')
	for j := 1; j <= k; j++ {
		if j > 1 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `"dep-%05d`, j%100000)
		if j == k {
			b.WriteString(strings.Repeat("x", left))
		}
		b.WriteString(`":"^1.0.0"`)
	}
	b.WriteByte('}')
	return b.Bytes()
}

// dist is a version's dist object, the same in both documents.
func (v *npmDocVersion) dist(b *bytes.Buffer) {
	b.WriteString(`"dist":{"integrity":"` + v.integrity + `","shasum":"` + v.shasum + `","tarball":"` + v.tarball + `"}`)
}

// abbreviated is the document npm install asks for.
func (d *npmDocs) abbreviated() []byte {
	var b bytes.Buffer
	latest := d.versions[len(d.versions)-1].version
	b.WriteString(`{"name":"` + d.name + `","modified":"` + npmCreated + `","dist-tags":{"latest":"` + latest + `"},"versions":{`)
	for i := range d.versions {
		v := &d.versions[i]
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(`"` + v.version + `":{"name":"` + d.name + `","version":"` + v.version + `","dependencies":`)
		b.Write(v.deps)
		b.WriteByte(',')
		v.dist(&b)
		b.WriteByte('}')
	}
	b.WriteString(`}}`)
	return b.Bytes()
}

// npmLorem is what descriptions are cut from: ASCII that JSON writes as it
// is, so a description grows the document by exactly its length.
const npmLorem = "Generated by the KissMirror bench to the size of a real packument. "

// full is the document npm view and the registry's web pages read, with
// each version's description descriptions[i] bytes long.
func (d *npmDocs) full(descriptions []int) []byte {
	var b bytes.Buffer
	latest := d.versions[len(d.versions)-1].version
	b.WriteString(`{"_id":"` + d.name + `","name":"` + d.name + `","description":"A package of the KissMirror bench",` +
		`"dist-tags":{"latest":"` + latest + `"},"versions":{`)
	for i := range d.versions {
		v := &d.versions[i]
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(`"` + v.version + `":{"name":"` + d.name + `","version":"` + v.version + `","description":"`)
		for n := descriptions[i]; n > 0; n -= min(n, len(npmLorem)) {
			b.WriteString(npmLorem[:min(n, len(npmLorem))])
		}
		b.WriteString(`","main":"index.js","license":"MIT","dependencies":`)
		b.Write(v.deps)
		b.WriteByte(',')
		v.dist(&b)
		b.WriteByte('}')
	}
	b.WriteString(`},"time":{"created":"` + npmCreated + `","modified":"` + npmCreated + `"`)
	for i := range d.versions {
		b.WriteString(`,"` + d.versions[i].version + `":"` + npmCreated + `"`)
	}
	b.WriteString(`},"license":"MIT","readme":"` + strconv.Itoa(len(d.versions)) + ` versions"}`)
	return b.Bytes()
}
