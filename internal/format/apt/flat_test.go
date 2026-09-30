package apt

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/store"
)

// ---- A flat repository, built in Go ----
//
// A flat repository (apt spec §3, AI spec §4.1) has no dists/: its sources
// line names a directory and the suite "/" or "./", and apt asks for
// <dir>/InRelease, <dir>/Packages.xz and the package files the Packages
// index names, "./<file>" from that directory. NVIDIA's CUDA repositories
// (developer.download.nvidia.com/compute/cuda/repos/ubuntu2404/x86_64/) list
// SHA256 in their InRelease; the container toolkit's
// (nvidia.github.io/libnvidia-container/stable/deb/amd64/) lists SHA512
// only. Both were read on 2026-09-28.

// flatRepo describes one flat repository, as an upstream publishes it.
type flatRepo struct {
	root   string // the directory below the upstream's URL, "" or ending in "/"
	debs   []deb  // filename is ignored: the files sit in root, named "./<file>"
	sha256 bool   // the release file lists SHA256
	sha512 bool   // the release file lists SHA512
	only   []string
}

func (d deb) flatName() string { return fmt.Sprintf("%s_%s_%s.deb", d.name, d.version, d.arch) }

// files builds the repository: the package files, the Packages index in
// every compression, and the three release files, without by-hash names
// (NVIDIA's say Acquire-By-Hash: no, or nothing).
func (f flatRepo) files() map[string]string {
	out := map[string]string{}
	var b strings.Builder
	for _, d := range f.debs {
		out[f.root+d.flatName()] = d.body
		fmt.Fprintf(&b, "Package: %s\nVersion: %s\nArchitecture: %s\nFilename: ./%s\nSize: %d\nSHA256: %s\n"+
			"Description: the %s test package\n\n", d.name, d.version, d.arch, d.flatName(), len(d.body), sum(d.body), d.name)
	}
	exts := f.only
	if exts == nil {
		exts = []string{"", ".gz", ".xz"}
	}
	listed := map[string]string{}
	for _, ext := range exts {
		listed["Packages"+ext] = compress(b.String(), ext)
	}
	names := slices.Sorted(func(yield func(string) bool) {
		for n := range listed {
			if !yield(n) {
				return
			}
		}
	})
	var rel strings.Builder
	rel.WriteString("Origin: NVIDIA\nLabel: a flat test repository\nArchitecture: x86_64\nDate: Thu, 25 Sep 2026 10:00:00 UTC\n")
	rel.WriteString("MD5Sum:\n")
	for _, n := range names {
		fmt.Fprintf(&rel, " %032x %d %s\n", len(n), len(listed[n]), n)
	}
	if f.sha256 {
		rel.WriteString("SHA256:\n")
		for _, n := range names {
			fmt.Fprintf(&rel, " %s %d %s\n", sum(listed[n]), len(listed[n]), n)
		}
	}
	if f.sha512 {
		rel.WriteString("SHA512:\n")
		for _, n := range names {
			fmt.Fprintf(&rel, " %s %d %s\n", sum512(listed[n]), len(listed[n]), n)
		}
	}
	rel.WriteString("Acquire-By-Hash: no\n")
	for n, body := range listed {
		out[f.root+n] = body
	}
	out[f.root+"Release"] = rel.String()
	out[f.root+"Release.gpg"] = "-----BEGIN PGP SIGNATURE-----\n\nZmFrZQ==\n-----END PGP SIGNATURE-----\n"
	out[f.root+"InRelease"] = clearsign(rel.String(), false)
	return out
}

const flatRoot = "ubuntu2404/x86_64/"

var (
	flatKeyring = deb{name: "cuda-keyring", version: "1.1-1", arch: "all", body: "the CUDA keyring g1"}
	flatTool    = deb{name: "cuda-tool", version: "12.9", arch: "amd64", body: "a CUDA tool g1"}
)

func flatG1() flatRepo {
	return flatRepo{root: flatRoot, debs: []deb{flatKeyring, flatTool}, sha256: true}
}

