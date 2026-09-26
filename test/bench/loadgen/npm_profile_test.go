package main

import (
	"crypto/sha1" //nolint:gosec // the shasum the documents quote
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// npmTinyProfile writes a profile of three packages, one scoped, small
// enough for a unit test and with sizes the generator can reach exactly.
func npmTinyProfile(t *testing.T, dir string) string {
	t.Helper()
	p := filepath.Join(dir, "npm-tiny.json")
	if err := os.WriteFile(p, []byte(`{"v": 1, "packages": [
		{"name": "left-pad", "source": "test", "versions": 3, "full": 3000, "abbreviated": 1500, "tarball": 4000},
		{"name": "@scope/core", "source": "test", "versions": 12, "full": 20000, "abbreviated": 9000, "tarball": 70000},
		{"name": "tiny", "source": "test", "versions": 1, "full": 10, "abbreviated": 10, "tarball": 1}
	]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func mustNPMProfile(t *testing.T, path string) *npmProfile {
	t.Helper()
	p, err := npmFormat{}.readProfile(path)
	if err != nil {
		t.Fatal(err)
	}
	return p.(*npmProfile)
}

// TestTheCommittedNPMProfiles: npm.json has the twelve packages of spec
// §3.1, npm-small.json five of them as they are there, each recorded on
// 2026-09-25, and the embedded copies answer away from the repository.
func TestTheCommittedNPMProfiles(t *testing.T) {
	full := mustNPMProfile(t, "profiles/npm.json")
	small := mustNPMProfile(t, "profiles/npm-small.json")
	if len(full.Packages) != 12 || len(small.Packages) != 5 {
		t.Fatalf("%d and %d packages, want 12 and 5", len(full.Packages), len(small.Packages))
	}
	byName := map[string]npmProfilePackage{}
	for _, x := range full.Packages {
		byName[x.Name] = x
		if !strings.Contains(x.Source, "recorded 2026-09-25") || !strings.Contains(x.Source, "registry.npmjs.org") {
			t.Errorf("%s: source %q", x.Name, x.Source)
		}
		if x.Abbreviated >= x.Full {
			t.Errorf("%s: the abbreviated document (%d) is not smaller than the full one (%d)", x.Name, x.Abbreviated, x.Full)
		}
	}
	for _, want := range []string{"lodash", "express", "chalk", "react", "webpack", "eslint", "@types/node", "typescript", "next", "aws-sdk", "@babel/core", "@angular/core"} {
		if _, ok := byName[want]; !ok {
			t.Errorf("npm.json has no %s", want)
		}
	}
	scoped := 0
	for _, x := range small.Packages {
		if byName[x.Name] != x {
			t.Errorf("npm-small's %s is not npm.json's", x.Name)
		}
		if strings.HasPrefix(x.Name, "@") {
			scoped++
		}
	}
	if scoped == 0 {
		t.Error("npm-small.json has no scoped package: the laptop would not exercise %2f")
	}
	t.Chdir(t.TempDir())
	for _, name := range []string{"npm-small", "profiles/npm-small.json"} {
		if p := mustNPMProfile(t, name); len(p.Packages) != 5 {
			t.Errorf("%s: the embedded npm-small has %d packages", name, len(p.Packages))
		}
	}
	if _, err := (npmFormat{}).readProfile("profiles/oci-small.json"); err == nil {
		t.Error("an oci profile was read as npm's")
	}
}

func TestAnNPMProfileIsChecked(t *testing.T) {
	dir := t.TempDir()
	for name, body := range map[string]string{
		"version": `{"v": 2, "packages": [{"name": "a", "versions": 1, "full": 1, "abbreviated": 1, "tarball": 1}]}`,
		"empty":   `{"v": 1, "packages": []}`,
		"name":    `{"v": 1, "packages": [{"name": "Upper", "versions": 1, "full": 1, "abbreviated": 1, "tarball": 1}]}`,
		"twice":   `{"v": 1, "packages": [{"name": "a", "versions": 1, "full": 1, "abbreviated": 1, "tarball": 1}, {"name": "a", "versions": 1, "full": 1, "abbreviated": 1, "tarball": 1}]}`,
		"sizes":   `{"v": 1, "packages": [{"name": "a", "versions": 0, "full": 1, "abbreviated": 1, "tarball": 1}]}`,
	} {
		p := filepath.Join(dir, name+".json")
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := (npmFormat{}).readProfile(p); err == nil {
			t.Errorf("%s: the profile was accepted", name)
		}
	}
}

func TestNPMBenchNames(t *testing.T) {
	for _, c := range []struct {
		set  string
		n    int
		name string
		want string
	}{
		{warmSet, 1, "lodash", "bench1-lodash"},
		{warmSet, 2, "@babel/core", "@bench2-babel/core"},
		{coldSet(3), 1, "@angular/core", "@cold3-bench1-angular/core"},
		{coldSet(3), 4, "next", "cold3-bench4-next"},
	} {
		if got := npmBenchName(c.set, c.n, c.name); got != c.want || !npmName.MatchString(got) {
			t.Errorf("npmBenchName(%s, %d, %s) = %s, want %s", c.set, c.n, c.name, got, c.want)
		}
	}
}

// npmDoc is what the tests read of a generated document.
type npmDoc struct {
	Name     string            `json:"name"`
	DistTags map[string]string `json:"dist-tags"`
	Versions map[string]struct {
		Name         string            `json:"name"`
		Version      string            `json:"version"`
		Description  *string           `json:"description"`
		Dependencies map[string]string `json:"dependencies"`
		Dist         struct {
			Integrity string `json:"integrity"`
			Shasum    string `json:"shasum"`
			Tarball   string `json:"tarball"`
		} `json:"dist"`
	} `json:"versions"`
	Time map[string]string `json:"time"`
}

func readNPMDoc(t *testing.T, tree string, o pkgObject) (npmDoc, map[string]json.RawMessage) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(tree, o.File))
	if err != nil {
		t.Fatal(err)
	}
	var d npmDoc
	var top map[string]json.RawMessage
	if err := json.Unmarshal(b, &d); err != nil {
		t.Fatalf("%s: %v", o.File, err)
	}
	if err := json.Unmarshal(b, &top); err != nil {
		t.Fatal(err)
	}
	return d, top
}

// TestTheGeneratedPackumentsAreValid: each package's two documents are
// valid JSON of the recorded sizes, list the recorded number of versions
// with the latest as the dist-tag, give every version a tarball on the
// placeholder host with a well-formed integrity and shasum, quote the
// latest tarball's own sha512 and sha1, and the abbreviated document is the
// full one's subset, as the registry derives it.
func TestTheGeneratedPackumentsAreValid(t *testing.T) {
	dir := t.TempDir()
	tree := filepath.Join(dir, "tree")
	prof := mustNPMProfile(t, npmTinyProfile(t, dir))
	tr, err := writePkgSet(tree, npmFormat{}, prof, "npm-tiny", 1, warmSet, 1, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if len(tr.Packages) != 3 {
		t.Fatalf("%d packages", len(tr.Packages))
	}
	for i, pk := range tr.Packages {
		x := prof.Packages[i]
		ab, fu, tb := pk.Metadata[0], pk.Metadata[1], pk.Files[0]
		if pk.Name != npmBenchName(warmSet, 1, x.Name) || ab.Path != pk.Name || ab.Upstream != "/"+pk.Name || !ab.Rendered ||
			fu.Upstream != "" || fu.Rendered || tb.Path != pk.Name+"/-/"+npmUnscoped(pk.Name)+"-"+npmVersion(x.Versions-1)+".tgz" ||
			tb.Upstream != "/"+tb.Path {
			t.Errorf("%s: objects %+v %+v %+v", x.Name, ab, fu, tb)
		}
		if x.Name != "tiny" && (ab.Size != x.Abbreviated || fu.Size != x.Full) {
			t.Errorf("%s: documents of %d and %d bytes, the profile says %d and %d", x.Name, ab.Size, fu.Size, x.Abbreviated, x.Full)
		}
		if tb.Size != x.Tarball {
			t.Errorf("%s: a tarball of %d bytes, want %d", x.Name, tb.Size, x.Tarball)
		}
		tarball, err := os.ReadFile(filepath.Join(tree, tb.File))
		if err != nil {
			t.Fatal(err)
		}
		s512, s1 := sha512.Sum512(tarball), sha1.Sum(tarball) //nolint:gosec // as the document
		abd, abTop := readNPMDoc(t, tree, ab)
		fud, fuTop := readNPMDoc(t, tree, fu)
		latest := npmVersion(x.Versions - 1)
		for _, d := range []npmDoc{abd, fud} {
			if d.Name != pk.Name || len(d.Versions) != x.Versions || d.DistTags["latest"] != latest {
				t.Errorf("%s: name %s, %d versions, latest %s", x.Name, d.Name, len(d.Versions), d.DistTags["latest"])
			}
			for v, e := range d.Versions {
				sum, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(e.Dist.Integrity, "sha512-"))
				if err != nil || len(sum) != 64 || len(e.Dist.Shasum) != 40 ||
					e.Dist.Tarball != npmPlaceholder+"/"+pk.Name+"/-/"+npmUnscoped(pk.Name)+"-"+v+".tgz" {
					t.Errorf("%s@%s: dist %+v", x.Name, v, e.Dist)
				}
			}
			l := d.Versions[latest].Dist
			if l.Integrity != "sha512-"+base64.StdEncoding.EncodeToString(s512[:]) || l.Shasum != hex.EncodeToString(s1[:]) {
				t.Errorf("%s: the latest dist %+v does not hash the tarball", x.Name, l)
			}
		}
		for _, k := range []string{"_id", "time", "readme"} {
			if _, ok := abTop[k]; ok {
				t.Errorf("%s: the abbreviated document holds %s", x.Name, k)
			}
			if _, ok := fuTop[k]; !ok {
				t.Errorf("%s: the full document has no %s", x.Name, k)
			}
		}
		for v, e := range abd.Versions {
			f := fud.Versions[v]
			if e.Description != nil || f.Description == nil || e.Dist != f.Dist || len(e.Dependencies) != len(f.Dependencies) {
				t.Errorf("%s@%s: abbreviated %+v, full %+v", x.Name, v, e, f)
			}
		}
		if x.Name == "@scope/core" && len(abd.Versions[latest].Dependencies) == 0 {
			t.Errorf("%s: 9000 bytes of abbreviated document and no dependency", x.Name)
		}
	}
	docs, bytes := prof.rendered()
	if docs != 3 || bytes != 10510 || prof.packages() != 3 {
		t.Errorf("rendered = %d, %d", docs, bytes)
	}
}

// TestNPMGenerationIsDeterministicAndRoundsAreDisjoint: the same seed gives
// the same digests, another seed others, and a cold round's packages share
// no name and no digest with the warm set.
func TestNPMGenerationIsDeterministicAndRoundsAreDisjoint(t *testing.T) {
	dir := t.TempDir()
	prof := mustNPMProfile(t, npmTinyProfile(t, dir))
	digests := func(tree string, seed uint64, set string) map[string]string {
		tr, err := writePkgSet(tree, npmFormat{}, prof, "npm-tiny", seed, set, 2, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for _, pk := range tr.packagesOf(set) {
			for _, o := range pk.objects() {
				out[o.File] = o.Digest
			}
		}
		return out
	}
	a := digests(filepath.Join(dir, "a"), 1, warmSet)
	b := digests(filepath.Join(dir, "b"), 1, warmSet)
	c := digests(filepath.Join(dir, "c"), 2, warmSet)
	cold := digests(filepath.Join(dir, "a"), 1, coldSet(1))
	if len(a) != 18 {
		t.Fatalf("%d objects, want 18 (two copies of three packages, three objects each)", len(a))
	}
	seen := map[string]bool{}
	for file, d := range a {
		if b[file] != d {
			t.Errorf("%s: %s then %s from the same seed", file, d, b[file])
		}
		if strings.HasSuffix(file, ".tgz") && c[file] == d {
			t.Errorf("%s: the same tarball from another seed", file)
		}
		seen[d] = true
	}
	for file, d := range cold {
		if _, ok := a[file]; ok || seen[d] {
			t.Errorf("%s of the cold round is also in the warm set", file)
		}
	}
}

func TestNPMDeps(t *testing.T) {
	for extra := 0; extra < 200; extra++ {
		b := npmDeps(extra)
		var m map[string]string
		if len(b) != 2+extra || json.Unmarshal(b, &m) != nil {
			t.Fatalf("npmDeps(%d) = %q (%d bytes)", extra, b, len(b))
		}
	}
	if got := spread(10, 4); got[0] != 3 || got[1] != 3 || got[2] != 2 || got[3] != 2 {
		t.Errorf("spread(10, 4) = %v", got)
	}
	if got := spread(-5, 2); got[0] != 0 || got[1] != 0 {
		t.Errorf("spread(-5, 2) = %v", got)
	}
}

// TestNPMWorkingSets: the render cache is the mirror's (256 documents,
// 128 MiB), and overflow is reached by bytes on the full profile, whose
// abbreviated documents are about 46 MiB a copy (six copies), and by count
// on the small one, five documents of about 2 MiB a copy (103 copies).
func TestNPMWorkingSets(t *testing.T) {
	f := npmFormat{}
	if rc := f.renderCache(); rc.Documents != 256 || rc.Bytes != 128<<20 || f.defaultProfile() != "profiles/npm.json" || !f.lockfile() {
		t.Errorf("render cache %+v, profile %s, lockfile %v", rc, f.defaultProfile(), f.lockfile())
	}
	for profile, want := range map[string]int{"profiles/npm.json": 6, "profiles/npm-small.json": 103} {
		p := mustNPMProfile(t, profile)
		if n, err := copiesFor(f, p, workingSetOverflow); n != want || err != nil {
			t.Errorf("%s: overflow at %d copies (%v), want %d", profile, n, err, want)
		}
		if n, _ := copiesFor(f, p, workingSetFit); n != 1 {
			t.Errorf("%s: fit at %d copies", profile, n)
		}
	}
}
