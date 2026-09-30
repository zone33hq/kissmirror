package apt

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/cache"
	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/format"
)

func TestWritesAreRefused(t *testing.T) {
	g := newRig(t, rigOptions{})
	for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
		resp, _ := g.do(m, "dists/kmtest/InRelease")
		if resp.StatusCode != http.StatusMethodNotAllowed || resp.Header.Get("Allow") != "GET, HEAD" {
			t.Errorf("%s: %d, Allow %q", m, resp.StatusCode, resp.Header.Get("Allow"))
		}
	}
	if n := g.ups["up"].totalHits(); n != 0 {
		t.Errorf("the upstream was asked %d times", n)
	}
	if got := g.recorded("dists/kmtest/InRelease"); len(got) != 3 || got[0].Result != "" {
		t.Errorf("recorded %+v: a refused method is counted, with no result", got)
	}
}

// A "." segment is not one of them: it names the directory it is in, and
// is dropped (TestDotSegmentsAreTheDirectoryTheyAreIn).
func TestInvalidKeysAreBadRequests(t *testing.T) {
	g := newRig(t, rigOptions{})
	for _, p := range []string{"dists//kmtest/InRelease", "pool/main/%01/x.deb", "dists/kmtest/../InRelease", "a//"} {
		resp, _ := g.do(http.MethodGet, p)
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%q: %d, want 400", p, resp.StatusCode)
		}
	}
	if n := g.ups["up"].totalHits(); n != 0 {
		t.Errorf("the upstream was asked %d times", n)
	}
}

// Other-class files — the signing keys of §4.5 — are revalidated objects,
// like raw files; a listing is proxied and never kept. Docker's key, named
// without an extension, is taken for a directory: proxied, not kept.
func TestOtherFilesAndListings(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.ups["up"]
	u.publish(map[string]string{"ubuntu/gpg": "the docker key", "keys/microsoft.asc": "the microsoft key"})
	g.want("keys/microsoft.asc", http.StatusOK, "the microsoft key", cache.Miss)
	g.want("keys/microsoft.asc", http.StatusOK, "the microsoft key", cache.Hit)
	if !g.held("up", "keys/microsoft.asc") {
		t.Error("a key is kept")
	}
	g.want("ubuntu/gpg", http.StatusOK, "the docker key", cache.Passthrough)
	if g.held("up", "ubuntu/gpg") {
		t.Error("an extensionless name is never kept")
	}
	g.want("pool/", http.StatusNotFound, "", cache.NotFound)
	u.publish(map[string]string{"pool/": "a listing"})
	g.clock.advance(2 * time.Minute) // past the not_found_ttl of the 404
	g.want("pool/", http.StatusOK, "a listing", cache.Passthrough)
	if g.held("up", "pool") {
		t.Error("a listing is never kept")
	}
}

// The directories of an archive, asked without their trailing slash, are
// listings (§4.1): proxied, never stored. Stored, a page at "dists" or at
// "pool/main/k/km-hello" would be the parent of every key below it, and the
// store could then hold none of the suite's files. The suite's release,
// index and package files are stored as ever after them.
func TestDirectoriesAreListings(t *testing.T) {
	g := newRig(t, rigOptions{})
	s := g1()
	files := s.files()
	u := g.ups["up"]
	u.publish(files)
	dirs := []string{"dists", indexPath(""), "dists/" + kmSuite, "pool", "pool/main/k/km-hello",
		"dists/" + kmSuite + "/pool", "pool/main/k/km-hello/changelog"}
	for _, d := range dirs {
		u.publish(map[string]string{d: "<html>a listing of " + d + "</html>"})
	}
	for _, d := range dirs {
		if d == indexPath("") {
			continue // "dists/kmtest/" ends in a slash: a listing already
		}
		g.want(d, http.StatusOK, "<html>a listing of "+d+"</html>", cache.Passthrough)
	}
	if got := g.keys(); len(got) != 0 {
		t.Fatalf("a listing was stored: %q", got)
	}

	g.update(s)
	in := indexPath("InRelease")
	g.want(in, http.StatusOK, files[in], cache.Hit)
	// A directory of a suite whose table is held, asked without its slash:
	// the table does not list it, and it is a listing all the same, not a
	// 404 (§15 row 4.1).
	for _, d := range []string{indexPath("main"), indexPath("main/binary-amd64")} {
		u.publish(map[string]string{d: "<html>a listing of " + d + "</html>"})
		g.want(d, http.StatusOK, "<html>a listing of "+d+"</html>", cache.Passthrough)
		if g.held("up", d) {
			t.Errorf("%s was stored", d)
		}
	}
	g.want(helloAmd64.path(), http.StatusOK, helloAmd64.body, cache.Miss)
	g.want(helloAmd64.path(), http.StatusOK, helloAmd64.body, cache.Hit)
	for _, k := range []string{in, byHashOf(files, "main/binary-amd64/Packages.xz"), helloAmd64.path()} {
		if !g.held("up", k) {
			t.Errorf("%s is not stored", k)
		}
	}
}