// flatG2 is the repository after a push: a new tool, a new index, a new
// InRelease, the old package file still there.
func flatG2() flatRepo {
	f := flatG1()
	f.debs = append(f.debs, deb{name: "cuda-tool", version: "13.0", arch: "amd64", body: "a CUDA tool g2"})
	return f
}

// flatUpdate is apt-get update against a flat repository: InRelease, then
// Packages.xz by its plain path.
func (g *rig) flatUpdate(f flatRepo) {
	g.t.Helper()
	files := f.files()
	g.want(f.root+"InRelease", http.StatusOK, files[f.root+"InRelease"], "")
	g.want(f.root+"Packages.xz", http.StatusOK, files[f.root+"Packages.xz"], "")
}

// AI spec §4.1: a flat repository's InRelease is the same anchor as a
// suite's. It is a revalidated page; the Packages index is served as the
// immutable object its hash names, stored once under the directory's
// by-hash name whatever variant path asked for it; a package file is
// verified through that index and stored under its path.
func TestAFlatRepositoryIsUnderTheConsistencyRule(t *testing.T) {
	g := newRig(t, rigOptions{})
	f := flatG1()
	files := f.files()
	u := g.ups["up"]
	u.publish(files)

	in := flatRoot + "InRelease"
	g.want(in, http.StatusOK, files[in], cache.Miss)
	g.want(in, http.StatusOK, files[in], cache.Hit)
	for _, n := range []string{"Packages.xz", "Packages.gz", "Packages"} {
		p := flatRoot + n
		g.want(p, http.StatusOK, files[p], cache.Miss)
		g.want(p, http.StatusOK, files[p], cache.Hit)
		if g.held("up", p) {
			t.Errorf("%s is stored under its path, not its hash", p)
		}
		if k := flatRoot + "by-hash/SHA256/" + sum(files[p]); !g.held("up", k) {
			t.Errorf("%s is not stored as %s", p, k)
		}
	}
	for _, d := range []deb{flatKeyring, flatTool} {
		p := flatRoot + d.flatName()
		g.want(p, http.StatusOK, d.body, cache.Miss)
		g.want(p, http.StatusOK, d.body, cache.Hit)
		if !g.held("up", p) {
			t.Errorf("%s is not stored under its path", p)
		}
		if n := u.hitsOf(p); n != 1 {
			t.Errorf("%s asked %d times", p, n)
		}
	}
	// Release and Release.gpg are pages too.
	for _, n := range []string{"Release", "Release.gpg"} {
		g.want(flatRoot+n, http.StatusOK, files[flatRoot+n], cache.Miss)
		g.want(flatRoot+n, http.StatusOK, files[flatRoot+n], cache.Hit)
	}
	if got := g.eventsWith("without the consistency rule"); len(got) != 0 {
		t.Errorf("events %q", got)
	}
}

// The client of an InRelease gets the Packages index it names, whatever
// the upstream published since; the next update once the copy is stale takes
// the new generation, and its new package.
func TestAFlatRepositoryAcrossAPush(t *testing.T) {
	g := newRig(t, rigOptions{ttl: 5 * time.Minute})
	u := g.ups["up"]
	old, next := flatG1().files(), flatG2().files()
	u.publish(old)
	g.flatUpdate(flatG1())

	u.publish(next)
	idx := flatRoot + "Packages.xz"
	if old[idx] == next[idx] {
		t.Fatal("the two generations must differ")
	}
	g.want(flatRoot+"InRelease", http.StatusOK, old[flatRoot+"InRelease"], cache.Hit)
	g.want(idx, http.StatusOK, old[idx], cache.Hit)

	g.clock.advance(time.Hour)
	g.flatUpdate(flatG2())
	tool := flatG2().debs[2]
	g.want(flatRoot+tool.flatName(), http.StatusOK, tool.body, cache.Miss)
	g.want(flatRoot+tool.flatName(), http.StatusOK, tool.body, cache.Hit)
}

