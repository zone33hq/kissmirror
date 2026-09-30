package apt

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/cache"
)

// §2, §4.3: the upstream moves to a new InRelease between a client's
// InRelease and its Packages request. The client gets the bytes its
// InRelease named, by plain path or by hash, whether or not the mirror's
// copy of the InRelease went stale in between.
func TestAClientGetsTheIndexItsInReleaseNamed(t *testing.T) {
	for _, stale := range []bool{false, true} {
		g := newRig(t, rigOptions{ttl: 5 * time.Minute})
		u := g.ups["up"]
		old, next := g1().files(), g2().files()
		u.publish(old)
		in := indexPath("InRelease")
		g.want(in, http.StatusOK, old[in], "")

		u.publish(next) // the push: new InRelease and plain paths, the old by-hash objects kept
		if stale {
			g.clock.advance(time.Hour)
		}
		plain := indexPath("main/binary-amd64/Packages.xz")
		if old[plain] == next[plain] {
			t.Fatal("the two generations must differ")
		}
		g.want(plain, http.StatusOK, old[plain], "")
		g.want(indexPath("main/binary-amd64/by-hash/SHA256/"+sum(old[plain])), http.StatusOK, old[plain], cache.Hit)

		// The next client's apt-get update, once the copy is stale, takes the
		// new generation.
		g.clock.advance(time.Hour)
		g.want(in, http.StatusOK, next[in], "")
		g.want(plain, http.StatusOK, next[plain], cache.Miss)
	}
}

// A plain path and its by-hash name are one stored object (§4.3), asked
// from the upstream once, under its by-hash URL.
func TestPlainPathAndByHashNameShareOneObject(t *testing.T) {
	g := newRig(t, rigOptions{})
	files := g1().files()
	u := g.ups["up"]
	u.publish(files)
	plain := indexPath("main/binary-arm64/Packages.gz")
	h := sum(files[plain])
	byHashPath := indexPath("main/binary-arm64/by-hash/SHA256/" + h)

	g.want(indexPath("InRelease"), http.StatusOK, "", "")
	resp := g.want(plain, http.StatusOK, files[plain], cache.Miss)
	if ct := resp.Header.Get("Content-Type"); ct != "application/gzip" && ct != "application/x-gzip" {
		t.Errorf("Content-Type %q", ct)
	}
	g.want(byHashPath, http.StatusOK, files[plain], cache.Hit)
	g.want(plain, http.StatusOK, files[plain], cache.Hit)

	if n := u.hitsOf(byHashPath); n != 1 {
		t.Errorf("the by-hash URL was asked %d times", n)
	}
	if n := u.hitsOf(plain); n != 0 {
		t.Errorf("with Acquire-By-Hash the plain URL is never asked: %d", n)
	}
	want := []string{"up:" + byHashPath, "up:" + indexPath("InRelease")}
	slices.Sort(want)
	if got := g.keys(); !slices.Equal(got, want) {
		t.Errorf("held %q, want %q", got, want)
	}
}

// Without Acquire-By-Hash the plain URL is asked, and verified: bytes of
// another generation are refused — a 502, or a transfer broken before its
// last byte — and nothing is stored (§4.3).
func TestAnIndexThatDoesNotMatchIsRefused(t *testing.T) {
	g := newRig(t, rigOptions{})
	s1, s2 := g1(), g2()
	s1.byHash, s2.byHash = false, false
	old, next := s1.files(), s2.files()
	u := g.ups["up"]
	u.publish(old)
	in, plain := indexPath("InRelease"), indexPath("main/binary-amd64/Packages")
	g.want(in, http.StatusOK, old[in], "")
	u.publish(next) // the plain path now holds bytes this client's InRelease does not name
	if !g.refused(plain) {
		t.Fatal("bytes the InRelease does not name were served")
	}
	if g.held("up", indexKey("", kmSuite, "main/binary-amd64", "SHA256", sum(old[plain]))) || g.held("up", indexKey("", kmSuite, "main/binary-amd64", "SHA256", sum(next[plain]))) {
		t.Error("a mismatch stores nothing")
	}
	// The engine raises the event (once per failed fill: a client may
	// retry a broken transfer).
	if got := g.eventsWith("hash mismatch"); len(got) == 0 {
		t.Error("no hash mismatch event")
	}
	// A held copy is what a client of that InRelease gets, whatever the
	// upstream publishes: a second rig fetched it before the push.
	g2 := newRig(t, rigOptions{})
	g2.ups["up"].publish(old)
	g2.want(in, http.StatusOK, old[in], "")
	g2.want(plain, http.StatusOK, old[plain], cache.Miss)
	g2.ups["up"].publish(next)
	g2.want(plain, http.StatusOK, old[plain], cache.Hit)
}