// A repo root asked without its slash is a listing too (§4.1): microsoft's
// debian/12/prod, a PPA's <owner>/<ppa>/ubuntu, docker-ce's debian. Stored,
// the page would sit at the parent key of the whole archive, and none of its
// release, index or package files could be stored after it.
func TestRepoRootsAreListings(t *testing.T) {
	g := newRig(t, rigOptions{})
	s := g1()
	s.root = "debian/12/prod/"
	files := s.files()
	u := g.ups["up"]
	u.publish(files)
	dirs := []string{"debian", "debian/12", "debian/12/prod"}
	for _, d := range dirs {
		u.publish(map[string]string{d: "<html>a listing of " + d + "</html>"})
	}
	for _, d := range dirs {
		g.want(d, http.StatusOK, "<html>a listing of "+d+"</html>", cache.Passthrough)
	}
	if got := g.keys(); len(got) != 0 {
		t.Fatalf("a listing was stored: %q", got)
	}

	g.update(s)
	in := s.root + indexPath("InRelease")
	deb := s.root + helloAmd64.path()
	g.want(in, http.StatusOK, files[in], cache.Hit)
	g.want(deb, http.StatusOK, helloAmd64.body, cache.Miss)
	g.want(deb, http.StatusOK, helloAmd64.body, cache.Hit)
	xz := files[s.root+indexPath("main/binary-amd64/Packages.xz")]
	for _, k := range []string{in, s.root + indexPath("main/binary-amd64/by-hash/SHA256/"+sum(xz)), deb} {
		if !g.held("up", k) {
			t.Errorf("%s is not stored", k)
		}
	}
}

// Release files are revalidated every ttl, confirmed by a 304, and held
// (§4.2).
func TestReleaseFilesAreRevalidated(t *testing.T) {
	g := newRig(t, rigOptions{ttl: 5 * time.Minute})
	s := g1()
	files := s.files()
	g.ups["up"].publish(files)
	in := indexPath("InRelease")

	resp := g.want(in, http.StatusOK, files[in], cache.Miss)
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
		t.Errorf("Content-Type %q", ct)
	}
	if cc := resp.Header.Get("Cache-Control"); cc != "max-age=300" {
		t.Errorf("Cache-Control %q: capped at the ttl", cc)
	}
	etag := resp.Header.Get("ETag")
	if etag != `"`+sum(files[in])+`"` {
		t.Errorf("ETag %q", etag)
	}
	g.want(in, http.StatusOK, files[in], cache.Hit)
	if n := g.ups["up"].hitsOf(in); n != 1 {
		t.Errorf("a fresh InRelease asked the upstream: %d", n)
	}
	// A client's own revalidation is answered from the copy.
	resp, _ = g.get(in, "If-None-Match", etag)
	if resp.StatusCode != http.StatusNotModified {
		t.Errorf("If-None-Match: %d", resp.StatusCode)
	}

	g.clock.advance(6 * time.Minute)
	g.want(in, http.StatusOK, files[in], cache.Hit) // a 304 from the upstream
	if n := g.ups["up"].hitsOf(in); n != 2 {
		t.Errorf("a stale InRelease must be revalidated: %d requests", n)
	}

	g.want(indexPath("Release"), http.StatusOK, files[indexPath("Release")], cache.Miss)
	resp = g.want(indexPath("Release.gpg"), http.StatusOK, files[indexPath("Release.gpg")], cache.Miss)
	g.want(indexPath("Release.gpg"), http.StatusOK, "", cache.Hit)
	for _, k := range []string{in, indexPath("Release"), indexPath("Release.gpg")} {
		if !g.held("up", k) {
			t.Errorf("%s is not held", k)
		}
	}
	g.want(indexPath("InRelease.old"), http.StatusNotFound, "", "")
}

