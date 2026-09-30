package apt

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"github.com/zone33hq/kissmirror/internal/cache"
	"github.com/zone33hq/kissmirror/internal/config"
)

// byHashOf is the by-hash path of an index file of the default suite.
func byHashOf(files map[string]string, rel string) string {
	return indexPath(dirOf(rel) + "/by-hash/SHA256/" + sum(files[indexPath(rel)]))
}

// §4.4: a miss is verified through the held index and stored; the next
// request is a hit. Binary and source files alike.
func TestPackageFilesAreVerifiedThroughTheHeldIndexes(t *testing.T) {
	g := newRig(t, rigOptions{})
	s := g1()
	files := s.files()
	u := g.ups["up"]
	u.publish(files)
	g.update(s)

	for _, p := range []string{helloAmd64.path(), helloArm64.path(), dataAll.path(),
		helloSrc.dir() + "/km-hello_1.0.dsc", helloSrc.dir() + "/km-hello_1.0.tar.xz"} {
		resp := g.want(p, http.StatusOK, files[p], cache.Miss)
		if strings.HasSuffix(p, ".deb") && resp.Header.Get("Content-Type") != debPackage {
			t.Errorf("%s: Content-Type %q", p, resp.Header.Get("Content-Type"))
		}
		g.want(p, http.StatusOK, files[p], cache.Hit)
		if !g.held("up", p) {
			t.Errorf("%s is not held under its path", p)
		}
		if n := u.hitsOf(p); n != 1 {
			t.Errorf("%s asked %d times", p, n)
		}
	}
	// The indexes the update fetched were read from the store: none was
	// asked for again.
	for _, rel := range []string{"main/binary-amd64/Packages.xz", "main/binary-arm64/Packages.xz", "main/source/Sources.xz"} {
		if n := u.hitsOf(byHashOf(files, rel)); n != 1 {
			t.Errorf("%s asked %d times", rel, n)
		}
	}
}

// A hit reads no index (§4.4): after a start, with an empty registry and an
// empty LRU, a held file is a hit, and nothing is asked upstream.
func TestAHitReadsNoIndex(t *testing.T) {
	g := newRig(t, rigOptions{})
	s := g1()
	files := s.files()
	u := g.ups["up"]
	u.publish(files)
	g.update(s)
	g.want(helloAmd64.path(), http.StatusOK, files[helloAmd64.path()], cache.Miss)

	g.restart()
	before := u.totalHits()
	g.want(helloAmd64.path(), http.StatusOK, files[helloAmd64.path()], cache.Hit)
	resp, _ := g.get(helloAmd64.path(), "Range", "bytes=0-4")
	if resp.StatusCode != http.StatusPartialContent || resp.Header.Get(cache.CacheHeader) != string(cache.Hit) {
		t.Errorf("a Range on a hit: %d %s", resp.StatusCode, resp.Header.Get(cache.CacheHeader))
	}
	if n := u.totalHits(); n != before {
		t.Errorf("a hit asked the upstream %d times", n-before)
	}
	if g.fmt.lookups.used != 0 || len(g.fmt.suites.suites) != 0 {
		t.Error("a hit read an index")
	}
}

// A hit is one served object: it records one access stamp, as a hit of any
// format does (step-1 spec §6.7). Asking the store whether the file is held
// must not count as a second use, or cleanup would see hits twice.
func TestAHitRecordsOneAccessStamp(t *testing.T) {
	g := newRig(t, rigOptions{})
	s := g1()
	files := s.files()
	g.ups["up"].publish(files)
	g.update(s)
	p := helloAmd64.path()
	g.want(p, http.StatusOK, files[p], cache.Miss)

	g.eng.Stamps().Drain()
	g.want(p, http.StatusOK, files[p], cache.Hit)
	var hits int64
	for _, a := range g.eng.Stamps().Drain() {
		if a.Key == p {
			hits += a.Hits
		}
	}
	if hits != 1 {
		t.Errorf("a hit recorded %d access stamps, want 1", hits)
	}
}