// A path the suite's release file does not list is a 404 that asks nothing
// upstream; so is a by-hash name of an algorithm the format does not key. A
// name with no "." is a directory, a listing (TestDirectoriesAreListings).
func TestUnlistedIndexPathsAreNotFound(t *testing.T) {
	g := newRig(t, rigOptions{})
	s := g1()
	s.sha512 = true
	files := s.files()
	u := g.ups["up"]
	u.publish(files)
	g.want(indexPath("InRelease"), http.StatusOK, "", "")
	before := u.totalHits()
	for _, p := range []string{
		indexPath("main/binary-amd64/Packages.bz2"),
		indexPath("main/i18n/Translation-en.xz"),
		indexPath("main/binary-amd64/by-hash/MD5Sum/0123456789abcdef0123456789abcdef"),
		indexPath("main/binary-amd64/by-hash/SHA256/not-a-hash"),
		indexPath("main/binary-amd64/by-hash/SHA512/" + sum512("not listed")),
	} {
		g.want(p, http.StatusNotFound, "", cache.NotFound)
	}
	if n := u.totalHits(); n != before {
		t.Errorf("the upstream was asked %d times", n-before)
	}
}

// A flat repository keeps its .deb files under dists/<suite>/ outside pool/:
// a package name the release file does not list is handed to the package
// path (§4.3), which finds it in the held Packages index, verifies it and
// stores it. One no index lists is proxied, as any unlisted package file.
func TestPackageFilesUnderDistsOutsidePool(t *testing.T) {
	g := newRig(t, rigOptions{})
	s := g1()
	flat := deb{name: "km-flat", version: "1", arch: "amd64", component: "main", body: "a flat package",
		filename: indexPath("main/binary-amd64/km-flat_1_amd64.deb")}
	s.debs = append(s.debs, flat)
	files := s.files()
	u := g.ups["up"]
	u.publish(files)
	g.update(s)
	g.want(flat.path(), http.StatusOK, flat.body, cache.Miss)
	g.want(flat.path(), http.StatusOK, flat.body, cache.Hit)
	if !g.held("up", flat.path()) {
		t.Errorf("%s is not stored", flat.path())
	}
	other := indexPath("main/binary-amd64/km-other_1_amd64.deb")
	u.publish(map[string]string{other: "not listed"})
	g.want(other, http.StatusOK, "not listed", cache.Passthrough)
}

// apt asks for by-hash/SHA512/<hex> when the release file lists SHA512: the
// file is found through the table and stored once, under its sha256.
func TestSHA512ByHashNames(t *testing.T) {
	g := newRig(t, rigOptions{})
	s := g1()
	s.sha512 = true
	files := s.files()
	g.ups["up"].publish(files)
	plain := indexPath("main/source/Sources.xz")
	g.want(indexPath("InRelease"), http.StatusOK, "", "")
	g.want(indexPath("main/source/by-hash/SHA512/"+sum512(files[plain])), http.StatusOK, files[plain], cache.Miss)
	g.want(indexPath("main/source/by-hash/SHA256/"+sum(files[plain])), http.StatusOK, files[plain], cache.Hit)
	g.want(plain, http.StatusOK, files[plain], cache.Hit)
}

// An upstream that dropped the object behind a by-hash name answers 404,
// and so does the mirror: apt's next update takes the next InRelease.
func TestADroppedByHashObjectIsNotFound(t *testing.T) {
	g := newRig(t, rigOptions{})
	files := g1().files()
	u := g.ups["up"]
	u.publish(files)
	plain := indexPath("main/binary-amd64/Packages.xz")
	byHashPath := indexPath("main/binary-amd64/by-hash/SHA256/" + sum(files[plain]))
	u.remove(byHashPath)
	g.want(indexPath("InRelease"), http.StatusOK, "", "")
	g.want(plain, http.StatusNotFound, "", cache.NotFound)
	g.want(byHashPath, http.StatusNotFound, "", cache.NotFound)
}

// An upstream that publishes no InRelease: apt falls back to Release and
// Release.gpg, and so does the format, served or looked up after a start.
func TestReleaseOnlySuites(t *testing.T) {
	g := newRig(t, rigOptions{})
	files := g1().files()
	u := g.ups["up"]
	u.publish(files)
	u.remove(indexPath("InRelease"))
	g.want(indexPath("InRelease"), http.StatusNotFound, "", cache.NotFound)
	g.want(indexPath("Release"), http.StatusOK, files[indexPath("Release")], cache.Miss)
	g.want(indexPath("Release.gpg"), http.StatusOK, files[indexPath("Release.gpg")], cache.Miss)
	plain := indexPath("main/binary-amd64/Packages.gz")
	g.want(plain, http.StatusOK, files[plain], cache.Miss)
	g.want(helloAmd64.path(), http.StatusOK, helloAmd64.body, cache.Miss)

	g.restart()
	plain = indexPath("main/binary-arm64/Packages.gz")
	g.want(plain, http.StatusOK, files[plain], cache.Miss)
	g.want(helloArm64.path(), http.StatusOK, helloArm64.body, cache.Miss)
}