// With the upstream down, a held InRelease is served stale, and the index
// and package files it leads to are served from the store (§4.2, §10).
func TestStaleWhileTheUpstreamIsDown(t *testing.T) {
	g := newRig(t, rigOptions{ttl: time.Minute})
	s := g1()
	files := s.files()
	u := g.ups["up"]
	u.publish(files)
	g.update(s)
	deb := helloAmd64.path()
	g.want(deb, http.StatusOK, helloAmd64.body, cache.Miss)

	u.setDown(true)
	g.clock.advance(time.Hour)
	in := indexPath("InRelease")
	g.want(in, http.StatusOK, files[in], cache.Stale)
	xzPackages := files[indexPath("main/binary-amd64/Packages.xz")]
	g.want(indexPath("main/binary-amd64/by-hash/SHA256/"+sum(xzPackages)), http.StatusOK, xzPackages, cache.Hit)
	g.want(indexPath("main/binary-amd64/Packages.xz"), http.StatusOK, xzPackages, cache.Hit)
	g.want(deb, http.StatusOK, helloAmd64.body, cache.Hit)

	// After a restart too: the registry is empty, the InRelease is read
	// stale through the engine, and the hits are hits.
	g.restart()
	g.want(indexPath("main/binary-amd64/Packages.xz"), http.StatusOK, xzPackages, cache.Hit)
	g.want(deb, http.StatusOK, helloAmd64.body, cache.Hit)
	// What is not held fails, and says so.
	g.want(helloArm64.path(), http.StatusBadGateway, "", cache.Failed)
}

// Nothing held and the upstream down: a 502, not a 404.
func TestReleaseWithNothingHeldAndTheUpstreamDown(t *testing.T) {
	g := newRig(t, rigOptions{})
	g.ups["up"].setDown(true)
	g.want(indexPath("InRelease"), http.StatusBadGateway, "", cache.Failed)
	g.want(indexPath("main/binary-amd64/Packages.xz"), http.StatusBadGateway, "", cache.Failed)
}

// §4.6: an InRelease within a day of its Valid-Until, or past it, raises a
// warning once per suite per day.
func TestValidUntilEvent(t *testing.T) {
	g := newRig(t, rigOptions{ttl: time.Minute})
	s := g1()
	s.validUntil = "Fri, 26 Sep 2026 06:00:00 UTC" // the rig's clock is 25 Sep, 12:00 UTC
	files := s.files()
	g.ups["up"].publish(files)
	in := indexPath("InRelease")
	g.want(in, http.StatusOK, files[in], "")
	g.want(in, http.StatusOK, files[in], "")
	got := g.eventsWith("Valid-Until")
	if len(got) != 1 || !strings.Contains(got[0], "dists/kmtest expires") {
		t.Fatalf("events %q", got)
	}
	g.clock.advance(24 * time.Hour)
	g.want(in, http.StatusOK, files[in], "")
	got = g.eventsWith("Valid-Until")
	if len(got) != 2 || !strings.Contains(got[0], "expired") {
		t.Fatalf("the next day: events %q", got)
	}

	// Far from its date: no warning.
	g2 := newRig(t, rigOptions{})
	s.validUntil = "Fri, 02 Oct 2026 06:00:00 UTC"
	g2.ups["up"].publish(s.files())
	g2.want(in, http.StatusOK, "", "")
	if got := g2.eventsWith("Valid-Until"); len(got) != 0 {
		t.Errorf("events %q", got)
	}
}

// §4.3: a suite whose InRelease has no SHA256 section, or does not parse,
// has its index files served as other-class objects, with one warning.
func TestSuitesWithoutTheConsistencyRule(t *testing.T) {
	for name, s := range map[string]suite{
		"no SHA256":   {name: kmSuite, archs: []string{"amd64"}, components: []string{"main"}, debs: []deb{helloAmd64}, noSHA256: true},
		"not a parse": {name: kmSuite, archs: []string{"amd64"}, components: []string{"main"}, debs: []deb{helloAmd64}, broken: true},
	} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t, rigOptions{})
			files := s.files()
			g.ups["up"].publish(files)
			in := indexPath("InRelease")
			g.want(in, http.StatusOK, files[in], cache.Miss)
			g.want(in, http.StatusOK, files[in], cache.Hit)
			p := indexPath("main/binary-amd64/Packages.gz")
			g.want(p, http.StatusOK, files[p], cache.Miss)
			g.want(p, http.StatusOK, files[p], cache.Hit)
			if !g.held("up", p) {
				t.Errorf("%s is kept under its own path", p)
			}
			if got := g.eventsWith("without the consistency rule"); len(got) != 1 {
				t.Errorf("events %q: one per repo and suite", got)
			}
			// A package file is not listed in any usable index: proxied.
			g.want(helloAmd64.path(), http.StatusOK, helloAmd64.body, cache.Passthrough)
			// A directory of the suite asked without its slash is a
			// listing: proxied, never stored at the parent key of the
			// component's index files.
			dir := indexPath("main")
			g.ups["up"].publish(map[string]string{dir: "<html>a listing</html>"})
			g.want(dir, http.StatusOK, "<html>a listing</html>", cache.Passthrough)
			if g.held("up", dir) {
				t.Errorf("%s is stored", dir)
			}
		})
	}
}