// §4.4 step 1: the candidates are restricted by architecture ("_all" going
// to every one), and an index a client was served that the store no longer
// holds is fetched again by hash — the case of an index evicted by cleanup —
// before the file is served.
func TestLookupNarrowsByArchitecture(t *testing.T) {
	g := newRig(t, rigOptions{})
	s := g1()
	files := s.files()
	u := g.ups["up"]
	u.publish(files)
	g.want(indexPath("InRelease"), http.StatusOK, "", "")
	// Every index served, then the arm64 one evicted by cleanup.
	for _, rel := range []string{"main/binary-amd64/Packages.xz", "main/binary-arm64/Packages.xz", "main/source/Sources.xz"} {
		g.want(byHashOf(files, rel), http.StatusOK, files[indexPath(rel)], cache.Miss)
		if err := g.st.Delete(ctx, g.id("up", byHashOf(files, rel))); err != nil {
			t.Fatal(err)
		}
	}

	g.want(helloArm64.path(), http.StatusOK, helloArm64.body, cache.Miss)
	if n := u.hitsOf(byHashOf(files, "main/binary-arm64/Packages.xz")); n != 2 {
		t.Errorf("the arm64 index, served then evicted, was asked %d times, want 2", n)
	}
	for _, rel := range []string{"main/binary-amd64/Packages.xz", "main/source/Sources.xz"} {
		if n := u.hitsOf(byHashOf(files, rel)); n != 1 {
			t.Errorf("%s was read for an arm64 package", rel)
		}
	}
	// _all: every architecture's index lists it, and the one already in the
	// LRU (arm64, read above) answers, without reading another (§4.4 step 1).
	g.want(dataAll.path(), http.StatusOK, dataAll.body, cache.Miss)
	if n := u.hitsOf(byHashOf(files, "main/binary-amd64/Packages.xz")); n != 1 {
		t.Errorf("binary-amd64 was read for an _all package the arm64 index lists: %d", n)
	}

	// With no index in the LRU, the one a client was served comes first: that
	// is the architecture the clients use, and it is held.
	g.restart()
	g.want(indexPath("InRelease"), http.StatusOK, "", "")
	g.want(byHashOf(files, "main/binary-arm64/Packages.xz"), http.StatusOK, "", cache.Hit)
	if err := g.st.Delete(ctx, g.id("up", dataAll.path())); err != nil {
		t.Fatal(err)
	}
	g.want(dataAll.path(), http.StatusOK, dataAll.body, cache.Miss)
	if n := u.hitsOf(byHashOf(files, "main/binary-amd64/Packages.xz")); n != 1 {
		t.Errorf("binary-amd64 was read for an _all package the served arm64 index lists: %d", n)
	}

	// A suite that publishes one architecture only still lists _all there.
	g2 := newRig(t, rigOptions{})
	one := g1()
	one.archs = []string{"arm64"}
	g2.ups["up"].publish(one.files())
	g2.update(one)
	g2.want(dataAll.path(), http.StatusOK, dataAll.body, cache.Miss)
}

// A path under pool/<component>/ reads that component's indexes only;
// Debian security's pool/updates/<component>/ is matched on its second
// segment.
func TestLookupNarrowsByComponent(t *testing.T) {
	g := newRig(t, rigOptions{})
	s := g1()
	s.components = []string{"contrib", "main"}
	extra := deb{name: "km-extra", version: "1", arch: "amd64", component: "contrib", body: "contrib package"}
	sec := deb{name: "km-sec", version: "1", arch: "amd64", component: "main", body: "security fix",
		filename: "pool/updates/main/k/km-sec/km-sec_1_amd64.deb"}
	s.debs = append(s.debs, extra, sec)
	files := s.files()
	u := g.ups["up"]
	u.publish(files)
	g.update(s)

	g.want(extra.path(), http.StatusOK, extra.body, cache.Miss)
	if !g.fmt.lookups.has(sum(files[indexPath("contrib/binary-amd64/Packages.xz")])) ||
		g.fmt.lookups.has(sum(files[indexPath("main/binary-amd64/Packages.xz")])) {
		t.Error("a contrib file read main's index, or not contrib's")
	}
	g.want(sec.path(), http.StatusOK, sec.body, cache.Miss)
	if !g.fmt.lookups.has(sum(files[indexPath("main/binary-amd64/Packages.xz")])) {
		t.Error("pool/updates/main/ is main's")
	}
	if g.fmt.PackageName(sec.path()) != "km-sec" {
		t.Error("PackageName")
	}
}

// Docker keeps its pool under dists/<suite>/pool/: a file there is looked up
// in that suite's indexes only (§4.4 step 1).
func TestLookupDockerLayout(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.ups["up"]
	var all []suite
	for _, name := range []string{"jammy", "noble"} {
		s := suite{root: "ubuntu/", name: name, archs: []string{"amd64"}, components: []string{"stable"}, byHash: true,
			debs: []deb{{name: "containerd.io", version: "1.7", arch: "amd64", component: "stable", body: "containerd for " + name,
				filename: "dists/" + name + "/pool/stable/amd64/containerd.io_1.7_amd64.deb"}}}
		u.publish(s.files())
		all = append(all, s)
		g.update(s)
	}
	p := "ubuntu/dists/noble/pool/stable/amd64/containerd.io_1.7_amd64.deb"
	g.want(p, http.StatusOK, "containerd for noble", cache.Miss)
	jammy := all[0].files()
	if g.fmt.lookups.has(sum(jammy["ubuntu/dists/jammy/stable/binary-amd64/Packages.xz"])) {
		t.Error("the jammy index was read for a noble file")
	}
	if g.fmt.PackageName(p) != "containerd.io" {
		t.Error("PackageName")
	}
}

