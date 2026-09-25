package npm

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

func TestTheAcceptRuleOfSpec42(t *testing.T) {
	for accept, abbrev := range map[string]bool{
		// What npm, pnpm and yarn send for an install.
		"application/vnd.npm.install-v1+json; q=1.0, application/json; q=0.8, */*": true,
		"application/vnd.npm.install-v1+json":                                      true,
		"Application/VND.npm.install-v1+JSON":                                      true,
		// What npm view and dist-tag ls send, and everything else.
		"application/json": false,
		"*/*":              false,
		"":                 false,
		"text/html":        false,
	} {
		if got := wantsAbbrev(accept); got != abbrev {
			t.Errorf("wantsAbbrev(%q) = %v, want %v", accept, got, abbrev)
		}
	}
	if !strings.Contains(upstreamAccept(true), "application/vnd.npm.install-v1+json") ||
		!strings.Contains(upstreamAccept(true), "application/json") {
		t.Errorf("the abbreviated document is asked for with %q: a registry without the abbreviated form must still answer JSON", upstreamAccept(true))
	}
	if upstreamAccept(false) != "application/json" {
		t.Errorf("the full document is asked for with %q", upstreamAccept(false))
	}
}

var docURL = &url.URL{Scheme: "https", Host: "registry.example", Path: "/lodash"}

const base = "http://mirror.example:8080/npm"

// fullDoc is a full document as the public registry writes it, with fields
// this version knows nothing about at every level.
const fullDoc = `{
  "_id": "lodash",
  "_rev": "1-abc",
  "name": "lodash",
  "dist-tags": {"latest": "4.17.21", "next": "5.0.0-rc.1"},
  "a-future-field": {"nested": [1, 2.50, "x", null, true]},
  "time": {"4.17.21": "2021-02-20T15:42:16.891Z"},
  "versions": {
    "4.17.21": {
      "name": "lodash",
      "version": "4.17.21",
      "dependencies": {},
      "_npmUser": {"name": "bnjmnt4n"},
      "future-version-field": 12345678901234567890,
      "dist": {
        "tarball": "https://registry.example/lodash/-/lodash-4.17.21.tgz",
        "shasum": "679591c564c3bffaae8454cf0b3df370c3d6911c",
        "integrity": "sha512-v2kDEe57lecTulaDIuNTPy3Ry4gLGJ6Z1O3vE1krgXZNrsQ+LFTGHVxVjcXPs17LhbZVGedAJv8XZ1tvj5FvSg==",
        "fileCount": 1054,
        "signatures": [{"keyid": "SHA256:x", "sig": "y"}],
        "future-dist-field": "kept"
      }
    },
    "5.0.0-rc.1": {
      "name": "lodash",
      "version": "5.0.0-rc.1",
      "dist": {"tarball": "https://registry.example/lodash/-/lodash-5.0.0-rc.1.tgz"}
    }
  }
}`

func decode(t *testing.T, b []byte) map[string]any {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var v map[string]any
	if err := dec.Decode(&v); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, b)
	}
	return v
}

func tarballOf(t *testing.T, doc map[string]any, version string) string {
	t.Helper()
	v, ok := doc["versions"].(map[string]any)[version].(map[string]any)
	if !ok {
		t.Fatalf("version %s is missing", version)
	}
	s, _ := v["dist"].(map[string]any)["tarball"].(string)
	return s
}

// rewriteAt is the document a client of base receives: the rendered copy,
// which names no host, with base put in (review 1 C1).
func rewriteAt(doc []byte, name string, keep keepFunc) ([]byte, error) {
	d, err := rewrite(doc, name, docURL, keep)
	if err != nil {
		return nil, err
	}
	return expand(d.body, base), nil
}

// expand is what writeExpanded sends, as one slice.
func expand(body []byte, base string) []byte {
	var b bytes.Buffer
	if _, err := writeExpanded(&b, body, baseText(base)); err != nil {
		panic(err)
	}
	return b.Bytes()
}