// A Packages index or a package file that does not match its hash is
// refused, and nothing is stored.
func TestAFlatRepositoryRefusesWhatDoesNotMatch(t *testing.T) {
	g := newRig(t, rigOptions{})
	f := flatG1()
	files := f.files()
	u := g.ups["up"]
	u.publish(files)
	g.want(flatRoot+"InRelease", http.StatusOK, "", "")
	idx := flatRoot + "Packages.gz"
	u.corrupt(idx, "not the index")
	if !g.refused(idx) {
		t.Errorf("%s: served", idx)
	}
	if g.held("up", flatRoot+"by-hash/SHA256/"+sum("not the index")) || g.held("up", flatRoot+"by-hash/SHA256/"+sum(files[idx])) {
		t.Error("a refused index was stored")
	}
	g.flatUpdate(f)
	p := flatRoot + flatTool.flatName()
	u.corrupt(p, "not the tool")
	if !g.refused(p) {
		t.Errorf("%s: served", p)
	}
	if g.held("up", p) {
		t.Error("a refused package was stored")
	}
}

// A name the flat InRelease does not list answers 404 and asks nothing
// upstream, as for a suite (§4.3).
func TestAFlatRepositoryAnswersUnlistedIndexesLocally(t *testing.T) {
	g := newRig(t, rigOptions{})
	f := flatG1()
	f.only = []string{"", ".xz"}
	u := g.ups["up"]
	u.publish(f.files())
	g.want(flatRoot+"InRelease", http.StatusOK, "", "")
	before := u.totalHits()
	for _, n := range []string{"Packages.gz", "Packages.bz2", "Sources.xz"} {
		g.want(flatRoot+n, http.StatusNotFound, "", cache.NotFound)
	}
	if n := u.totalHits(); n != before {
		t.Errorf("the upstream was asked %d times", n-before)
	}
}

// NVIDIA's container toolkit lists SHA512 only: the consistency rule holds
// through it (the engine checks sha512 as it checks sha256), the index is
// stored under its by-hash SHA512 name, and its package files are verified
// through it and stored, not proxied.
func TestAFlatRepositoryListingSHA512Only(t *testing.T) {
	g := newRig(t, rigOptions{})
	f := flatG1()
	f.sha256, f.sha512 = false, true
	files := f.files()
	u := g.ups["up"]
	u.publish(files)
	g.flatUpdate(f)
	idx := flatRoot + "Packages.xz"
	if k := flatRoot + "by-hash/SHA512/" + sum512(files[idx]); !g.held("up", k) {
		t.Errorf("%s is not stored as %s (%v)", idx, k, g.keys())
	}
	p := flatRoot + flatTool.flatName()
	g.want(p, http.StatusOK, flatTool.body, cache.Miss)
	g.want(p, http.StatusOK, flatTool.body, cache.Hit)
	if got := g.eventsWith("without the consistency rule"); len(got) != 0 {
		t.Errorf("events %q", got)
	}
	u.corrupt(flatRoot+"Packages.gz", "not the index")
	if !g.refused(flatRoot + "Packages.gz") {
		t.Error("an index that does not match its sha512 was served")
	}
}

// A suite under dists/ whose release file lists SHA512 only is resolved the
// same way: the table is the strongest section the file has.
func TestASuiteListingSHA512Only(t *testing.T) {
	g := newRig(t, rigOptions{})
	s := g1()
	s.byHash, s.noSHA256, s.sha512 = false, true, true
	files := s.files()
	u := g.ups["up"]
	u.publish(files)
	g.want(indexPath("InRelease"), http.StatusOK, files[indexPath("InRelease")], "")
	plain := indexPath("main/binary-amd64/Packages.xz")
	g.want(plain, http.StatusOK, files[plain], cache.Miss)
	g.want(plain, http.StatusOK, files[plain], cache.Hit)
	if k := indexPath("main/binary-amd64/by-hash/SHA512/" + sum512(files[plain])); !g.held("up", k) {
		t.Errorf("%s is not stored as %s (%v)", plain, k, g.keys())
	}
	g.want(helloAmd64.path(), http.StatusOK, helloAmd64.body, cache.Miss)
	g.want(helloAmd64.path(), http.StatusOK, helloAmd64.body, cache.Hit)
}

