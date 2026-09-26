package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// pypiTinyProfile writes a profile of three projects small enough for a
// unit test: a pure-Python one with its sizes reachable exactly, a binary
// one with more wheels in a release than python and platform pairs (build
// numbers), and one whose recorded page is smaller than its entries.
func pypiTinyProfile(t *testing.T, dir string) string {
	t.Helper()
	p := filepath.Join(dir, "pypi-tiny.json")
	if err := os.WriteFile(p, []byte(`{"v": 1, "projects": [
		{"name": "tiny-requests", "source": "test", "files": 5, "versions": 3, "page": 6000, "wheel_tag": "py3-none-any", "wheel": 4000, "metadata": 900},
		{"name": "native", "source": "test", "files": 70, "versions": 1, "page": 60000, "wheel_tag": "cp312-cp312-manylinux_2_28_x86_64", "wheel": 70000, "metadata": 3000},
		{"name": "small", "source": "test", "files": 2, "versions": 2, "page": 10, "wheel_tag": "py3-none-any", "wheel": 1, "metadata": 1}
	]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func mustPyPIProfile(t *testing.T, path string) *pypiProfile {
	t.Helper()
	p, err := pypiFormat{}.readProfile(path)
	if err != nil {
		t.Fatal(err)
	}
	return p.(*pypiProfile)
}

// TestTheCommittedPyPIProfiles: pypi.json has the ten projects of spec
// §3.1, pypi-small.json five of them as they are there, each recorded from
// pypi.org on 2026-09-25, and the embedded copies answer away from the
// repository.
func TestTheCommittedPyPIProfiles(t *testing.T) {
	full := mustPyPIProfile(t, "profiles/pypi.json")
	small := mustPyPIProfile(t, "profiles/pypi-small.json")
	if len(full.Projects) != 10 || len(small.Projects) != 5 {
		t.Fatalf("%d and %d projects, want 10 and 5", len(full.Projects), len(small.Projects))
	}
	byName := map[string]pypiProfileProject{}
	for _, x := range full.Projects {
		byName[x.Name] = x
		if !strings.Contains(x.Source, "recorded 2026-09-25") || !strings.Contains(x.Source, "https://pypi.org/simple/"+x.Name+"/") {
			t.Errorf("%s: source %q", x.Name, x.Source)
		}
	}
	for _, want := range []string{"requests", "urllib3", "numpy", "pandas", "django", "boto3", "botocore", "cryptography", "torch"} {
		if _, ok := byName[want]; !ok {
			t.Errorf("pypi.json has no %s", want)
		}
	}
	if byName["torch"].Wheel < 100<<20 || byName["botocore"].Files < 1000 || byName["boto3"].Files < 1000 {
		t.Errorf("the heavy wheel and the pages of thousands of files are missing: %+v", byName)
	}
	for _, x := range small.Projects {
		if byName[x.Name] != x {
			t.Errorf("pypi-small's %s is not pypi.json's", x.Name)
		}
	}
	t.Chdir(t.TempDir())
	for _, name := range []string{"pypi-small", "profiles/pypi-small.json"} {
		if p := mustPyPIProfile(t, name); len(p.Projects) != 5 {
			t.Errorf("%s: the embedded pypi-small has %d projects", name, len(p.Projects))
		}
	}
	if _, err := (pypiFormat{}).readProfile("profiles/npm-small.json"); err == nil {
		t.Error("an npm profile was read as pypi's")
	}
}

func TestAPyPIProfileIsChecked(t *testing.T) {
	dir := t.TempDir()
	ok := `"files": 2, "versions": 1, "page": 1, "wheel_tag": "py3-none-any", "wheel": 1, "metadata": 1`
	for name, body := range map[string]string{
		"version": `{"v": 2, "projects": [{"name": "a", ` + ok + `}]}`,
		"empty":   `{"v": 1, "projects": []}`,
		"name":    `{"v": 1, "projects": [{"name": "Django", ` + ok + `}]}`,
		"under":   `{"v": 1, "projects": [{"name": "a_b", ` + ok + `}]}`,
		"twice":   `{"v": 1, "projects": [{"name": "a", ` + ok + `}, {"name": "a", ` + ok + `}]}`,
		"tag":     `{"v": 1, "projects": [{"name": "a", "files": 2, "versions": 1, "page": 1, "wheel_tag": "py3", "wheel": 1, "metadata": 1}]}`,
		"files":   `{"v": 1, "projects": [{"name": "a", "files": 1, "versions": 2, "page": 1, "wheel_tag": "py3-none-any", "wheel": 1, "metadata": 1}]}`,
		"sizes":   `{"v": 1, "projects": [{"name": "a", "files": 2, "versions": 1, "page": 1, "wheel_tag": "py3-none-any", "wheel": 1, "metadata": 0}]}`,
	} {
		p := filepath.Join(dir, name+".json")
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := (pypiFormat{}).readProfile(p); err == nil {
			t.Errorf("%s: the profile was accepted", name)
		}
	}
}

// pypiDoc is what the tests read of a generated page.
type pypiDoc struct {
	Name     string   `json:"name"`
	Versions []string `json:"versions"`
	Meta     struct {
		APIVersion string `json:"api-version"`
	} `json:"meta"`
	Files []struct {
		Filename     string            `json:"filename"`
		URL          string            `json:"url"`
		Hashes       map[string]string `json:"hashes"`
		CoreMetadata json.RawMessage   `json:"core-metadata"`
		DistInfo     json.RawMessage   `json:"data-dist-info-metadata"`
		Size         int64             `json:"size"`
		Yanked       bool              `json:"yanked"`
	} `json:"files"`
}

func readPyPIDoc(t *testing.T, b []byte) pypiDoc {
	t.Helper()
	var d pypiDoc
	if err := json.Unmarshal(b, &d); err != nil {
		t.Fatal(err)
	}
	return d
}

// pypiMirrorRender is the mirror's JSON rendering of a JSON upstream's page
// (internal/format/pypi/render.go, RenderJSON), written again from its
// description: the document and each file entry decoded as objects and
// encoded again by Go — keys sorted, compact, <, > and & escaped — with
// each entry's url resolved against the page's URL and replaced by
// ../../files/<upstream>/<project>/<file>#sha256=<hex>. It checks, without
// the binary, that a page's served.json is what the mirror will serve.
func pypiMirrorRender(t *testing.T, upstream []byte, pageURL, upstreamName, project string) []byte {
	t.Helper()
	out, err := pypiRenderAsMirror(upstream, pageURL, upstreamName, project)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// pypiRenderAsMirror is pypiMirrorRender for a handler, which cannot stop
// a test.
func pypiRenderAsMirror(upstream []byte, pageURL, upstreamName, project string) ([]byte, error) {
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(upstream, &doc); err != nil {
		return nil, err
	}
	var files []map[string]json.RawMessage
	if err := json.Unmarshal(doc["files"], &files); err != nil {
		return nil, err
	}
	base, err := url.Parse(pageURL)
	if err != nil {
		return nil, err
	}
	for _, f := range files {
		var name, href string
		var hashes map[string]string
		if json.Unmarshal(f["filename"], &name) != nil || json.Unmarshal(f["url"], &href) != nil || json.Unmarshal(f["hashes"], &hashes) != nil {
			return nil, fmt.Errorf("an entry of %s is not readable", project)
		}
		ref, err := url.Parse(href)
		if err != nil || base.ResolveReference(ref).Host != base.Host {
			return nil, fmt.Errorf("%s: url %q is not on the upstream's host", name, href)
		}
		link, _ := json.Marshal("../../files/" + upstreamName + "/" + project + "/" + name + "#sha256=" + hashes["sha256"])
		f["url"] = link
	}
	if doc["files"], err = json.Marshal(files); err != nil {
		return nil, err
	}
	return json.Marshal(doc)
}

// TestTheGeneratedPagesAreValid: each project's upstream page is valid PEP
// 691 JSON of the recorded size, lists the recorded files and versions
// under unique names, quotes the chosen wheel's own sha256 and its
// .metadata's, with a url that resolves to where the upstream keeps it;
// served.json is the mirror's rendering of it; the wheel and the .metadata
// have the recorded sizes.
func TestTheGeneratedPagesAreValid(t *testing.T) {
	dir := t.TempDir()
	tree := filepath.Join(dir, "tree")
	prof := mustPyPIProfile(t, pypiTinyProfile(t, dir))
	tr, err := writePkgSet(tree, pypiFormat{}, prof, "pypi-tiny", 1, warmSet, 1, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if len(tr.Packages) != 3 {
		t.Fatalf("%d packages", len(tr.Packages))
	}
	for i, pk := range tr.Packages {
		x := prof.Projects[i]
		served, meta, up, wheel := pk.Metadata[pypiServed], pk.Metadata[pypiCoreMetadata], pk.Metadata[pypiUpstreamPage], pk.Files[0]
		if pk.Name != "bench1-"+x.Name || served.Path != "simple/"+pk.Name+"/" || served.Upstream != "/simple/"+pk.Name+"/" || !served.Rendered ||
			up.Upstream != "" || up.Rendered || meta.Rendered || meta.Path != wheel.Path+".metadata" || meta.Upstream != wheel.Upstream+".metadata" ||
			!strings.HasPrefix(wheel.Path, "files/seed/"+pk.Name+"/") || !strings.HasPrefix(wheel.Upstream, "/packages/") {
			t.Errorf("%s: objects %+v", x.Name, pk)
		}
		if x.Name != "small" && (up.Size != x.Page || meta.Size != x.Metadata) {
			t.Errorf("%s: a page of %d bytes and metadata of %d, the profile says %d and %d", x.Name, up.Size, meta.Size, x.Page, x.Metadata)
		}
		if wheel.Size != x.Wheel {
			t.Errorf("%s: a wheel of %d bytes, want %d", x.Name, wheel.Size, x.Wheel)
		}
		upBody := mustReadFile(t, filepath.Join(tree, up.File))
		d := readPyPIDoc(t, upBody)
		if d.Name != pk.Name || len(d.Files) != x.Files || len(d.Versions) != x.Versions || d.Meta.APIVersion != "1.1" {
			t.Errorf("%s: name %s, %d files, %d versions, api %s", x.Name, d.Name, len(d.Files), len(d.Versions), d.Meta.APIVersion)
		}
		seen := map[string]bool{}
		chosen := 0
		for _, f := range d.Files {
			if seen[f.Filename] || !strings.HasPrefix(f.Filename, strings.ReplaceAll(pk.Name, "-", "_")+"-") || len(f.Hashes["sha256"]) != 64 {
				t.Errorf("%s: entry %s", x.Name, f.Filename)
			}
			seen[f.Filename] = true
			if string(f.CoreMetadata) != string(f.DistInfo) {
				t.Errorf("%s: the two spellings of core-metadata differ", f.Filename)
			}
			if f.Filename != wheel.Path[strings.LastIndex(wheel.Path, "/")+1:] {
				continue
			}
			chosen++
			wb := mustReadFile(t, filepath.Join(tree, wheel.File))
			mb := mustReadFile(t, filepath.Join(tree, meta.File))
			ws, ms := sha256.Sum256(wb), sha256.Sum256(mb)
			if f.Hashes["sha256"] != hex.EncodeToString(ws[:]) || string(f.CoreMetadata) != `{"sha256":"`+hex.EncodeToString(ms[:])+`"}` ||
				f.Size != x.Wheel {
				t.Errorf("%s: the chosen wheel's entry %+v does not describe it", x.Name, f)
			}
			base, _ := url.Parse("http://upstream.test" + served.Upstream)
			ref, _ := url.Parse(f.URL)
			if u := base.ResolveReference(ref); u.Host != "upstream.test" || u.Path != wheel.Upstream {
				t.Errorf("%s: url %s resolves to %s, want %s", x.Name, f.URL, u, wheel.Upstream)
			}
		}
		if chosen != 1 {
			t.Errorf("%s: the chosen wheel is listed %d times", x.Name, chosen)
		}
		want := pypiMirrorRender(t, upBody, "http://upstream.test"+served.Upstream, "seed", pk.Name)
		if got := mustReadFile(t, filepath.Join(tree, served.File)); string(got) != string(want) {
			t.Errorf("%s: served.json is not the mirror's rendering of the page:\n%.300s\n%.300s", x.Name, got, want)
		}
		if !strings.HasPrefix(string(mustReadFile(t, filepath.Join(tree, meta.File))), "Metadata-Version: 2.4\nName: "+pk.Name+"\n") {
			t.Errorf("%s: the .metadata does not start as core metadata does", x.Name)
		}
	}
	docs, bytes := prof.rendered()
	if docs != 3 || bytes != 66010 || prof.packages() != 3 {
		t.Errorf("rendered = %d, %d", docs, bytes)
	}
}

// TestPyPIGenerationIsDeterministicAndRoundsAreDisjoint: the same seed
// gives the same digests, another seed another wheel, and a cold round's
// projects share no name and no digest with the warm set.
func TestPyPIGenerationIsDeterministicAndRoundsAreDisjoint(t *testing.T) {
	dir := t.TempDir()
	prof := mustPyPIProfile(t, pypiTinyProfile(t, dir))
	digests := func(tree string, seed uint64, set string) map[string]string {
		tr, err := writePkgSet(tree, pypiFormat{}, prof, "pypi-tiny", seed, set, 2, io.Discard)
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
	if len(a) != 24 {
		t.Fatalf("%d objects, want 24 (two copies of three projects, four objects each)", len(a))
	}
	seen := map[string]bool{}
	for file, d := range a {
		if b[file] != d {
			t.Errorf("%s: %s then %s from the same seed", file, d, b[file])
		}
		if strings.HasSuffix(file, ".whl") && c[file] == d {
			t.Errorf("%s: the same wheel from another seed", file)
		}
		seen[d] = true
	}
	for file, d := range cold {
		if _, ok := a[file]; ok || seen[d] {
			t.Errorf("%s of the cold round is also in the warm set", file)
		}
	}
}

// TestPyPIWorkingSets: the render cache is the mirror's (256 pages, no
// byte bound), and overflow is reached by count: 52 copies of the ten
// projects, 103 of the five small ones.
func TestPyPIWorkingSets(t *testing.T) {
	f := pypiFormat{}
	if rc := f.renderCache(); rc.Documents != 256 || rc.Bytes != 0 || rc.What != "projects" || f.defaultProfile() != "profiles/pypi.json" || f.lockfile() {
		t.Errorf("render cache %+v, profile %s, lockfile %v", rc, f.defaultProfile(), f.lockfile())
	}
	for profile, want := range map[string]int{"profiles/pypi.json": 52, "profiles/pypi-small.json": 103} {
		p := mustPyPIProfile(t, profile)
		if n, err := copiesFor(f, p, workingSetOverflow); n != want || err != nil {
			t.Errorf("%s: overflow at %d copies (%v), want %d", profile, n, err, want)
		}
		if n, _ := copiesFor(f, p, workingSetFit); n != 1 {
			t.Errorf("%s: fit at %d copies", profile, n)
		}
	}
}

// TestTheCommittedPyPIPagesReachTheirSizes: every project of pypi.json
// generates a page of exactly its recorded size, so that the generator's
// entries are no larger than pypi.org's.
func TestTheCommittedPyPIPagesReachTheirSizes(t *testing.T) {
	for _, x := range mustPyPIProfile(t, "profiles/pypi.json").Projects {
		versions := make([]string, x.Versions)
		for i := range versions {
			versions[i] = npmVersion(i)
		}
		project := pypiBenchName(coldSet(10), 99, x.Name)
		wheel := pypiDist(project) + "-" + versions[len(versions)-1] + "-" + x.WheelTag + ".whl"
		p := pypiPage{project: project, versions: versions,
			entries: pypiEntries(project, versions, x, wheel, strings.Repeat("a", 64), x.Wheel, strings.Repeat("b", 64))}
		p.pad(x.Page)
		if n := len(p.render(false)); int64(n) != x.Page || len(p.entries) != x.Files {
			t.Errorf("%s: a page of %d bytes and %d files, want %d and %d", x.Name, n, len(p.entries), x.Page, x.Files)
		}
	}
}
