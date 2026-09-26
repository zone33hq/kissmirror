package apk

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/store"
)

// A package file listed in the index served is fetched once, verified
// through that index (apk spec §4.4, §4.5), stored under its path with the
// verifier's name, and served from the store after.
func TestPackageVerifiedAndStored(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	u.publish(t, g1())
	g.update(g1())
	p, body := file(g1(), helloR0), string(helloR0.build(t).bytes)

	g.want(p, http.StatusOK, body, cache.Miss)
	g.want(p, http.StatusOK, body, cache.Hit)
	if n := u.hitsOf(p); n != 1 {
		t.Errorf("the upstream was asked %d times", n)
	}
	m := g.meta("up", p)
	if m.Verified != "apk" || m.Name != "km-hello" || m.Size != int64(len(body)) || m.ContentType != "application/octet-stream" {
		t.Errorf("sidecar: verified %q, name %q, size %d, type %q", m.Verified, m.Name, m.Size, m.ContentType)
	}
	// HEAD of a hit, and a range, as for every file the store holds.
	resp, got := g.do(http.MethodHead, p)
	if resp.StatusCode != http.StatusOK || got != "" || resp.ContentLength != int64(len(body)) {
		t.Errorf("HEAD: %d, %d bytes", resp.StatusCode, resp.ContentLength)
	}
	resp, got = g.do(http.MethodGet, p, "Range", "bytes=0-1")
	if resp.StatusCode != http.StatusPartialContent || got != body[:2] {
		t.Errorf("range: %d %q", resp.StatusCode, got)
	}
}

// The fill of an index commits after its last byte went to the client, and
// apk asks for the packages as soon as it has read the index: a package
// asked for while the index it is listed in is still being stored waits for
// that store and is verified through it, rather than proxied, and the
// directory keeps its generation (apk spec §4.4). The e2e tamper check met
// it with a store that syncs to disk, which takes milliseconds.
func TestPackageWhileItsIndexIsStored(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	u.publish(t, g1())
	release := u.stall(indexPath(mainDir))
	defer release()
	indexDone := make(chan int, 1)
	go func() {
		resp, _ := g.get(indexPath(mainDir))
		indexDone <- resp.StatusCode
	}()
	id := g.id("up", indexPath(mainDir))
	eventually(t, "the index's fill", func() bool {
		return g.eng.Status().Repos[0].DownloadsInFlight == 1
	})
	// The index's handler marked the directory served before the serve: the
	// client may hold the whole index before the handler returns.

	p, body := file(g1(), helloR0), string(helloR0.build(t).bytes)
	pkgDone := make(chan *http.Response, 1)
	go func() {
		resp, _ := g.get(p)
		pkgDone <- resp
	}()
	select {
	case resp := <-pkgDone:
		t.Fatalf("the package was answered (%s) before its index was stored", resp.Header.Get(cache.CacheHeader))
	case <-time.After(100 * time.Millisecond):
	}
	release()
	if code := <-indexDone; code != http.StatusOK {
		t.Fatalf("the index: %d", code)
	}
	if resp := <-pkgDone; resp.StatusCode != http.StatusOK || resp.Header.Get(cache.CacheHeader) != string(cache.Miss) {
		t.Fatalf("the package: %d %s, want a verified miss", resp.StatusCode, resp.Header.Get(cache.CacheHeader))
	}
	g.settle()
	if !g.held("up", p) || !g.held("up", id.Key) {
		t.Fatal("the package or its index is not stored")
	}
	g.want(p, http.StatusOK, body, cache.Hit)
	if n := len(g.generations("up", mainDir)); n != 1 {
		t.Errorf("%d generations noted, want 1", n)
	}
}