// §4.4 step 3, §5.3: the upstreams are asked in order, and the first whose
// held index lists the file gives it; a suite only the second upstream has
// is looked up there.
func TestLookupFirstMatchAcrossUpstreams(t *testing.T) {
	g := newRig(t, rigOptions{upstreams: []string{"first", "second"}})
	shared := deb{name: "km-shared", version: "1", arch: "amd64", component: "main"}
	a := suite{name: "one", archs: []string{"amd64"}, components: []string{"main"}, byHash: true}
	a.debs = []deb{withBody(shared, "from first")}
	b := suite{name: "two", archs: []string{"amd64"}, components: []string{"main"}, byHash: true}
	only := deb{name: "km-only", version: "1", arch: "amd64", component: "main", body: "only in second"}
	b.debs = []deb{withBody(shared, "from second"), only}
	g.ups["first"].publish(a.files())
	g.ups["second"].publish(b.files())
	// The second upstream's pool file of km-shared is at the same path.
	g.update(a)
	g.update(b) // the first answers 404: failover

	g.want(shared.path(), http.StatusOK, "from first", cache.Miss)
	g.want(only.path(), http.StatusOK, "only in second", cache.Miss)
	want := []string{"first:dists/one/InRelease", "first:" + shared.path(), "second:dists/two/InRelease", "second:" + only.path()}
	var got []string
	for _, k := range g.keys() {
		if !strings.Contains(k, "by-hash") {
			got = append(got, k)
		}
	}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("held %q, want %q", got, want)
	}
	// Held under the second upstream, it is a hit there.
	g.restart()
	g.want(only.path(), http.StatusOK, "only in second", cache.Hit)
}

func withBody(d deb, body string) deb { d.body = body; return d }

// §4.4 step 2, §15 row 4.4: the candidates are ranked across all the suites
// of an upstream, not within each. An "_all" package only a later suite
// lists (bookworm-updates' tzdata) is found in that suite's served index
// before an earlier suite's unserved indexes are fetched: the clients'
// architecture is read in every suite, and no other architecture is fetched.
func TestLookupRanksAcrossSuites(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.ups["up"]
	tz := deb{name: "km-tz", version: "2", arch: "all", component: "main", body: "an update of km-tz"}
	base := suite{name: kmSuite, archs: []string{"amd64", "arm64"}, components: []string{"main"}, byHash: true,
		debs: []deb{helloAmd64, helloArm64}}
	updates := suite{name: kmSuite + "-updates", archs: []string{"amd64", "arm64"}, components: []string{"main"}, byHash: true,
		debs: []deb{tz}}
	for _, s := range []suite{base, updates} {
		files := s.files()
		u.publish(files)
		// A client on amd64: the InRelease and the amd64 index of each suite.
		in := "dists/" + s.name + "/InRelease"
		g.want(in, http.StatusOK, files[in], "")
		plain := "dists/" + s.name + "/main/binary-amd64/Packages.xz"
		g.want("dists/"+s.name+"/main/binary-amd64/by-hash/SHA256/"+sum(files[plain]), http.StatusOK, files[plain], "")
	}
	before := u.totalHits()
	g.want(tz.path(), http.StatusOK, tz.body, cache.Miss)
	if n := u.totalHits() - before; n != 1 {
		t.Errorf("the upstream was asked %d times for an _all package the served index of the later suite lists, want 1 (the file)", n)
	}
	for _, s := range []suite{base, updates} {
		files := s.files()
		plain := "dists/" + s.name + "/main/binary-arm64/Packages.xz"
		if n := u.hitsOf("dists/" + s.name + "/main/binary-arm64/by-hash/SHA256/" + sum(files[plain])); n != 0 {
			t.Errorf("the arm64 index of %s was fetched %d times", s.name, n)
		}
	}
}

// §4.4 step 4: a file no held index lists is proxied from the first
// upstream, not stored, with one event per repo per start, which names the
// first such file: a client whose lists did not come through the mirror asks
// for many, and one line says what to do about all of them.
func TestAnUnlistedFileIsProxiedNotStored(t *testing.T) {
	g := newRig(t, rigOptions{})
	s := g1()
	u := g.ups["up"]
	u.publish(s.files())
	stray := "pool/main/s/stray/stray_1_amd64.deb"
	u.publish(map[string]string{stray: "not in any index"})
	g.update(s)

	g.want(stray, http.StatusOK, "not in any index", cache.Passthrough)
	g.want(stray, http.StatusOK, "not in any index", cache.Passthrough)
	if g.held("up", stray) {
		t.Error("an unlisted file is never stored")
	}
	other := "pool/main/s/stray/stray-doc_1_all.deb"
	u.publish(map[string]string{other: "not in any index either"})
	g.want(other, http.StatusOK, "not in any index either", cache.Passthrough)
	if got := g.eventsWith("listed in no index"); len(got) != 1 || !strings.Contains(got[0], stray) {
		t.Errorf("events %q, want one naming %s", got, stray)
	}
	g.want("pool/main/s/stray/gone_1_amd64.deb", http.StatusNotFound, "", cache.NotFound)

	// After a start, before the next update: the same rule for a listed
	// file, which is then proxied too.
	g.restart()
	g.want(helloAmd64.path(), http.StatusOK, helloAmd64.body, cache.Passthrough)
	if g.held("up", helloAmd64.path()) {
		t.Error("stored without a verified hash")
	}
}