// A flat repository at the upstream's URL itself: the directory is the
// repo's root, and the sources line names <mirror>/<repo> alone.
func TestAFlatRepositoryAtTheRoot(t *testing.T) {
	g := newRig(t, rigOptions{})
	f := flatG1()
	f.root = ""
	files := f.files()
	g.ups["up"].publish(files)
	g.flatUpdate(f)
	if k := "by-hash/SHA256/" + sum(files["Packages.xz"]); !g.held("up", k) {
		t.Errorf("Packages.xz is not stored as %s (%v)", k, g.keys())
	}
	g.want(flatKeyring.flatName(), http.StatusOK, flatKeyring.body, cache.Miss)
	g.want(flatKeyring.flatName(), http.StatusOK, flatKeyring.body, cache.Hit)
}

// The events name a flat repository by its directory, never as a dists/
// suite, and the one at the repo root as "/": an index its InRelease lists
// that cannot be read, and a release file with no table.
func TestAFlatRepositoryInEvents(t *testing.T) {
	t.Run("unreadable index", func(t *testing.T) {
		g := newRig(t, rigOptions{})
		f := flatG1()
		f.only = []string{".xz"}
		files := f.files()
		p, bad := flatRoot+"Packages.xz", "not xz at all"
		in := strings.Replace(files[flatRoot+"InRelease"], sum(files[p]), sum(bad), 1)
		files[p], files[flatRoot+"InRelease"] = bad, in
		g.ups["up"].publish(files)
		g.want(flatRoot+"InRelease", http.StatusOK, in, "")
		g.want(p, http.StatusOK, bad, cache.Miss)
		g.want(flatRoot+flatTool.flatName(), http.StatusOK, flatTool.body, cache.Passthrough)
		got := g.eventsWith("could not be read")
		if len(got) != 1 || !strings.Contains(got[0], "the index "+p+" could not be read") {
			t.Errorf("events %q", got)
		}
	})
	t.Run("no table at the root", func(t *testing.T) {
		g := newRig(t, rigOptions{})
		f := flatG1()
		f.root, f.sha256 = "", false
		files := f.files()
		g.ups["up"].publish(files)
		g.want("InRelease", http.StatusOK, files["InRelease"], "")
		got := g.eventsWith("has neither a SHA256 nor a SHA512 section")
		if len(got) != 1 || !strings.Contains(got[0], "the InRelease of / has") {
			t.Errorf("events %q", got)
		}
	})
}

// A suite whose release file lists SHA512 only, with Acquire-By-Hash: yes:
// apt asks for an index by its by-hash SHA512 name, which is served and
// stored as the object the name gives, and the plain path is then a hit on
// that object. A SHA512 name no generation lists is fetched, checked
// against its name, and refused when the bytes do not match it.
func TestASuiteListingSHA512OnlyByHash(t *testing.T) {
	g := newRig(t, rigOptions{})
	s := g1()
	s.noSHA256, s.sha512 = true, true
	files := s.files()
	u := g.ups["up"]
	u.publish(files)
	g.want(indexPath("InRelease"), http.StatusOK, files[indexPath("InRelease")], "")
	plain := indexPath("main/binary-amd64/Packages.xz")
	bh := indexPath("main/binary-amd64/by-hash/SHA512/" + sum512(files[plain]))
	g.want(bh, http.StatusOK, files[plain], cache.Miss)
	g.want(plain, http.StatusOK, files[plain], cache.Hit)
	other := "some other index bytes"
	ob := indexPath("main/binary-amd64/by-hash/SHA512/" + sum512(other))
	u.publish(map[string]string{ob: other})
	g.want(ob, http.StatusOK, other, cache.Miss)
	u.publish(map[string]string{ob: "tampered"})
	if err := g.st.Delete(ctx, g.id("up", ob)); err != nil {
		t.Fatal(err)
	}
	if !g.refused(ob) {
		t.Error("an unlisted SHA512 name was served without its check")
	}
}