// A package request that leaves while it waits for its index's fill (apk
// timed out, the user pressed ^C) is not a missing index: the directory
// keeps its mark, and the next package is verified through the index once
// stored (apk spec §4.4 step 2).
func TestPackageLeavesWhileItsIndexIsStored(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	u.publish(t, g1())
	release := u.stall(indexPath(mainDir))
	defer release()
	indexDone := make(chan int, 1)
	go func() {
		resp, _ := g.get(indexPath(mainDir))
		indexDone <- resp.StatusCode
	}()
	eventually(t, "the index's fill", func() bool {
		return g.eng.Status().Repos[0].DownloadsInFlight == 1
	})
	k := genKey{repo: "alpine", upstream: "up", dir: mainDir}
	h := &repoHandler{f: g.fmt, repo: g.repo}
	cctx, cancel := context.WithCancel(ctx)
	done := make(chan bool, 1)
	go func() {
		_, ok := h.lookup(cctx, classify(file(g1(), helloR0)))
		done <- ok
	}()
	time.Sleep(50 * time.Millisecond) // the lookup waits in Settle
	cancel()
	if <-done {
		t.Fatal("a lookup that left found a match")
	}
	if !g.fmt.gens.known(k) {
		t.Fatal("a lookup that left dropped the directory")
	}
	release()
	if code := <-indexDone; code != http.StatusOK {
		t.Fatalf("the index: %d", code)
	}
	g.want(file(g1(), helloR0), http.StatusOK, string(helloR0.build(t).bytes), cache.Miss)
}

// The index's fill may commit and end between a lookup's look at the store
// and its Settle, which then has nothing to wait for: the lookup looks at
// the store again, finds the copy, and the package is verified through it
// (apk spec §4.4).
func TestIndexCommittedBeforeSettle(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	u.publish(t, g1())
	release := u.stall(indexPath(mainDir))
	defer release()
	indexDone := make(chan int, 1)
	go func() {
		resp, _ := g.get(indexPath(mainDir))
		indexDone <- resp.StatusCode
	}()
	eventually(t, "the index's fill", func() bool {
		return g.eng.Status().Repos[0].DownloadsInFlight == 1
	})
	id := g.id("up", indexPath(mainDir))
	g.hooks.mu.Lock()
	g.hooks.onMiss = func(missed store.ID) {
		if missed != id {
			t.Errorf("the lookup missed %v first", missed)
		}
		release()
		eventually(t, "the index's fill to end", func() bool {
			return g.eng.Status().Repos[0].DownloadsInFlight == 0
		})
	}
	g.hooks.mu.Unlock()
	h := &repoHandler{f: g.fmt, repo: g.repo}
	m, ok := h.lookup(context.WithValue(ctx, hookKey{}, true), classify(file(g1(), helloR0)))
	if !ok || m.e.name != "km-hello" {
		t.Fatalf("the lookup found no match: %+v", m)
	}
	if !g.fmt.gens.known(genKey{repo: "alpine", upstream: "up", dir: mainDir}) {
		t.Error("the directory was dropped")
	}
	if code := <-indexDone; code != http.StatusOK {
		t.Fatalf("the index: %d", code)
	}
}

// A package file altered upstream fails the verifier: 502, nothing stored,
// the mismatch counted and recorded as for every format (apk spec §4.4 step
// 4, acceptance 2), and the good copy, once fetched, keeps serving.
func TestPackageMismatch(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	u.publish(t, g1())
	g.update(g1())
	good := helloR0.build(t).bytes
	tampered := bytes.Clone(good)
	tampered[len(tampered)-20] ^= 0x01 // a data byte flipped, the size kept
	p := file(g1(), helloR0)
	u.put(p, string(tampered))

	if !g.refused(p) {
		t.Fatal("a tampered package was served whole")
	}
	if g.held("up", p) {
		t.Error("a tampered package was stored")
	}
	// The client's transport may send a GET again when the first attempt
	// was refused before any answer: each attempt is a fill of its own.
	if got := g.metric(`kissmirror_hash_mismatch_total{repo="alpine",upstream="up"}`); len(got) != 1 || strings.HasSuffix(got[0], " 0") {
		t.Errorf("mismatch counter: %v", got)
	}
	if ev := g.eventsWith("hash mismatch on " + p); len(ev) == 0 || !strings.Contains(ev[0], "datahash") {
		t.Errorf("events: %v", ev)
	}
	u.put(p, string(good))
	g.want(p, http.StatusOK, string(good), cache.Miss)
	u.put(p, string(tampered))
	g.want(p, http.StatusOK, string(good), cache.Hit)
}