// §4.4 step 1: a lookup reads only the indexes a client was served or the
// store holds. A package file no index lists — a superseded "_all" package,
// a name made up — walks the served indexes and fetches no other one: not
// another architecture's, not the installer's, not the Sources. The mirror
// fetches for a lookup nothing its clients did not ask for first.
func TestAnUnlistedFileFetchesNoIndexNoClientWasServed(t *testing.T) {
	g := newRig(t, rigOptions{})
	s := g1()
	udeb := deb{name: "km-udeb", version: "1.0", arch: "amd64", component: "main", body: "an installer package",
		filename: "pool/main/k/km-udeb/km-udeb_1.0_amd64.udeb"}
	s.debs = append(s.debs, udeb)
	files := s.files()
	u := g.ups["up"]
	u.publish(files)
	stray := "pool/main/s/stray/stray_0.0.1_all.deb"
	u.publish(map[string]string{stray: "listed nowhere"})
	// A client on amd64: the InRelease and the amd64 index only.
	g.want(indexPath("InRelease"), http.StatusOK, files[indexPath("InRelease")], "")
	g.want(byHashOf(files, "main/binary-amd64/Packages.xz"), http.StatusOK, "", cache.Miss)

	before := u.totalHits()
	g.want(stray, http.StatusOK, "listed nowhere", cache.Passthrough)
	if n := u.totalHits() - before; n != 1 {
		t.Errorf("an unlisted file asked the upstream %d times, want 1 (the file)", n)
	}
	for _, rel := range []string{"main/binary-arm64/Packages.xz", "main/debian-installer/binary-amd64/Packages.xz", "main/source/Sources.xz"} {
		if n := u.hitsOf(byHashOf(files, rel)); n != 0 {
			t.Errorf("%s, which no client was served, was fetched %d times", rel, n)
		}
	}
	// A listed file of an architecture no client was served is proxied too.
	g.want(helloArm64.path(), http.StatusOK, helloArm64.body, cache.Passthrough)
	if n := u.hitsOf(byHashOf(files, "main/binary-arm64/Packages.xz")); n != 0 {
		t.Errorf("the arm64 index was fetched %d times", n)
	}

	// After a start the served set is empty, but an index the store holds
	// is read from it: a listed file is verified, nothing else is fetched.
	g.restart()
	g.want(indexPath("InRelease"), http.StatusOK, files[indexPath("InRelease")], cache.Hit)
	before = u.totalHits()
	g.want(helloAmd64.path(), http.StatusOK, helloAmd64.body, cache.Miss)
	if n := u.totalHits() - before; n != 1 {
		t.Errorf("a file the held index lists asked the upstream %d times, want 1 (the file)", n)
	}
}

// indexReads counts the index objects read from the store since the last
// call: each read records an access stamp (cache.Engine.OpenFile), and a
// lookup that parses no index records none.
func indexReads(g *rig) int {
	n := 0
	for _, a := range g.eng.Stamps().Drain() {
		if strings.Contains(a.Key, "/by-hash/") {
			n++
		}
	}
	return n
}

// §4.4 step 4: a file no index lists is remembered as unlisted until one of
// the repo's suites has a new generation, or a client is served an index it
// was not before: asked again, it is proxied with no lookup at all. An
// anonymous client cannot make the mirror parse its indexes over and over
// with one name.
func TestAnUnlistedFileIsLookedUpOnceUntilANewGeneration(t *testing.T) {
	// A bound of 10 bytes keeps no table in the LRU: every lookup reads
	// the held indexes from the store, and indexReads sees it.
	g := newRig(t, rigOptions{indexCache: config.Size(10)})
	s := g1()
	u := g.ups["up"]
	u.publish(s.files())
	stray := deb{name: "km-stray", version: "0.0.1", arch: "all", component: "main", body: "listed in the next push"}
	u.publish(map[string]string{stray.path(): stray.body})
	g.update(s)
	indexReads(g)

	g.want(stray.path(), http.StatusOK, stray.body, cache.Passthrough)
	if n := indexReads(g); n == 0 {
		t.Fatal("the first request read no index")
	}
	g.want(stray.path(), http.StatusOK, stray.body, cache.Passthrough)
	if n := indexReads(g); n != 0 {
		t.Errorf("the second request for an unlisted file read %d indexes", n)
	}

	// A push lists it: the new generation is looked up, and the file is
	// verified and stored. It comes first in its index, which the bound of
	// 10 bytes reads no further than.
	next := g2()
	next.debs = append([]deb{stray}, next.debs...)
	u.publish(next.files())
	g.clock.advance(10 * time.Minute) // past the ttl: the InRelease is revalidated
	g.update(next)
	g.want(stray.path(), http.StatusOK, stray.body, cache.Miss)
	if !g.held("up", stray.path()) {
		t.Error("a file the new generation lists was not stored")
	}
}