// TestTheRewriteChangesTheTarballAndNothingElse is npm spec §4.2: every
// versions.<v>.dist.tarball points at this mirror, and every other field,
// known or unknown, reaches the client as the upstream wrote it.
func TestTheRewriteChangesTheTarballAndNothingElse(t *testing.T) {
	out, err := rewriteAt([]byte(fullDoc), "lodash", nil)
	if err != nil {
		t.Fatal(err)
	}
	got, want := decode(t, out), decode(t, []byte(fullDoc))
	if tb := tarballOf(t, got, "4.17.21"); tb != base+"/lodash/-/lodash-4.17.21.tgz" {
		t.Errorf("tarball = %q", tb)
	}
	if tb := tarballOf(t, got, "5.0.0-rc.1"); tb != base+"/lodash/-/lodash-5.0.0-rc.1.tgz" {
		t.Errorf("tarball = %q", tb)
	}
	// Put the upstream's URLs back: what is left must be the document as
	// the upstream wrote it, big numbers and unknown fields included.
	for _, v := range []string{"4.17.21", "5.0.0-rc.1"} {
		got["versions"].(map[string]any)[v].(map[string]any)["dist"].(map[string]any)["tarball"] =
			tarballOf(t, want, v)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the rewrite changed more than the tarball URLs:\n got %v\nwant %v", got, want)
	}
	if !strings.Contains(string(out), "12345678901234567890") {
		t.Errorf("a large number lost its digits:\n%s", out)
	}
}

func TestTheRewriteOfAScopedPackage(t *testing.T) {
	doc := `{"name":"@types/node","versions":{"20.1.0":{"dist":{"tarball":"https://registry.example/@types/node/-/node-20.1.0.tgz"}}}}`
	out, err := rewriteAt([]byte(doc), "@types/node", nil)
	if err != nil {
		t.Fatal(err)
	}
	// The decoded name with its slash, no upstream segment: the path shape
	// of the public registry, which is what lockfiles need (npm spec §4.3).
	if tb := tarballOf(t, decode(t, out), "20.1.0"); tb != base+"/@types/node/-/node-20.1.0.tgz" {
		t.Errorf("tarball = %q", tb)
	}
}

func TestTheRewriteKeepsHTMLCharactersAsTheyAre(t *testing.T) {
	doc := `{"name":"x","description":"a <b> & c","versions":{}}`
	out, err := rewriteAt([]byte(doc), "x", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), `"a <b> & c"`) {
		t.Errorf("the description was escaped: %s", out)
	}
}

func TestTheRewriteDropsWhatTheMirrorCannotServe(t *testing.T) {
	doc := `{"name":"x","versions":{
	  "1.0.0": {"dist": {"tarball": "https://registry.example/x/-/x-1.0.0.tgz"}},
	  "1.0.1": {"dist": {"tarball": "https://elsewhere.example/x/-/x-1.0.1.tgz"}},
	  "1.0.2": {"dist": {}},
	  "1.0.3": {"name": "x"},
	  "1.0.4": "not an object",
	  "1.0.5": {"dist": {"tarball": 12}},
	  "1.0.6": {"dist": {"tarball": "ftp://registry.example/x/-/x-1.0.6.tgz"}},
	  "1.0.7": {"dist": {"tarball": "https://user:pw@registry.example/x/-/x-1.0.7.tgz"}},
	  "1.0.8": {"dist": {"tarball": "https://registry.example/x/-/x-1.0.8.tgz"}}
	}}`
	var asked []string
	keep := func(u *url.URL, file string) bool {
		asked = append(asked, file)
		return u.Host == "registry.example" && file != "x-1.0.8.tgz"
	}
	out, err := rewriteAt([]byte(doc), "x", keep)
	if err != nil {
		t.Fatal(err)
	}
	versions := decode(t, out)["versions"].(map[string]any)
	if len(versions) != 1 || versions["1.0.0"] == nil {
		t.Errorf("versions = %v, want 1.0.0 alone", versions)
	}
	// keep is asked about the tarballs that have a URL worth asking about,
	// and about nothing else.
	for _, f := range asked {
		if f != "x-1.0.0.tgz" && f != "x-1.0.1.tgz" && f != "x-1.0.8.tgz" {
			t.Errorf("keep was asked about %q", f)
		}
	}
}

func TestTheRewriteOfDocumentsWithoutVersions(t *testing.T) {
	// An unpublished package: its document has no versions at all.
	for _, doc := range []string{
		`{"name":"gone","time":{"unpublished":{"time":"2020-01-01T00:00:00.000Z"}}}`,
		`{"name":"empty","versions":{}}`,
		`{"name":"null","versions":null}`,
	} {
		out, err := rewriteAt([]byte(doc), "x", nil)
		if err != nil {
			t.Errorf("%s: %v", doc, err)
			continue
		}
		if !reflect.DeepEqual(decode(t, out), decode(t, []byte(doc))) {
			t.Errorf("%s became %s", doc, out)
		}
	}
}