// An archive with no release file at all (a flat repository under dists/)
// has what is under dists/ served as it comes; a name with no "." is passed
// through, as in a suite whose release file gives no table.
func TestNoReleaseFileAtAll(t *testing.T) {
	g := newRig(t, rigOptions{})
	g.ups["up"].publish(map[string]string{"dists/flat/Packages.gz": "Package: x\n", "dists/flat/Packages": "Package: x\n"})
	g.want("dists/flat/Packages.gz", http.StatusOK, "Package: x\n", cache.Miss)
	g.want("dists/flat/Packages.gz", http.StatusOK, "Package: x\n", cache.Hit)
	g.want("dists/flat/Packages", http.StatusOK, "Package: x\n", cache.Passthrough)
	// A directory of such a suite asked without its slash is a listing:
	// proxied, never stored at the parent key of the files below it (§15
	// row 4.1).
	dir := "dists/flat/main"
	g.ups["up"].publish(map[string]string{dir: "<html>a listing</html>"})
	g.want(dir, http.StatusOK, "<html>a listing</html>", cache.Passthrough)
	if g.held("up", dir) {
		t.Errorf("%s is stored", dir)
	}
}

// The deny list matches a package by its name, wherever its file is: a flat
// repository's .deb under dists/<suite>/ outside pool/ is named as one under
// pool/ is (§7), so an entry that blocks it there blocks it here.
func TestDenyList(t *testing.T) {
	g := newRig(t, rigOptions{deny: []string{"km-hello", "*/Sources.gz", "km-flat"}})
	s := g1()
	flat := deb{name: "km-flat", version: "1", arch: "amd64", component: "main", body: "a flat package",
		filename: indexPath("main/binary-amd64/km-flat_1_amd64.deb")}
	s.debs = append(s.debs, flat)
	g.ups["up"].publish(s.files())
	g.update(s)
	g.want(helloAmd64.path(), http.StatusForbidden, "", cache.Refused)
	g.want(indexPath("main/source/Sources.gz"), http.StatusForbidden, "", cache.Refused)
	g.want(flat.path(), http.StatusForbidden, "", cache.Refused)
	g.want(dataAll.path(), http.StatusOK, dataAll.body, cache.Miss)
	// A suite with no release file serves what is under its dists/ as it
	// comes, a package name included: the deny list matches its package
	// there too, not only its path.
	untabled := "dists/flat/km-flat_1_amd64.deb"
	g.ups["up"].publish(map[string]string{untabled: "a flat package of a suite with no release file"})
	g.want(untabled, http.StatusForbidden, "", cache.Refused)
	if g.held("up", untabled) {
		t.Errorf("%s was stored", untabled)
	}
}

func TestNewReadsTheIndexCacheSize(t *testing.T) {
	if got := New(format.Deps{}).lookups.max; got != int64(config.DefaultAPTIndexCache) {
		t.Errorf("no configuration: %d", got)
	}
	cfg := &config.Config{APT: config.APT{IndexCache: 1 << 20}}
	if got := New(format.Deps{Config: cfg}).lookups.max; got != 1<<20 {
		t.Errorf("apt.index_cache: %d", got)
	}
	if New(format.Deps{}).Name() != config.FormatAPT {
		t.Error("Name")
	}
}

func TestGuidesAreTheTemplates(t *testing.T) {
	if got, want := len(New(format.Deps{}).Guides()), len(Templates()); got != want || want == 0 {
		t.Errorf("the format's Guides are not its Templates: %d guides, %d templates", got, want)
	}
}