// An index served for the first time is new to the lookups as a generation
// is: a client on another architecture runs apt-get update, and the files
// only its index lists, proxied until then, are verified and stored.
func TestANewlyServedIndexEndsTheUnlistedMemory(t *testing.T) {
	g := newRig(t, rigOptions{})
	s := g1()
	files := s.files()
	g.ups["up"].publish(files)
	g.want(indexPath("InRelease"), http.StatusOK, "", "")
	g.want(byHashOf(files, "main/binary-amd64/Packages.xz"), http.StatusOK, "", cache.Miss)
	g.want(helloArm64.path(), http.StatusOK, helloArm64.body, cache.Passthrough)
	g.want(byHashOf(files, "main/binary-arm64/Packages.xz"), http.StatusOK, "", cache.Miss)
	g.want(helloArm64.path(), http.StatusOK, helloArm64.body, cache.Miss)
}

// A .deb is looked up outside debian-installer and a .udeb only inside it
// (§4.4 step 1): the installer's indexes list no .deb, and the others no
// .udeb, so neither is read for the other.
func TestLookupSplitsTheInstallerIndexes(t *testing.T) {
	g := newRig(t, rigOptions{})
	s := g1()
	s.archs = []string{"amd64"}
	udeb := deb{name: "km-udeb", version: "1.0", arch: "amd64", component: "main", body: "an installer package",
		filename: "pool/main/k/km-udeb/km-udeb_1.0_amd64.udeb"}
	s.debs = append(s.debs, udeb)
	files := s.files()
	u := g.ups["up"]
	u.publish(files)
	regular, installer := "main/binary-amd64/Packages.xz", "main/debian-installer/binary-amd64/Packages.xz"
	g.want(indexPath("InRelease"), http.StatusOK, "", "")
	g.want(byHashOf(files, regular), http.StatusOK, "", cache.Miss)
	g.want(byHashOf(files, installer), http.StatusOK, "", cache.Miss)
	regularHex, installerHex := sum(files[indexPath(regular)]), sum(files[indexPath(installer)])

	strayDeb, strayUdeb := "pool/main/s/stray/stray_1_all.deb", "pool/main/s/stray/stray-udeb_1_all.udeb"
	u.publish(map[string]string{strayDeb: "a deb", strayUdeb: "a udeb"})
	g.want(strayDeb, http.StatusOK, "a deb", cache.Passthrough)
	if g.fmt.lookups.has(installerHex) || !g.fmt.lookups.has(regularHex) {
		t.Errorf("a .deb read the installer's index (%v) or not the regular one (%v)",
			g.fmt.lookups.has(installerHex), g.fmt.lookups.has(regularHex))
	}
	g.restart()
	g.want(indexPath("InRelease"), http.StatusOK, "", "")
	g.want(strayUdeb, http.StatusOK, "a udeb", cache.Passthrough)
	if g.fmt.lookups.has(regularHex) || !g.fmt.lookups.has(installerHex) {
		t.Errorf("a .udeb read the regular index (%v) or not the installer's (%v)",
			g.fmt.lookups.has(regularHex), g.fmt.lookups.has(installerHex))
	}
	g.want(udeb.path(), http.StatusOK, udeb.body, cache.Miss)
	g.want(helloAmd64.path(), http.StatusOK, helloAmd64.body, cache.Miss)
}

// The served set is bounded, and past its bound it forgets the index served
// longest ago, one at a time: not every index at once, which would send the
// lookups back to fetching.
func TestServedSetEvictsInOrder(t *testing.T) {
	g := newRegistry()
	for i := range maxServed + 1 {
		g.markServed("r", fmt.Sprintf("%064x", i))
	}
	if g.wasServed(fmt.Sprintf("%064x", 0)) {
		t.Error("the index served first was kept past the bound")
	}
	for _, i := range []int{1, maxServed / 2, maxServed} {
		if !g.wasServed(fmt.Sprintf("%064x", i)) {
			t.Errorf("index %d was forgotten", i)
		}
	}
	// Served again, an index is the newest: the next one out is another.
	g.markServed("r", fmt.Sprintf("%064x", 1))
	g.markServed("r", "new")
	if !g.wasServed(fmt.Sprintf("%064x", 1)) || g.wasServed(fmt.Sprintf("%064x", 2)) {
		t.Error("the served set is not evicted in order of use")
	}
}

// The memory of unlisted files is bounded, evicted in order, and an entry
// holds only for the epoch it was recorded in.
func TestUnlistedMemoryIsBounded(t *testing.T) {
	c := newUnlisted()
	for i := range maxUnlisted + 1 {
		c.add(fmt.Sprint(i), 1)
	}
	if c.has("0", 1) {
		t.Error("the entry recorded first was kept past the bound")
	}
	if !c.has("1", 1) || !c.has(fmt.Sprint(maxUnlisted), 1) {
		t.Error("an entry within the bound was forgotten")
	}
	if c.has("1", 2) {
		t.Error("an entry holds past its epoch")
	}
	if n := len(c.items); n != maxUnlisted {
		t.Errorf("%d entries", n)
	}
}