func TestTheRewriteRefusesWhatIsNotADocument(t *testing.T) {
	for _, doc := range []string{``, `null`, `[]`, `"x"`, `{"versions":[]}`, `{"versions":"x"}`, `{`, `<html>`} {
		if out, err := rewriteAt([]byte(doc), "x", nil); err == nil {
			t.Errorf("%q was rewritten to %s", doc, out)
		} else if !strings.HasPrefix(err.Error(), "npm: ") {
			t.Errorf("%q: the error %q does not name the package", doc, err)
		}
	}
}

func TestTarballFile(t *testing.T) {
	for _, c := range []struct {
		name, version, raw string
		file, url          string
		ok                 bool
	}{
		{"lodash", "4.17.21", "https://registry.example/lodash/-/lodash-4.17.21.tgz", "lodash-4.17.21.tgz", "https://registry.example/lodash/-/lodash-4.17.21.tgz", true},
		{"@types/node", "20.1.0", "https://registry.example/@types/node/-/node-20.1.0.tgz", "node-20.1.0.tgz", "https://registry.example/@types/node/-/node-20.1.0.tgz", true},
		// Relative to the document, as a few repository managers write it.
		{"x", "1.0.0", "x/-/x-1.0.0.tgz", "x-1.0.0.tgz", "https://registry.example/x/-/x-1.0.0.tgz", true},
		// A registry whose tarball URLs do not end in a file name, such as
		// GitHub Packages: the file is the one the public registry would
		// name, so that the mirror's URL keeps the canonical shape.
		{"@o/p", "1.2.3", "https://registry.example/download/@o/p/1.2.3/0a1b2c", "p-1.2.3.tgz", "https://registry.example/download/@o/p/1.2.3/0a1b2c", true},
		{"x", "1.0.0", "https://registry.example/x/-/x%2D1.0.0.tgz", "x-1.0.0.tgz", "https://registry.example/x/-/x%2D1.0.0.tgz", true},
		{"x", "../1", "https://registry.example/download/x", "", "", false},
		{"x", "1.0.0", "ftp://registry.example/x-1.0.0.tgz", "", "", false},
		{"x", "1.0.0", "https://u:p@registry.example/x-1.0.0.tgz", "", "", false},
		{"x", "1.0.0", "", "", "", false},
		{"x", "1.0.0", "https://registry.example/%zz", "", "", false},
	} {
		u, file, ok := tarballFile(c.name, c.version, c.raw, docURL)
		switch {
		case ok != c.ok:
			t.Errorf("tarballFile(%q, %q, %q): ok = %v", c.name, c.version, c.raw, ok)
		case ok && (file != c.file || u.String() != c.url):
			t.Errorf("tarballFile(%q, %q, %q) = %s, %q; want %s, %q", c.name, c.version, c.raw, u, file, c.url, c.file)
		}
	}
}