// A path outside dists/ that a flat repository's would have
// (extras/Packages.gz), on an upstream with no release file there: the
// flat classification costs two lookups of a release file, each answered
// 404 once and remembered, not two requests per GET.
func TestAFlatLookingPathOnADistsUpstream(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.ups["up"]
	u.publish(map[string]string{"extras/Packages.gz": "whatever"})
	before := u.totalHits()
	for i := 0; i < 3; i++ {
		g.want("extras/Packages.gz", http.StatusOK, "whatever", "")
	}
	if n, in, rel, f := u.totalHits()-before, u.hitsOf("extras/InRelease"), u.hitsOf("extras/Release"), u.hitsOf("extras/Packages.gz"); n != 3 || in != 1 || rel != 1 || f != 1 {
		t.Errorf("upstream requests for 3 GETs: %d (InRelease %d, Release %d, the file %d), want 3 (1, 1, 1)", n, in, rel, f)
	}
}

// A flat repository whose upstream publishes no release file at all: the
// index and the packages are served as they come, as a suite without one.
func TestAFlatRepositoryWithoutARelease(t *testing.T) {
	g := newRig(t, rigOptions{})
	files := flatG1().files()
	for _, n := range []string{"InRelease", "Release", "Release.gpg"} {
		delete(files, flatRoot+n)
	}
	g.ups["up"].publish(files)
	g.want(flatRoot+"InRelease", http.StatusNotFound, "", "")
	p := flatRoot + "Packages.gz"
	g.want(p, http.StatusOK, files[p], cache.Miss)
	g.want(p, http.StatusOK, files[p], cache.Hit)
	g.want(flatRoot+flatTool.flatName(), http.StatusOK, flatTool.body, cache.Passthrough)
}

// A flat repository's paths (AI spec §4.1): outside dists/, the release
// files, the Packages and Sources indexes and their by-hash names are of the
// release and index classes, with the directory as the root and no suite.
// Anything else keeps its class.
func TestClassifyFlat(t *testing.T) {
	h := hexA
	for _, c := range []struct {
		path             string
		class            class
		root, suite, rel string
	}{
		{"ubuntu2404/x86_64/InRelease", classRelease, "ubuntu2404/x86_64/", "", "InRelease"},
		{"ubuntu2404/x86_64/Release", classRelease, "ubuntu2404/x86_64/", "", "Release"},
		{"ubuntu2404/x86_64/Release.gpg", classRelease, "ubuntu2404/x86_64/", "", "Release.gpg"},
		{"ubuntu2404/x86_64/Packages", classIndex, "ubuntu2404/x86_64/", "", "Packages"},
		{"ubuntu2404/x86_64/Packages.gz", classIndex, "ubuntu2404/x86_64/", "", "Packages.gz"},
		{"stable/deb/amd64/Packages.xz", classIndex, "stable/deb/amd64/", "", "Packages.xz"},
		{"stable/deb/amd64/Sources.xz", classIndex, "stable/deb/amd64/", "", "Sources.xz"},
		{"stable/deb/amd64/by-hash/SHA256/" + h, classIndex, "stable/deb/amd64/", "", "by-hash/SHA256/" + h},
		{"InRelease", classRelease, "", "", "InRelease"},
		{"Packages.xz", classIndex, "", "", "Packages.xz"},
		{"ubuntu2404/x86_64/cuda-keyring_1.1-1_all.deb", classPackage, "", "", ""},
		{"ubuntu2404/x86_64/3bf863cc.pub", classOther, "", "", ""},
		{"ubuntu2404/x86_64/Contents-amd64.gz", classOther, "", "", ""},
		{"gpgkey", classListing, "", "", ""},
		// A pool is never a flat root.
		{"pool/main/h/hello/Packages", classListing, "", "", ""},
	} {
		l := classify(c.path)
		if l.class != c.class || l.root != c.root || l.suite != c.suite || l.rel != c.rel {
			t.Errorf("%q: %s root=%q suite=%q rel=%q, want %s root=%q suite=%q rel=%q",
				c.path, l.class, l.root, l.suite, l.rel, c.class, c.root, c.suite, c.rel)
		}
	}
}