// A package file whose bytes do not match its index is refused, nothing is
// stored, and a good copy held keeps serving (§4.4 step 3, §10 criterion 5).
func TestAPackageThatDoesNotMatchIsRefused(t *testing.T) {
	g := newRig(t, rigOptions{})
	s := g1()
	u := g.ups["up"]
	u.publish(s.files())
	g.update(s)
	u.corrupt(helloAmd64.path(), "KM-APT-OK g1 amd6X")
	if !g.refused(helloAmd64.path()) {
		t.Fatal("altered bytes were served")
	}
	if g.held("up", helloAmd64.path()) {
		t.Error("a mismatch stores nothing")
	}
	g.want(helloArm64.path(), http.StatusOK, helloArm64.body, cache.Miss)
	u.corrupt(helloArm64.path(), "altered")
	g.want(helloArm64.path(), http.StatusOK, helloArm64.body, cache.Hit)
}

// An index the engine cannot hold now — a nearly full disk — is no match:
// the file is proxied (brief §A.1).
func TestLowDiskProxiesPackageFiles(t *testing.T) {
	g := newRig(t, rigOptions{})
	s := g1()
	g.ups["up"].publish(s.files())
	g.want(indexPath("InRelease"), http.StatusOK, "", "")
	g.eng.SetLowDisk(true)
	g.want(helloAmd64.path(), http.StatusOK, helloAmd64.body, cache.Passthrough)
	if g.held("up", helloAmd64.path()) {
		t.Error("stored on a full disk")
	}
	if got := g.eventsWith("could not be read"); len(got) != 0 {
		t.Errorf("events %q: a full disk is not a broken index", got)
	}
}

// An index that does not parse is skipped as a candidate, with an event;
// its bytes are still served, since they passed the hash check (§4.4). So is
// one whose compressed bytes outrun its text (maxIndexOverhead).
func TestAnIndexThatDoesNotParseIsSkipped(t *testing.T) {
	// A Packages.xz that is not xz, which the InRelease names all the same.
	t.Run("not xz", func(t *testing.T) { testAnUnreadableIndex(t, "not xz at all") })
	t.Run("empty delta blocks", func(t *testing.T) { testAnUnreadableIndex(t, string(deltaBlocks(100_000))) })
}

func testAnUnreadableIndex(t *testing.T, bad string) {
	g := newRig(t, rigOptions{})
	s := g1()
	s.only = []string{".xz"}
	files := s.files()
	rel := "main/binary-amd64/Packages.xz"
	files[indexPath(rel)] = bad
	files[indexPath("main/binary-amd64/by-hash/SHA256/"+sum(bad))] = bad
	in := strings.Replace(files[indexPath("InRelease")], sum(compress(indexText(s, "amd64"), ".xz")), sum(bad), 1)
	files[indexPath("InRelease")] = in
	g.ups["up"].publish(files)
	g.want(indexPath("InRelease"), http.StatusOK, in, "")
	g.want(indexPath(rel), http.StatusOK, bad, cache.Miss)
	g.want(helloAmd64.path(), http.StatusOK, helloAmd64.body, cache.Passthrough)
	if got := g.eventsWith("could not be read"); len(got) != 1 {
		t.Errorf("events %q", got)
	}
}

// indexText is the Packages text of the default suite for an architecture,
// as suite.files builds it.
func indexText(s suite, arch string) string {
	var b strings.Builder
	for _, d := range s.debs {
		if d.arch == arch || d.arch == "all" {
			fmt.Fprintf(&b, "Package: %s\nVersion: %s\nArchitecture: %s\nFilename: %s\nSize: %d\nSHA256: %s\n"+
				"Description: the %s test package\n a continuation line\n .\n Filename: not/a/field.deb\n\n",
				d.name, d.version, d.arch, d.path(), len(d.body), sum(d.body), d.name)
		}
	}
	return b.String()
}

// The LRU of §4.4 step 2 under apt.index_cache: a table that does not fit is
// used and not kept, and the package is served all the same.
func TestIndexCacheBound(t *testing.T) {
	g := newRig(t, rigOptions{indexCache: config.Size(10)})
	s := g1()
	g.ups["up"].publish(s.files())
	g.update(s)
	g.want(helloAmd64.path(), http.StatusOK, helloAmd64.body, cache.Miss)
	g.want(helloArm64.path(), http.StatusOK, helloArm64.body, cache.Miss)
	if g.fmt.lookups.used != 0 || g.fmt.lookups.order.Len() != 0 {
		t.Errorf("a table larger than the bound was kept: %d bytes", g.fmt.lookups.used)
	}
}