// The generations served are candidates newest first (apk spec §4.4 step
// 1): an entry of the newest one is the one used, and a file only an older
// generation lists is still found through its table, which a lookup read
// while that generation was the stored one: an older generation is a
// source only while its table is in the LRU (TestGenerationGoneUnread).
func TestGenerations(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()

	// g1 lists km-data with a wrong checksum; g2 lists it right. Newest
	// first means the fetch is verified against g2's entry.
	bad := dataPkg
	bad.body = "not the published bytes"
	d1 := g1()
	u.publish(t, d1)
	u.put(indexPath(mainDir), string(apkindex(t, indexOpts{sig: "RSA"}, helloR0, bad)))
	g.update(d1)
	// A package lookup of the day, for a file g1 does not list, reads g1's
	// table into the LRU.
	g.generations("up", mainDir)

	g.clock.advance(6 * time.Minute)
	u.publish(t, g2()) // adds -r1, drops -r0 from the index; the -r0 file stays
	g.update(g2())

	g.want(file(g2(), dataPkg), http.StatusOK, string(dataPkg.build(t).bytes), cache.Miss)
	g.want(file(g2(), helloR1), http.StatusOK, string(helloR1.build(t).bytes), cache.Miss)
	// km-hello -r0 is in g1 only: a client that ran apk update before the
	// push still installs it, cached.
	g.want(file(g1(), helloR0), http.StatusOK, string(helloR0.build(t).bytes), cache.Miss)
	if !g.held("up", file(g1(), helloR0)) {
		t.Error("a package of the older generation was not stored")
	}
	if got := g.generations("up", mainDir); len(got) != 2 {
		t.Errorf("generations %v", got)
	}
}

// A generation replaced in the store before any lookup read it cannot be
// read any more (apk spec §4.4): the format keeps the tables it read, not
// the older indexes' bytes, and does not parse each generation as it is
// served. It is forgotten, and a file only it lists is proxied, uncached.
func TestGenerationGoneUnread(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	u.publish(t, g1())
	g.update(g1())
	g.clock.advance(6 * time.Minute)
	u.publish(t, g2())
	g.update(g2())
	g.want(file(g1(), helloR0), http.StatusOK, string(helloR0.build(t).bytes), cache.Passthrough)
	if g.held("up", file(g1(), helloR0)) {
		t.Error("stored without an index to verify it through")
	}
	if got := g.generations("up", mainDir); len(got) != 1 {
		t.Errorf("generations %v", got)
	}
}

// The upstream of the index that lists a file is the one it is fetched
// from (apk spec §4.4 step 3), over the upstreams in order: an index the
// first upstream does not have is served by the next, and so are the files
// it lists.
func TestUpstreamOfTheListingIndex(t *testing.T) {
	g := newRig(t, rigOptions{upstreams: []string{"a", "b"}})
	a, b := g.up("a"), g.up("b")
	arm := g1()
	arm.dir = "v3.24/main/aarch64"
	a.publish(t, arm)
	b.publish(t, g1())
	g.update(g1()) // a answers 404, b serves it
	g.update(arm)  // a serves it
	// The mark made before the serve is taken back for the upstream that did
	// not serve the index.
	if g.fmt.gens.known(genKey{repo: "alpine", upstream: "a", dir: mainDir}) || !g.fmt.gens.known(genKey{repo: "alpine", upstream: "b", dir: mainDir}) {
		t.Error("the directory is marked under the wrong upstream")
	}
	h := &repoHandler{f: g.fmt, repo: g.repo}
	for _, c := range []struct {
		d  repoDir
		up *fakeUpstream
		n  string
	}{{g1(), b, "b"}, {arm, a, "a"}} {
		p := file(c.d, helloR0)
		m, ok := h.lookup(ctx, classify(p))
		if !ok || m.up.Name != c.n || m.url != c.up.URL+c.up.base+p {
			t.Fatalf("%s: %v, %+v", p, ok, m)
		}
		g.want(p, http.StatusOK, string(helloR0.build(t).bytes), cache.Miss)
		if !g.held(c.n, p) {
			t.Errorf("%s is not stored under %s: %v", p, c.n, g.keys())
		}
	}
	if a.hitsOf(file(g1(), helloR0)) != 0 || b.hitsOf(file(arm, helloR0)) != 0 {
		t.Error("an upstream was asked for a file its index does not list")
	}
}