// rendered parses a document for the tests of what is derived from it.
func renderedOf(t *testing.T, doc string) *rendered {
	t.Helper()
	d, err := rewrite([]byte(doc), "lodash", docURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestAVersionIsReadFromTheDocument(t *testing.T) {
	d := renderedOf(t, fullDoc)
	for _, v := range []string{"4.17.21", "latest"} {
		b, err := versionOf(d, v)
		if err != nil {
			t.Fatalf("%s: %v", v, err)
		}
		got := decode(t, expand(b, base))
		if got["version"] != "4.17.21" || got["dist"].(map[string]any)["tarball"] != base+"/lodash/-/lodash-4.17.21.tgz" {
			t.Errorf("%s: %s", v, b)
		}
	}
	if b, err := versionOf(d, "next"); err != nil || decode(t, expand(b, base))["version"] != "5.0.0-rc.1" {
		t.Errorf("next: %s, %v", b, err)
	}
	for _, v := range []string{"1.0.0", "beta", "dist-tags", ""} {
		if _, err := versionOf(d, v); !errors.Is(err, errNoVersion) {
			t.Errorf("%q: err = %v, want errNoVersion", v, err)
		}
	}
	// A tag that names a version the document does not hold is not found,
	// like a version nobody published.
	dangling := renderedOf(t, `{"dist-tags":{"latest":"9.9.9"},"versions":{}}`)
	if _, err := versionOf(dangling, "latest"); !errors.Is(err, errNoVersion) {
		t.Errorf("a dangling tag: %v", err)
	}
	// A version the rewrite left out is not found either: the version
	// endpoint never shows what the document does not advertise.
	dropped := renderedOf(t, `{"versions":{"1.0.0":{"dist":{"tarball":"ftp://registry.example/x.tgz"}}}}`)
	if _, err := versionOf(dropped, "1.0.0"); !errors.Is(err, errNoVersion) {
		t.Errorf("a dropped version: %v", err)
	}
	if _, err := versionOf(renderedOf(t, `{"dist-tags":"x","versions":{}}`), "latest"); err == nil || errors.Is(err, errNoVersion) {
		t.Errorf("dist-tags that are not an object: %v", err)
	}
}

func TestTheDistTagsAreReadFromTheDocument(t *testing.T) {
	b, err := distTagsOf(renderedOf(t, fullDoc))
	if err != nil {
		t.Fatal(err)
	}
	if got := decode(t, b); got["latest"] != "4.17.21" || got["next"] != "5.0.0-rc.1" || len(got) != 2 {
		t.Errorf("dist-tags = %s", b)
	}
	// A document without tags has an empty set of them.
	for _, doc := range []string{`{"name":"x"}`, `{"dist-tags":null}`} {
		if b, err := distTagsOf(renderedOf(t, doc)); err != nil || string(b) != "{}" {
			t.Errorf("%s: %s, %v", doc, b, err)
		}
	}
	if _, err := distTagsOf(renderedOf(t, `{"dist-tags":[]}`)); err == nil {
		t.Error("dist-tags that are not an object were read")
	}
}

// TestTheRenderedCopyNamesNoHost is review 1 C1: one rendered copy serves
// every host and prefix, so it holds a sentinel where the base goes, one per
// tarball URL, and nothing of any client.
func TestTheRenderedCopyNamesNoHost(t *testing.T) {
	d, err := rewrite([]byte(fullDoc), "lodash", docURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	if n := bytes.Count(d.body, []byte(sentinel)); n != 2 || d.bases != 2 {
		t.Errorf("%d sentinels, %d counted, want one per tarball", n, d.bases)
	}
	if bytes.Contains(d.body, []byte("mirror.example")) || bytes.Contains(d.body, []byte("registry.example/lodash/-/")) {
		t.Errorf("the rendered copy names a host:\n%s", d.body)
	}
	for _, b := range []string{base, "https://npm.corp.example/repository/npm-group"} {
		out := expand(d.body, b)
		if got := tarballOf(t, decode(t, out), "4.17.21"); got != b+"/lodash/-/lodash-4.17.21.tgz" {
			t.Errorf("with %s: tarball %q", b, got)
		}
		if n := expandedLen(len(d.body), d.bases, baseText(b)); n != len(out) {
			t.Errorf("with %s: the length is %d, the body %d bytes", b, n, len(out))
		}
	}
	// The sentinel cannot come from the upstream: a JSON document spells a
	// control character escaped, and that spelling is left alone.
	doc := `{"description":"\u0000kissmirror-base\u0000","versions":{}}`
	out, err := rewriteAt([]byte(doc), "x", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := decode(t, out)["description"]; got != sentinel {
		t.Errorf("an escaped sentinel became %q", got)
	}
	// A base is JSON text once it is in the document: whatever reaches
	// the header, the document stays JSON.
	if got := decode(t, expand(d.body, `http://a"b\c`)); tarballOf(t, got, "4.17.21") != `http://a"b\c/lodash/-/lodash-4.17.21.tgz` {
		t.Errorf("an odd base: %v", got)
	}
}

// TestTheRewriteKeepsTheUpstreamsBytes: only dist.tarball is written by the
// mirror; every other value is the upstream's text, spacing and spelling
// included (review 1 C1, the cheaper rewrite).
func TestTheRewriteKeepsTheUpstreamsBytes(t *testing.T) {
	out, err := rewriteAt([]byte(fullDoc), "lodash", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`"a-future-field": {"nested": [1, 2.50, "x", null, true]}`,
		`"dist-tags": {"latest": "4.17.21", "next": "5.0.0-rc.1"}`,
		`"future-version-field": 12345678901234567890`,
		`"signatures": [{"keyid": "SHA256:x", "sig": "y"}]`,
	} {
		if !bytes.Contains(out, []byte(want)) {
			t.Errorf("the rewrite lost %s:\n%s", want, out)
		}
	}
}

// TestNoUpstreamTarballSurvivesADuplicateKey: JSON readers differ on which
// of two equal keys wins. Whichever a client picks, it finds the mirror's
// URL: every tarball of every dist of a version is rewritten, and a version
// named twice is written once, as the last one says.
func TestNoUpstreamTarballSurvivesADuplicateKey(t *testing.T) {
	doc := `{"versions":{
	  "1.0.0":{"dist":{"tarball":"https://registry.example/x/-/x-0.tgz"}},
	  "1.0.0":{"dist":{"tarball":"https://evil.example/x-1.0.0.tgz","n":1},
	           "dist":{"tarball":"https://evil.example/x-1.0.0.tgz","tarball":"https://registry.example/x/-/x-1.0.0.tgz"}}},
	 "versions":{"2.0.0":{"dist":{"tarball":"https://registry.example/x/-/x-2.0.0.tgz"}}}}`
	d, err := rewrite([]byte(doc), "x", docURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	out := expand(d.body, base)
	if bytes.Contains(out, []byte("https://")) || bytes.Contains(out, []byte("x-0.tgz")) {
		t.Errorf("an upstream URL survived:\n%s", out)
	}
	if n := bytes.Count(out, []byte(`"1.0.0"`)); n != 1 {
		t.Errorf("1.0.0 is written %d times:\n%s", n, out)
	}
	// The last versions object is the one a version is looked up in.
	if b, err := versionOf(d, "2.0.0"); err != nil || !bytes.Contains(b, []byte("x-2.0.0.tgz")) {
		t.Errorf("2.0.0: %s, %v", b, err)
	}
}

// genDocument is a registry document of about size bytes, shaped like the
// public registry's: versions of about 4.5 KiB each, as in @types/node's
// and typescript's documents, with a readme and the dist fields of the
// real thing.
func genDocument(size int) []byte {
	var b bytes.Buffer
	b.WriteString(`{"_id":"big","name":"big","dist-tags":{"latest":"1.0.0"},"readme":"` + strings.Repeat("r", 4096) + `","versions":{`)
	for i := 0; b.Len() < size; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		v := fmt.Sprintf("1.0.%d", i)
		fmt.Fprintf(&b, `"%s":{"name":"big","version":"%s","description":"%s","dependencies":{"a":"^1.0.0","b":"~2.3.4","c":"*"},`+
			`"_npmUser":{"name":"someone","email":"someone@example.com"},"scripts":{"test":"node test.js"},`+
			`"dist":{"tarball":"https://registry.example/big/-/big-%s.tgz","shasum":"679591c564c3bffaae8454cf0b3df370c3d6911c",`+
			`"integrity":"sha512-v2kDEe57lecTulaDIuNTPy3Ry4gLGJ6Z1O3vE1krgXZNrsQ+LFTGHVxVjcXPs17LhbZVGedAJv8XZ1tvj5FvSg==","fileCount":12,"unpackedSize":34567,`+
			`"signatures":[{"keyid":"SHA256:jl3bwswu80PjjokCgh0o2w5c2U4LhQAE57gj9cz1kzA","sig":"MEUCIQDx"}]}}`,
			v, v, strings.Repeat("d", 3500), v)
	}
	b.WriteString(`},"time":{"created":"2026-01-01T00:00:00.000Z"}}`)
	return b.Bytes()
}

// renderAllocationBound is what rendering may allocate, as a multiple of
// the document: the rendered copy itself, the index of its versions and a
// few hundred bytes for each version's tarball URL. It measures 1.20 on
// the generated document. Review 1 C1 measured about five copies per
// render before the rewrite kept the upstream's bytes.
const renderAllocationBound = 1.3

// TestRenderingA10MiBDocumentAllocatesAboutOneCopy is review 1 C1: with
// the stored page it reads, a render holds a little over two copies of the
// document.
func TestRenderingA10MiBDocumentAllocatesAboutOneCopy(t *testing.T) {
	doc := genDocument(10 << 20)
	var d *rendered
	measure := func() uint64 {
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		var err error
		if d, err = rewrite(doc, "big", docURL, nil); err != nil {
			t.Fatal(err)
		}
		runtime.ReadMemStats(&after)
		return after.TotalAlloc - before.TotalAlloc
	}
	least := measure()
	for range 2 {
		least = min(least, measure())
	}
	ratio := float64(least) / float64(len(doc))
	t.Logf("a %d-byte document with %d versions: %d bytes allocated, %.2f times the document", len(doc), len(d.versions), least, ratio)
	if ratio > renderAllocationBound {
		t.Errorf("rendering allocates %.2f times the document, over %.2f", ratio, renderAllocationBound)
	}
	if d.bases != len(d.versions) || len(d.versions) < 2000 {
		t.Errorf("%d tarballs for %d versions", d.bases, len(d.versions))
	}
}