// An index larger than apt.index_cache is read up to the bound and no
// further (§4.4 step 2): the files it lists before the bound are verified
// and stored, the ones after it are proxied as unlisted, and the memory a
// lookup takes stays near the bound however large the index.
func TestAnIndexPastTheBoundIsReadNoFurther(t *testing.T) {
	g := newRig(t, rigOptions{indexCache: config.Size(10)})
	s := g1()
	g.ups["up"].publish(s.files())
	g.update(s)
	// Each binary index lists km-hello first and km-data after it.
	g.want(helloAmd64.path(), http.StatusOK, helloAmd64.body, cache.Miss)
	g.want(dataAll.path(), http.StatusOK, dataAll.body, cache.Passthrough)
	if g.held("up", dataAll.path()) {
		t.Error("a file past the bound was stored")
	}
	if got := g.eventsWith("could not be read"); len(got) != 0 {
		t.Errorf("events %q", got)
	}
}

// The text of an index is read up to a multiple of apt.index_cache and no
// further, like the table's own bound (§4.4 step 2, §15 row 4.4): text that
// never lists a file — a garbage index that decompresses at a high ratio —
// is not decoded to its end. Reaching that point stops the parse as the
// budget does: the files read are used and the table is not kept; the stanza
// cut there lists nothing.
func TestAnIndexTextPastTheBoundIsReadNoFurther(t *testing.T) {
	const budget = 1 << 10
	stanza := "Package: p\nFilename: pool/p_1_all.deb\nSHA256: " + hexA + "\n\n"
	r := io.MultiReader(
		strings.NewReader(stanza),
		&repeated{line: "Description: nothing to list\n", n: 1 << 20}, // 29 MiB, far past the bound
		strings.NewReader("Filename: pool/q_1_all.deb\nSHA256: "+hexB+"\n\n"),
		iotest.ErrReader(errors.New("read to the end")))
	files, cost, err := parseTable(r, packagesIndex, 0, budget)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || files["pool/p_1_all.deb"] == ([32]byte{}) {
		t.Errorf("files %v", files)
	}
	if cost <= budget {
		t.Errorf("cost %d: a table cut short would be kept", cost)
	}
	// Garbage alone: read up to the bound and no further, not the 32 MiB
	// there are.
	garbage := &repeated{line: "x\n", n: 1 << 24}
	if _, _, err := parseTable(garbage, packagesIndex, 0, budget); err != nil {
		t.Fatal(err)
	}
	// The bound, and the byte past it that shows the text goes on.
	if read := int64(2<<24 - garbage.rest()); read != indexTextBound(budget)+1 {
		t.Errorf("read %d bytes of garbage", read)
	}
}

// A text of exactly indexTextBound bytes is read whole: only a byte past the
// bound cuts it, so its table costs what it lists and is kept.
func TestAnIndexTextOfExactlyTheBoundIsReadWhole(t *testing.T) {
	const budget = 1 << 10
	stanza := "Package: p\nFilename: pool/p_1_all.deb\nSHA256: " + hexA + "\n\n"
	filler := strings.Repeat("x", int(indexTextBound(budget))-len(stanza)-1) + "\n"
	files, cost, err := parseTable(strings.NewReader(stanza+filler), packagesIndex, 0, budget)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || cost > budget {
		t.Errorf("%d files, cost %d: a text of the bound was cut", len(files), cost)
	}
}

func table(n int) (lookupTable, int64) {
	t := lookupTable{}
	var cost int64
	for i := range n {
		p := fmt.Sprintf("pool/main/p/p%d/p%d_1_all.deb", i, i)
		t[p] = [32]byte{}
		cost += int64(len(p)) + 32
	}
	return t, cost
}

func TestLookupsEvictTheLeastRecentlyUsed(t *testing.T) {
	a, costA := table(10)
	c := newLookups(2*costA + costA/2) // room for two tables of that size
	for _, k := range []string{"a", "b", "c"} {
		if _, err := c.load(k, func() (lookupTable, int64, error) { return a, costA, nil }); err != nil {
			t.Fatal(err)
		}
		if k == "b" {
			c.get("a") // a is used again: b is now the least recently used
		}
	}
	if _, ok := c.get("b"); ok {
		t.Error("b should have been evicted")
	}
	for _, k := range []string{"a", "c"} {
		if _, ok := c.get(k); !ok {
			t.Errorf("%s was evicted", k)
		}
	}
	if c.used != 2*costA {
		t.Errorf("used %d, want %d", c.used, 2*costA)
	}
	// An error is not kept: the next load tries again.
	calls := 0
	for range 2 {
		_, _ = c.load("bad", func() (lookupTable, int64, error) { calls++; return nil, 0, fmt.Errorf("no") })
	}
	if calls != 2 {
		t.Errorf("a failed load was kept: %d calls", calls)
	}
}

// Concurrent loads of one index share one parse.
func TestLookupsShareOneLoad(t *testing.T) {
	c := newLookups(1 << 20)
	var calls atomic.Int32
	release := make(chan struct{})
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			files, err := c.load("x", func() (lookupTable, int64, error) {
				calls.Add(1)
				<-release
				tb, cost := table(3)
				return tb, cost, nil
			})
			if err != nil || len(files) != 3 {
				t.Errorf("%v %d", err, len(files))
			}
		}()
	}
	eventually(t, "the first load to start", func() bool { return calls.Load() == 1 })
	close(release)
	wg.Wait()
	if n := calls.Load(); n != 1 {
		t.Errorf("%d loads", n)
	}
}