// A mark made before an index's serve is taken back when another upstream
// served it, even when a lookup meanwhile noted a generation under the mark
// (apk spec §4.2): a copy the store kept for the first upstream from before
// a restart is not a lookup source for an index the second one served.
func TestMarkTakenBackAfterALookup(t *testing.T) {
	g := newRig(t, rigOptions{upstreams: []string{"a", "b"}})
	a, b := g.up("a"), g.up("b")
	old := a.publish(t, g1())
	g.update(g1())
	g.restart()
	a.remove(indexPath(mainDir)) // a answers 404 now, b serves the index
	b.publish(t, g2())
	g.clock.advance(10 * time.Minute)
	release := a.hold(indexPath(mainDir))
	defer release()
	done := make(chan int, 1)
	go func() {
		resp, _ := g.get(indexPath(mainDir))
		done <- resp.StatusCode
	}()
	eventually(t, "the revalidation of a's copy", func() bool { return a.hitsOf(indexPath(mainDir)) == 2 })
	// A package lookup inside the serve finds both upstreams marked, and
	// notes the copy the store still holds for a.
	h := &repoHandler{f: g.fmt, repo: g.repo}
	h.lookup(ctx, classify(file(g1(), helloR0)))
	if !slices.Contains(g.fmt.gens.of(genKey{repo: "alpine", upstream: "a", dir: mainDir}), sum(old)) {
		t.Fatal("the lookup did not note a's stored copy")
	}
	release()
	code := <-done
	if out := g.recorded(indexPath(mainDir)); code != http.StatusOK || out[len(out)-1].Upstream != "b" {
		t.Fatalf("the index: %d %v", code, out)
	}
	if g.fmt.gens.known(genKey{repo: "alpine", upstream: "a", dir: mainDir}) {
		t.Error("a is still a lookup source of an index b served")
	}
	if got := g.fmt.gens.inDir(mainDir); slices.Contains(got, sum(old)) {
		t.Errorf("the directory's generations hold a's stale copy: %v", got)
	}
}

// A mark made before an index's serve never evicts a directory the
// registry knows (apk spec §4.2): with the registry full, requests for
// indexes that do not exist (each answered 404) leave every directory
// known, and an index actually served is noted after its serve, as before.
func TestMarkNeverEvicts(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	u.publish(t, g1())
	for i := range maxDirs {
		g.fmt.gens.note(genKey{repo: "alpine", upstream: "up", dir: fmt.Sprintf("v3.%d/community/x86_64", i)}, fmt.Sprint(i))
	}
	for i := range 10 {
		g.want(indexPath(fmt.Sprintf("made-up/%d", i)), http.StatusNotFound, "", "")
	}
	for i := range maxDirs {
		if !g.fmt.gens.known(genKey{repo: "alpine", upstream: "up", dir: fmt.Sprintf("v3.%d/community/x86_64", i)}) {
			t.Fatalf("v3.%d/community/x86_64 was forgotten for an index that does not exist", i)
		}
	}
	g.update(g1())
	if !g.fmt.gens.known(genKey{repo: "alpine", upstream: "up", dir: mainDir}) || len(g.fmt.gens.dirs) != maxDirs {
		t.Errorf("an index served with the registry full: known %v, %d entries",
			g.fmt.gens.known(genKey{repo: "alpine", upstream: "up", dir: mainDir}), len(g.fmt.gens.dirs))
	}
}