// apt asks for a flat repository's package files as the directory's URL
// and the Filename the index gives, "./<file>" (checked on 2026-09-28 with
// apt 3.0: GET .../x86_64/./cuda-keyring_1.1-1_all.deb, for a sources line
// of suite "/" as for "./"), and for its release and index files under
// "<dir>/./" with a "./" suite. A "." segment names the directory it is in:
// the path is taken without it, so that both spellings are one key and the
// upstream is asked for the canonical one. ".." is still refused.
func TestDotSegmentsAreTheDirectoryTheyAreIn(t *testing.T) {
	g := newRig(t, rigOptions{})
	f := flatG1()
	files := f.files()
	u := g.ups["up"]
	u.publish(files)
	g.want(flatRoot+"./InRelease", http.StatusOK, files[flatRoot+"InRelease"], cache.Miss)
	g.want(flatRoot+"InRelease", http.StatusOK, files[flatRoot+"InRelease"], cache.Hit)
	g.want(flatRoot+"./Packages.xz", http.StatusOK, files[flatRoot+"Packages.xz"], cache.Miss)
	p := flatRoot + flatTool.flatName()
	g.want(flatRoot+"./"+flatTool.flatName(), http.StatusOK, flatTool.body, cache.Miss)
	g.want(p, http.StatusOK, flatTool.body, cache.Hit)
	if !g.held("up", p) {
		t.Errorf("%s is not stored under its path (%v)", p, g.keys())
	}
	if n := u.hitsOf(p); n != 1 {
		t.Errorf("%s asked %d times", p, n)
	}
	for _, bad := range []string{flatRoot + "../x86_64/InRelease", flatRoot + "./../InRelease"} {
		req, err := http.NewRequest(http.MethodGet, g.front.URL+"/debian/"+bad, nil)
		if err != nil {
			t.Fatal(err)
		}
		// The client must not clean the path itself.
		req.URL.Opaque = "//" + req.URL.Host + "/debian/" + bad
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: %d, want 400", bad, resp.StatusCode)
		}
	}
}

func TestWithoutDotSegments(t *testing.T) {
	for in, want := range map[string]string{
		"a/./b.deb":         "a/b.deb",
		"a/././b.deb":       "a/b.deb",
		"./InRelease":       "InRelease",
		"a/.":               "a/",
		"a/./":              "a/",
		".":                 "",
		"a/b.deb":           "a/b.deb",
		"a/../b":            "a/../b",
		"a/.hidden/b":       "a/.hidden/b",
		"dists/s/InRelease": "dists/s/InRelease",
	} {
		if got := withoutDotSegments(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

// A path without its "." segments has none left, keeps every other segment
// in order, and is its own canonical form; a release or index location
// outside dists/ is its root and its rel, the root "" or a directory.
// testdata/fuzz/FuzzFlatPaths holds what an earlier run found: a path with
// an empty segment, which is no key.
func FuzzFlatPaths(f *testing.F) {
	for _, p := range []string{"ubuntu2404/x86_64/./cuda-keyring_1.1-1_all.deb", "a/./InRelease", ".", "./", "a/.", "a/../b",
		"stable/deb/amd64/by-hash/SHA512/" + hexA, "Packages.xz", "dists/s/InRelease", "a//b/./"} {
		f.Add(p)
	}
	f.Fuzz(func(t *testing.T, p string) {
		q := withoutDotSegments(p)
		if withoutDotSegments(q) != q {
			t.Fatalf("%q: %q is not canonical", p, q)
		}
		var kept []string
		for _, s := range strings.Split(p, "/") {
			if s != "." {
				kept = append(kept, s)
			}
		}
		for _, s := range strings.Split(q, "/") {
			if s == "." {
				t.Fatalf("%q: %q keeps a dot segment", p, q)
			}
		}
		if strings.Join(kept, "/") != strings.TrimSuffix(q, "/") && strings.Join(kept, "/")+"/" != q && strings.Join(kept, "/") != q {
			t.Fatalf("%q: %q is not its other segments in order", p, q)
		}
		// Only a path that can be a key is classified: the handler answers
		// any other 400 first ("dists//x" has an empty suite).
		if k := strings.TrimSuffix(q, "/"); k == "" || store.ValidateKey(k) != nil {
			return
		}
		l := classify(q)
		if (l.class == classRelease || l.class == classIndex) && l.suite == "" {
			if l.root != "" && !strings.HasSuffix(l.root, "/") || l.root+l.rel != q {
				t.Fatalf("%q: root %q rel %q", q, l.root, l.rel)
			}
		}
	})
}