func TestRegistryIsBounded(t *testing.T) {
	g := newRegistry()
	for i := range maxHeldSuites + 5 {
		g.note(suiteKey{repo: "ppa", upstream: "up", root: fmt.Sprintf("o%d/ppa/ubuntu/", i), suite: "noble"}, "x",
			func() (*releaseFile, error) { return &releaseFile{}, nil })
	}
	if n := len(g.suites); n != maxHeldSuites {
		t.Errorf("%d suites held", n)
	}
	if g.latest("ppa", "o0/ppa/ubuntu/", "noble") != nil {
		t.Error("the oldest suite was kept")
	}
	// The same bytes are not parsed twice.
	parses := 0
	k := suiteKey{repo: "r", upstream: "u", suite: "s"}
	for range 3 {
		g.note(k, "same", func() (*releaseFile, error) { parses++; return &releaseFile{}, nil })
	}
	if parses != 1 {
		t.Errorf("%d parses", parses)
	}
}

// A suite keeps its last two generations, newest first; the one before them
// is forgotten, and bytes of the older one noted again make it the newest
// without a parse.
func TestRegistryKeepsTwoGenerations(t *testing.T) {
	g := newRegistry()
	k := suiteKey{repo: "r", upstream: "u", suite: "s"}
	parses := 0
	note := func(sum string) *heldSuite {
		return g.note(k, sum, func() (*releaseFile, error) { parses++; return &releaseFile{}, nil })
	}
	sums := func() []string {
		var out []string
		for _, hs := range g.generations(k) {
			out = append(out, hs.sum)
		}
		return out
	}
	note("a")
	note("b")
	note("c")
	if got := sums(); !slices.Equal(got, []string{"c", "b"}) {
		t.Errorf("generations %q", got)
	}
	if hs := note("b"); hs != g.latest("r", "", "s") || parses != 3 {
		t.Errorf("b noted again: latest %q, %d parses", g.latest("r", "", "s").sum, parses)
	}
	if got := sums(); !slices.Equal(got, []string{"b", "c"}) {
		t.Errorf("generations %q", got)
	}
}

// Requests for a new generation that arrive together all parse it — the
// parse runs unlocked — and every one of them must find, once it has, the
// generation another one recorded first: noting it again would push the
// previous generation out, and with it the by-hash names of a client one
// push behind.
func TestRegistryConcurrentNotesOfOneGeneration(t *testing.T) {
	g := newRegistry()
	k := suiteKey{repo: "r", upstream: "u", suite: "s"}
	g.note(k, "g1", func() (*releaseFile, error) { return &releaseFile{}, nil })
	const n = 8
	entered, gate := make(chan struct{}), make(chan struct{})
	got := make([]*heldSuite, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got[i] = g.note(k, "g2", func() (*releaseFile, error) {
				entered <- struct{}{}
				<-gate
				return &releaseFile{}, nil
			})
		}()
	}
	for range n {
		<-entered // every note is past its first look, and parsing
	}
	close(gate)
	wg.Wait()
	var sums []string
	for _, hs := range g.generations(k) {
		sums = append(sums, hs.sum)
	}
	if !slices.Equal(sums, []string{"g2", "g1"}) {
		t.Errorf("generations %q, want [g2 g1]", sums)
	}
	for i, hs := range got {
		if hs != got[0] {
			t.Errorf("note %d returned another entry than note 0", i)
		}
	}
}

// A generation is its hash table, not the bytes it was read from: the
// InRelease and the Release of one push are one generation, and noting the
// second keeps the generation before.
func TestRegistryInReleaseAndReleaseAreOneGeneration(t *testing.T) {
	g := newRegistry()
	k := suiteKey{repo: "r", upstream: "u", suite: "s"}
	table := func(hx string) func() (*releaseFile, error) {
		return func() (*releaseFile, error) {
			return &releaseFile{SHA256: map[string]fileHash{"main/binary-amd64/Packages.xz": {Hex: hx, Size: 1}}}, nil
		}
	}
	g.note(k, "g1 InRelease", table(hexA))
	g.note(k, "g2 InRelease", table(hexB))
	g.note(k, "g2 Release", table(hexB))
	var sums []string
	for _, hs := range g.generations(k) {
		sums = append(sums, hs.sum)
	}
	if len(sums) != 2 || sums[1] != "g1 InRelease" {
		t.Errorf("generations %q: g1 was pushed out by g2's Release", sums)
	}
	if _, want, _ := g.byHashName(k, "SHA256", hexA); want != hexA {
		t.Errorf("a by-hash name of g1 is not resolved")
	}
	if _, _, p := g.byHashName(k, "SHA256", hexA); p != "main/binary-amd64/Packages.xz" {
		t.Errorf("g1's table is not held: %q", p)
	}
}