// A file no index the mirror served lists is proxied from the first
// upstream, not stored, with one event per repo per start naming the first
// such file seen (apk spec §4.4 step 5): a client whose index did not come
// through the mirror, or one from before a start.
func TestUnlistedProxied(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	extra := pkg{name: "km-extra", version: "1-r0", arch: "x86_64", body: "extra"}
	d := g1()
	d.unlisted = []pkg{extra}
	u.publish(t, d)
	p := file(d, helloR0)

	// Before any apk update through the mirror: the first unlisted file, so
	// it is the one the event names.
	g.want(p, http.StatusOK, string(helloR0.build(t).bytes), cache.Passthrough)
	g.update(d)
	// Not in the index.
	for range 2 {
		g.want(file(d, extra), http.StatusOK, string(extra.build(t).bytes), cache.Passthrough)
	}
	if g.held("up", file(d, extra)) {
		t.Error("an unlisted file was stored")
	}
	if ev := g.eventsWith(p + " is listed in no index"); len(ev) != 1 {
		t.Errorf("events: %v", ev)
	}
	// After a restart, the registry is empty until the next apk update:
	// a miss is proxied, a hit served as ever.
	g.want(p, http.StatusOK, "", cache.Miss)
	g.restart()
	g.want(p, http.StatusOK, "", cache.Hit)
	g.want(file(d, dataPkg), http.StatusOK, "", cache.Passthrough)
	g.update(d)
	g.want(file(d, dataPkg), http.StatusOK, "", cache.Miss)
}

// Two unlisted files of the same repo raise one event, naming the first
// path seen (apk spec §4.4 step 5, apt's handler.go matches this shape):
// the events ring holds 50 (internal/metrics/events.go), and a client that
// asks for many unlisted paths in a row (an image with a baked index, or
// made-up names) must not flush the operator's history of it, hash
// mismatch warnings included.
func TestUnlistedEventOncePerRepo(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	first := pkg{name: "km-extra", version: "1-r0", arch: "x86_64", body: "extra"}
	second := pkg{name: "km-extra2", version: "1-r0", arch: "x86_64", body: "extra2"}
	d := g1()
	d.unlisted = []pkg{first, second}
	u.publish(t, d)
	g.update(d)

	g.want(file(d, first), http.StatusOK, string(first.build(t).bytes), cache.Passthrough)
	g.want(file(d, second), http.StatusOK, string(second.build(t).bytes), cache.Passthrough)

	ev := g.eventsWith("is listed in no index")
	if len(ev) != 1 {
		t.Fatalf("events: %v", ev)
	}
	if !strings.Contains(ev[0], file(d, first)) {
		t.Errorf("event does not name the first path seen: %q", ev[0])
	}
}

// An entry with no usable checksum is kept out of the table (apk spec
// §4.3): its file is proxied, with one event per repo and index generation.
func TestUnusableEntryProxied(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	u.publish(t, g1())
	legacy := pkg{name: "km-legacy", version: "0.1-r0", arch: "x86_64", body: "legacy"}
	u.put(mainDir+"/"+legacy.file(), string(legacy.build(t).bytes))
	extra := fmt.Sprintf("C:d41d8cd98f00b204e9800998ecf8427e\nP:km-legacy\nV:0.1-r0\nA:x86_64\nS:%d\n\n", len(legacy.build(t).bytes))
	u.put(indexPath(mainDir), string(apkindex(t, indexOpts{sig: "RSA", extra: extra}, helloR0, dataPkg)))
	g.update(g1())
	for range 2 {
		g.want(mainDir+"/"+legacy.file(), http.StatusOK, string(legacy.build(t).bytes), cache.Passthrough)
	}
	g.want(file(g1(), helloR0), http.StatusOK, "", cache.Miss)
	if ev := g.eventsWith("lists 1 packages with no size or no Q1"); len(ev) != 1 {
		t.Errorf("events: %v", ev)
	}
}