// After a start, an index path is resolved through the suite's InRelease,
// looked up again. When the copy is replaced under both reads, the upstream
// is taken to be changing: the answer is a 502, not the Release, which this
// upstream does not publish — the index would then be served as if the
// suite had no release file, and stored at its plain path outside the
// consistency rule (§4.3).
func TestAReleaseReplacedUnderEveryReadIsNotReplacedByRelease(t *testing.T) {
	g := newRig(t, rigOptions{})
	files := g1().files()
	u := g.ups["up"]
	u.publish(files)
	u.remove(indexPath("Release"))
	g.want(indexPath("InRelease"), http.StatusOK, files[indexPath("InRelease")], cache.Miss)

	g.restart()
	g.opens.replace(indexPath("InRelease"))
	plain := indexPath("main/binary-amd64/Packages.gz")
	g.want(plain, http.StatusBadGateway, "", cache.Failed)
	if g.held("up", plain) {
		t.Errorf("%s is stored at its plain path", plain)
	}
	if n := u.hitsOf(indexPath("Release")); n != 0 {
		t.Errorf("the Release was asked %d times", n)
	}

	// Once the copy reads again, the index is served through the InRelease.
	g.opens.replace("")
	g.want(plain, http.StatusOK, files[plain], cache.Miss)
}

// A client one generation behind — its InRelease from before the push, the
// mirror's from after — asks for the by-hash names of its own InRelease:
// SHA512 names (packages.microsoft.com, apt-ftparchive's default) are found
// through the previous generation's table too, and answer that generation's
// bytes, labelled by the path the table gives them. Two generations are kept:
// the one before them is forgotten.
func TestByHashNamesOfThePreviousGeneration(t *testing.T) {
	g := newRig(t, rigOptions{ttl: 5 * time.Minute})
	u := g.ups["up"]
	s1 := g1()
	s1.sha512 = true
	s2 := g2()
	s2.sha512 = true
	s3 := g2()
	s3.sha512 = true
	s3.debs = append(s3.debs, deb{name: "km-extra", version: "1", arch: "amd64", component: "main", body: "g3"})
	f1, f2, f3 := s1.files(), s2.files(), s3.files()
	in := indexPath("InRelease")
	plain := indexPath("main/binary-amd64/Packages.xz")

	u.publish(f1)
	g.want(in, http.StatusOK, f1[in], "")
	u.publish(f2)
	g.clock.advance(time.Hour)
	g.want(in, http.StatusOK, f2[in], "") // the mirror now holds g2's

	old512 := indexPath("main/binary-amd64/by-hash/SHA512/" + sum512(f1[plain]))
	resp := g.want(old512, http.StatusOK, f1[plain], cache.Miss)
	if ct := resp.Header.Get("Content-Type"); ct != "application/x-xz" {
		t.Errorf("%s: Content-Type %q", old512, ct)
	}
	g.want(indexPath("main/binary-amd64/by-hash/SHA512/"+sum512(f2[plain])), http.StatusOK, f2[plain], cache.Miss)
	// The plain path is resolved through the newest table.
	g.want(plain, http.StatusOK, f2[plain], cache.Hit)

	// A third generation: the first is forgotten, the second still answers.
	u.publish(f3)
	g.clock.advance(time.Hour)
	g.want(in, http.StatusOK, f3[in], "")
	arm := indexPath("main/binary-arm64/Packages.xz")
	if f1[arm] == f2[arm] || f2[arm] != f3[arm] {
		t.Fatal("the arm64 index must change from g1 to g2 and not from g2 to g3")
	}
	g.want(indexPath("main/binary-arm64/by-hash/SHA512/"+sum512(f2[arm])), http.StatusOK, f2[arm], cache.Miss)
	g.want(indexPath("main/binary-arm64/by-hash/SHA512/"+sum512(f1[arm])), http.StatusNotFound, "", cache.NotFound)
}

// A by-hash name is labelled by the path its hash has in the release file,
// not by its hex, and so is the plain path served from the same object
// (§4.3). A name no table gives is application/octet-stream, never text.
func TestByHashNamesAreLabelledByTheirPath(t *testing.T) {
	g := newRig(t, rigOptions{})
	files := g1().files()
	u := g.ups["up"]
	u.publish(files)
	g.want(indexPath("InRelease"), http.StatusOK, "", "")
	plain := indexPath("main/binary-amd64/Packages.xz")
	for _, p := range []string{byHashOf(files, "main/binary-amd64/Packages.xz"), plain} {
		if ct := g.want(p, http.StatusOK, files[plain], "").Header.Get("Content-Type"); ct != "application/x-xz" {
			t.Errorf("%s: Content-Type %q", p, ct)
		}
	}
	stray := indexPath("main/binary-amd64/by-hash/SHA256/" + sum("an object of no generation held"))
	u.publish(map[string]string{stray: "an object of no generation held"})
	if ct := g.want(stray, http.StatusOK, "", cache.Miss).Header.Get("Content-Type"); ct != octetStream {
		t.Errorf("%s: Content-Type %q", stray, ct)
	}
}