// An index the store no longer holds (evicted by cleanup, purged) is
// dropped as a candidate (apk spec §4.4 step 2): the files it listed are
// proxied until a client runs apk update again.
func TestIndexEvictedDropped(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	u.publish(t, g1())
	g.update(g1())
	g.want(file(g1(), dataPkg), http.StatusOK, "", cache.Miss) // the table is in the LRU
	if err := g.eng.Delete(ctx, g.id("up", indexPath(mainDir))); err != nil {
		t.Fatal(err)
	}
	g.want(file(g1(), helloR0), http.StatusOK, "", cache.Passthrough)
	if g.fmt.gens.known(genKey{repo: "alpine", upstream: "up", dir: mainDir}) {
		t.Error("the index is still a candidate")
	}
	g.update(g1())
	g.want(file(g1(), helloR0), http.StatusOK, "", cache.Miss)
}

// The LRU is bounded by apk.index_cache (apk spec §4.4 step 2): past it,
// the table used longest ago goes, and a table larger than the whole bound
// is used and not kept.
func TestLookupLRU(t *testing.T) {
	one := int64(0)
	{
		_, cost, _, err := parseIndex(bytes.NewReader(apkindex(t, indexOpts{sig: "RSA"}, helloR0, dataPkg)), 64, 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		one = cost
	}
	g := newRig(t, rigOptions{indexCache: config.Size(one + one/2)})
	u := g.up()
	d1, d2 := g1(), g1()
	d2.dir = "v3.24/main/aarch64"
	for i := range d2.pkgs {
		d2.pkgs[i].arch, d2.pkgs[i].body = "aarch64", d2.pkgs[i].body+" arm"
	}
	s1, s2 := sum(u.publish(t, d1)), sum(u.publish(t, d2))
	g.update(d1)
	g.update(d2)
	g.want(file(d1, helloR0), http.StatusOK, "", cache.Miss)
	if _, ok := g.fmt.lookups.peek(s1); !ok {
		t.Fatal("the first table is not held")
	}
	g.want(file(d2, helloR0), http.StatusOK, "", cache.Miss)
	if _, ok := g.fmt.lookups.peek(s1); ok {
		t.Error("the table used longest ago is still held past the bound")
	}
	if _, ok := g.fmt.lookups.peek(s2); !ok {
		t.Error("the newest table is not held")
	}
	// Evicted from the LRU, a table is read again from the store.
	g.want(file(d1, dataPkg), http.StatusOK, "", cache.Miss)

	small := newRig(t, rigOptions{indexCache: config.Size(one / 2)})
	s := sum(small.up().publish(t, d1))
	small.update(d1)
	small.want(file(d1, helloR0), http.StatusOK, "", cache.Miss)
	if _, ok := small.fmt.lookups.peek(s); ok {
		t.Error("a table larger than the whole LRU is kept")
	}
}

// An index that does not parse is remembered by its sha256 (apk spec §4.3):
// each package miss of its directory is proxied without inflating it again.
// A failure that is not the bytes' (a store that could not read the copy)
// is not remembered.
func TestUnreadableIndexRemembered(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	u.publish(t, g1())
	// A signed index with no APKINDEX member.
	idx := string(gz(t, tarStream(t, tarFile{".SIGN.RSA.km-test.rsa.pub", "sig"}))) + string(gz(t, tarStream(t, tarFile{"DESCRIPTION", "km-test"})))
	u.put(indexPath(mainDir), idx)
	g.update(g1())
	var loads int
	h := &repoHandler{f: g.fmt, repo: g.repo}
	for range 3 {
		_, err := g.fmt.lookups.load(ctx, sum(idx), func() (table, int64, error) {
			loads++
			return h.readIndex(ctx, g.repo.Upstreams[0], mainDir, sum(idx))
		})
		if !errors.Is(err, errNoAPKINDEX) {
			t.Fatalf("load: %v", err)
		}
	}
	if loads != 1 {
		t.Errorf("an unreadable index was parsed %d times", loads)
	}
	for range 2 {
		g.want(file(g1(), helloR0), http.StatusOK, "", cache.Passthrough)
	}
	if ev := g.eventsWith("could not be read for package lookups"); len(ev) != 1 {
		t.Errorf("events: %v", ev)
	}

	loads = 0
	for range 2 {
		g.fmt.lookups.load(ctx, "other", func() (table, int64, error) {
			loads++
			return nil, 0, errors.New("the store failed")
		})
	}
	if loads != 2 {
		t.Errorf("a failure of the store was remembered: %d loads", loads)
	}
	for i := range maxUnreadable + 1 {
		g.fmt.lookups.load(ctx, fmt.Sprint(i), func() (table, int64, error) { return nil, 0, unreadable{errNoAPKINDEX} })
	}
	if n := len(g.fmt.lookups.unreadable); n == 0 || n > maxUnreadable {
		t.Errorf("%d unreadable indexes remembered", n)
	}
}

// A store that fails to read an index's copy partway is not an index whose
// bytes do not parse (apk spec §4.3): the failure is not remembered, and a
// later lookup reads the copy again, and finds its packages.
func TestStoreReadFailureNotRemembered(t *testing.T) {
	g := newRig(t, rigOptions{})
	idx := g.up().publish(t, g1())
	g.update(g1())
	g.hooks.fail(indexPath(mainDir), true)
	var loads int
	h := &repoHandler{f: g.fmt, repo: g.repo}
	load := func() (table, error) {
		return g.fmt.lookups.load(ctx, sum(idx), func() (table, int64, error) {
			loads++
			return h.readIndex(ctx, g.repo.Upstreams[0], mainDir, sum(idx))
		})
	}
	for range 2 {
		_, err := load()
		if !errors.Is(err, errEIO) || errors.As(err, new(unreadable)) {
			t.Fatalf("load: %v, want the store's failure", err)
		}
	}
	if loads != 2 || len(g.fmt.lookups.unreadable) != 0 {
		t.Fatalf("a failure of the store was remembered: %d loads, %d unreadable", loads, len(g.fmt.lookups.unreadable))
	}
	g.hooks.fail(indexPath(mainDir), false)
	if t1, err := load(); err != nil || len(t1) != len(g1().pkgs) {
		t.Fatalf("the copy read again: %d entries, %v", len(t1), err)
	}
	g.want(file(g1(), helloR0), http.StatusOK, string(helloR0.build(t).bytes), cache.Miss)
}

// An apk repo with several upstreams follows raw's rule for its index (apk
// spec §5.3): an upstream whose names match the path is asked alone; a
// package file follows the upstream whose index listed it, and is listed
// in the store under its path, which the engine's pin check matches.
func TestPinnedUpstream(t *testing.T) {
	g := newRig(t, rigOptions{upstreams: []string{"company", "up"}, names: map[string][]string{"company": {"v3.24/acme/*"}}})
	acme := repoDir{dir: "v3.24/acme/x86_64", sig: "RSA", pkgs: []pkg{{name: "acme-tool", version: "3-r0", arch: "x86_64", body: "acme"}}}
	g.up("company").publish(t, acme)
	g.up("up").publish(t, g1())
	g.update(acme)
	g.update(g1())
	if g.up("up").hitsOf(indexPath(acme.dir)) != 0 || g.up("company").hitsOf(indexPath(mainDir)) != 0 {
		t.Error("an index was asked of the wrong upstream")
	}
	p := file(acme, acme.pkgs[0])
	g.want(p, http.StatusOK, string(acme.pkgs[0].build(t).bytes), cache.Miss)
	g.want(p, http.StatusOK, "", cache.Hit)
	if m := g.meta("company", p); m.Verified != "apk" || m.Name != p {
		t.Errorf("sidecar: verified %q, name %q", m.Verified, m.Name)
	}
	g.want(file(g1(), helloR0), http.StatusOK, "", cache.Miss)
	if m := g.meta("up", file(g1(), helloR0)); m.Name != "km-hello" {
		t.Errorf("an open upstream's package: name %q", m.Name)
	}
}

// A lookup never re-creates a registry entry that serveIndex took back: the
// lookup checks known, opens the store, and notes the generation, but if
// unmark runs between the check and the note (the serve came from another
// upstream), the note must not re-create the entry as confirmed.
func TestNoteAfterUnmarkDoesNotResurrect(t *testing.T) {
	g := newRegistry()
	a := genKey{repo: "alpine", upstream: "a", dir: "d"}
	if !g.mark(a) {
		t.Fatal("mark")
	}
	l, ok := g.entry(a)
	if !ok {
		t.Fatal("entry after mark")
	}
	g.unmark(a)
	// lookup's conditional note: the entry was unmarked, so it should not be re-created
	if g.noteIf(a, l, "stale") {
		t.Error("note re-created an unmarked entry")
	}
	if g.known(a) {
		t.Error("the entry is still known after a failed noteIf")
	}
	if got := g.of(a); len(got) != 0 {
		t.Errorf("generations still exist: %v", got)
	}
	// mark should work again after the unmark
	if !g.mark(a) {
		t.Error("mark failed after unmark+failed note")
	}
}

// A lookup's conditional drop leaves a new entry that noteServed created: the
// lookup took an older identity before the store was accessed, so a drop with
// that identity does nothing when the entry has been re-created.
func TestDropAfterNoteServedLeavesNewEntry(t *testing.T) {
	g := newRegistry()
	a := genKey{repo: "alpine", upstream: "a", dir: "d"}
	if !g.mark(a) {
		t.Fatal("mark")
	}
	oldL, ok := g.entry(a)
	if !ok {
		t.Fatal("entry after mark")
	}
	g.unmark(a)      // remove the entry (marks becomes 0)
	g.served(a)      // re-create the entry and confirm it
	g.note(a, "new") // add a generation to the re-created entry
	// lookup's conditional drop with the old identity: the entry was re-created,
	// so g.dirs[a] != oldL, and dropIf should not drop it
	g.dropIf(a, oldL)
	if !g.known(a) {
		t.Error("the entry was dropped despite being re-created")
	}
	if got := g.of(a); len(got) == 0 {
		t.Error("generations were lost")
	}
}

// An index larger than apk.index_cache is remembered as oversize, so a later
// lookup is not a miss that re-inflates it.
func TestOversizeIndexRemembered(t *testing.T) {
	c := newLookups(100)
	sum := "large"
	ctx := context.Background()
	// Load an index larger than the cache: it should be remembered as oversize
	_, err := c.load(ctx, sum, func() (table, int64, error) {
		return nil, 1000, nil // size > max
	})
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if err := c.oversize[sum]; err == nil {
		t.Error("oversize index was not remembered")
	}
	// Load again: should hit the oversize map without calling fn
	calls := 0
	_, err = c.load(ctx, sum, func() (table, int64, error) {
		calls++
		return nil, 1000, nil
	})
	if calls != 0 {
		t.Errorf("fn was called %d times for oversize index", calls)
	}
	if !errors.As(err, new(unreadable)) {
		t.Errorf("expected unreadable error, got %v", err)
	}
}

// A load waiter that leaves via context cancellation stops waiting: its
// context error is returned, and the shared load continues for other waiters.
func TestLoadWaiterLeavesWithContext(t *testing.T) {
	c := newLookups(1 << 20)
	sum := "slow"
	startSignal := make(chan struct{})
	doneSignal := make(chan struct{})
	// Start a load that will block the waiter
	go func() {
		c.load(context.Background(), sum, func() (table, int64, error) {
			close(startSignal)
			<-doneSignal
			return table{"k": entry{name: "pkg"}}, 100, nil
		})
	}()
	<-startSignal
	// Try to load with a cancelled context
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := c.load(ctx, sum, func() (table, int64, error) {
		t.Fatal("fn should not be called for a waiter")
		return nil, 0, nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("expected context.Canceled, got %v", err)
	}
	// The shared load finishes
	close(doneSignal)
	// Another waiter gets the result
	bgCtx := context.Background()
	t1, err := c.load(bgCtx, sum, func() (table, int64, error) {
		t.Fatal("fn should not be called")
		return nil, 0, nil
	})
	if err != nil || len(t1) == 0 {
		t.Errorf("shared load failed: %v, %v", err, t1)
	}
}
