package rpm

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/cache"
	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/store"
)

// A package file listed in the primary index of a served repomd.xml is
// fetched once, verified against its checksum (rpm spec §4.4), stored under
// its path, and served from the store after, with HEAD and ranges.
func TestPackageVerifiedAndStored(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	b := u.publish(t, g1())
	g.makecache(g1(), b)
	p := pkgPath(g1(), helloR1)

	g.want(p, http.StatusOK, helloR1.body, cache.Miss)
	g.want(p, http.StatusOK, helloR1.body, cache.Hit)
	if n := u.hitsOf(p); n != 1 {
		t.Errorf("the upstream was asked %d times", n)
	}
	m := g.meta("up", p)
	if m.Verified != "sha256" || m.Name != "km-hello" || m.Size != int64(len(helloR1.body)) || m.ContentType != "application/x-rpm" {
		t.Errorf("sidecar: verified %q, name %q, size %d, type %q", m.Verified, m.Name, m.Size, m.ContentType)
	}
	resp, got := g.do(http.MethodHead, p)
	if resp.StatusCode != http.StatusOK || got != "" || resp.ContentLength != int64(len(helloR1.body)) {
		t.Errorf("HEAD: %d, %d bytes", resp.StatusCode, resp.ContentLength)
	}
	resp, got = g.do(http.MethodGet, p, "Range", "bytes=0-1")
	if resp.StatusCode != http.StatusPartialContent || got != helloR1.body[:2] {
		t.Errorf("range: %d %q", resp.StatusCode, got)
	}
}

// Every compression the presets use for their primary index (rpm spec
// §4.4 step 2), and a source package.
func TestPackageThroughEveryCompression(t *testing.T) {
	src := rpmPkg{name: "km-hello", version: "1.0", release: "1.el9", arch: "src", body: "source"}
	for _, how := range []string{"gz", "xz", "zst"} {
		g := newRig(t, rigOptions{})
		d := g1()
		d.comp, d.pkgs = how, append(d.pkgs, src)
		b := g.up().publish(t, d)
		g.makecache(d, b)
		for _, p := range []rpmPkg{helloR1, src} {
			g.want(pkgPath(d, p), http.StatusOK, p.body, cache.Miss)
		}
	}
}

// dnf asks for the primary index right after repomd.xml, whose fill
// commits after its last byte went to the client: the index's lookup waits
// for that fill and resolves the index through it, rather than proxy it
// (rpm spec §4.4 step 4, apk spec §12).
func TestIndexWhileItsRepomdIsStored(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	b := u.publish(t, g1())
	release := u.stall(baseOS + repomdRel)
	defer release()
	done := make(chan int, 1)
	go func() {
		resp, _ := g.get(baseOS + repomdRel)
		done <- resp.StatusCode
	}()
	eventually(t, "the repomd.xml fill", func() bool { return g.eng.Status().Repos[0].DownloadsInFlight == 1 })
	idx := make(chan *http.Response, 1)
	go func() {
		resp, _ := g.get(b.primary)
		idx <- resp
	}()
	select {
	case resp := <-idx:
		t.Fatalf("the index was answered (%s) before its repomd.xml was stored", resp.Header.Get(cache.CacheHeader))
	case <-time.After(100 * time.Millisecond):
	}
	release()
	if code := <-done; code != http.StatusOK {
		t.Fatalf("repomd.xml: %d", code)
	}
	if resp := <-idx; resp.StatusCode != http.StatusOK || resp.Header.Get(cache.CacheHeader) != string(cache.Miss) {
		t.Fatalf("the index: %d %s, want a verified miss", resp.StatusCode, resp.Header.Get(cache.CacheHeader))
	}
}

// After a push, the revalidation of repomd.xml fills the new generation over
// the copy the store holds, and commits after its last byte went to dnf,
// which asks for the new primary index at once: the index's lookup waits for
// that fill too, rather than read the old copy, which does not list the new
// index, and proxy it (rpm spec §4.3; the client matrix's rpm-push row met
// it as an index fetched twice).
func TestIndexWhileItsRepomdIsRevalidated(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	b1 := u.publish(t, g1())
	g.makecache(g1(), b1)
	g.clock.advance(6 * time.Minute)
	b2 := u.publish(t, g2())
	release := u.stall(baseOS + repomdRel)
	defer release()
	done := make(chan int, 1)
	go func() {
		resp, _ := g.get(baseOS + repomdRel)
		done <- resp.StatusCode
	}()
	eventually(t, "the repomd.xml fill", func() bool { return g.eng.Status().Repos[0].DownloadsInFlight == 1 })
	h := &repoHandler{f: g.fmt, repo: g.repo}
	type found struct {
		e  dataEntry
		ok bool
	}
	got := make(chan found, 1)
	go func() {
		_, e, ok := h.indexEntry(ctx, classify(b2.primary))
		got <- found{e, ok}
	}()
	select {
	case f := <-got:
		t.Fatalf("the index was looked up (%v) before the new repomd.xml was stored", f.ok)
	case <-time.After(100 * time.Millisecond):
	}
	release()
	if code := <-done; code != http.StatusOK {
		t.Fatalf("repomd.xml: %d", code)
	}
	if f := <-got; !f.ok || f.e.sum.hex != b2.primarySum {
		t.Fatalf("the new primary index was not found: %v %+v", f.ok, f.e)
	}
	g.want(b2.primary, http.StatusOK, b2.primaryBody, cache.Miss)
	if n := u.hitsOf(b2.primary); n != 1 {
		t.Errorf("the new primary index was fetched %d times", n)
	}
}

// A lookup that leaves while it waits for repomd.xml's fill is not a
// missing repomd.xml: the root keeps its mark (rpm spec §4.4 step 4).
func TestLookupLeavesWhileRepomdIsStored(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	u.publish(t, g1())
	release := u.stall(baseOS + repomdRel)
	defer release()
	done := make(chan int, 1)
	go func() {
		resp, _ := g.get(baseOS + repomdRel)
		done <- resp.StatusCode
	}()
	eventually(t, "the repomd.xml fill", func() bool { return g.eng.Status().Repos[0].DownloadsInFlight == 1 })
	h := &repoHandler{f: g.fmt, repo: g.repo}
	cctx, cancel := context.WithCancel(ctx)
	found := make(chan bool, 1)
	settled := make(chan struct{}, 1)
	old := testHookSettleWait
	// The send is non-blocking (final review M6): if storedRepomd enters
	// Settle more than once before the test reads, a full channel must
	// never hang the lookup goroutine, for example through readRepomd's
	// uncancelable context in the out-of-root scan.
	testHookSettleWait = func(root string) {
		select {
		case settled <- struct{}{}:
		default:
		}
	}
	defer func() { testHookSettleWait = old }()
	go func() {
		_, ok := h.lookup(cctx, classify(pkgPath(g1(), helloR1)))
		found <- ok
	}()
	eventually(t, "the lookup to enter Settle", func() bool {
		select {
		case <-settled:
			return true
		default:
			return false
		}
	})
	cancel()
	if <-found {
		t.Fatal("a lookup that left found a match")
	}
	if !g.fmt.gens.known(genKey{repo: "rocky", upstream: "up", root: baseOS}) {
		t.Fatal("a lookup that left dropped the root")
	}
	release()
	<-done
	g.want(pkgPath(g1(), helloR1), http.StatusOK, helloR1.body, cache.Miss)
}

// repomd.xml's fill may commit and end between a lookup's look at the store
// and its Settle, which then has nothing to wait for: the lookup looks at
// the store again and finds the copy (apk spec §12).
func TestRepomdCommittedBeforeSettle(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	b := u.publish(t, g1())
	release := u.stall(baseOS + repomdRel)
	defer release()
	done := make(chan int, 1)
	go func() {
		resp, _ := g.get(baseOS + repomdRel)
		done <- resp.StatusCode
	}()
	eventually(t, "the repomd.xml fill", func() bool { return g.eng.Status().Repos[0].DownloadsInFlight == 1 })
	id := g.id("up", baseOS+repomdRel)
	g.hooks.mu.Lock()
	g.hooks.onMiss = func(missed store.ID) {
		if missed != id {
			t.Errorf("the lookup missed %v first", missed)
		}
		release()
		eventually(t, "the fill to end", func() bool { return g.eng.Status().Repos[0].DownloadsInFlight == 0 })
	}
	g.hooks.mu.Unlock()
	h := &repoHandler{f: g.fmt, repo: g.repo}
	up, e, ok := h.indexEntry(context.WithValue(ctx, hookKey{}, true), classify(b.primary))
	if !ok || up.Name != "up" || e.sum.hex != b.primarySum {
		t.Fatalf("the lookup found no entry: %v %+v", ok, e)
	}
	if code := <-done; code != http.StatusOK {
		t.Fatalf("repomd.xml: %d", code)
	}
}

// A client whose metadata cache is still fresh asks for packages without
// asking for the primary index again: the lookup reads it from the store,
// or fetches and verifies it through the engine when the store does not
// hold it (rpm spec §4.4 step 2).
func TestPackageFetchesItsPrimaryIndex(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	b := u.publish(t, g1())
	g.want(baseOS+repomdRel, http.StatusOK, "", cache.Miss)
	g.want(pkgPath(g1(), helloR1), http.StatusOK, helloR1.body, cache.Miss)
	if m := g.meta("up", b.primary); m.Verified != "sha256" || m.SHA256 != b.primarySum {
		t.Errorf("the primary index: %+v", m)
	}
	g.want(b.primary, http.StatusOK, b.primaryBody, cache.Hit)
	if n := u.hitsOf(b.primary); n != 1 {
		t.Errorf("the primary index was fetched %d times", n)
	}
}

// A package file altered upstream fails its checksum: 502, nothing stored,
// the mismatch counted and recorded (rpm spec §4.4 step 5, acceptance 2),
// and the good copy, once fetched, keeps serving.
func TestPackageMismatch(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	b := u.publish(t, g1())
	g.makecache(g1(), b)
	p := pkgPath(g1(), helloR1)
	tampered := []byte(helloR1.body)
	tampered[3] ^= 1 // a byte flipped, the size kept
	u.put(p, string(tampered))

	if !g.refused(p) {
		t.Fatal("a tampered package was served whole")
	}
	if g.held("up", p) {
		t.Error("a tampered package was stored")
	}
	if got := g.metric(`kissmirror_hash_mismatch_total{repo="rocky",upstream="up"}`); len(got) != 1 || strings.HasSuffix(got[0], " 0") {
		t.Errorf("mismatch counter: %v", got)
	}
	if ev := g.eventsWith("hash mismatch on " + p); len(ev) == 0 {
		t.Errorf("events: %v", g.events.Recent())
	}
	u.put(p, helloR1.body)
	g.want(p, http.StatusOK, helloR1.body, cache.Miss)
	u.put(p, string(tampered))
	g.want(p, http.StatusOK, helloR1.body, cache.Hit)
}

// The generations served are candidates newest first (rpm spec §4.4 step
// 1): an entry of the newest is the one used, and a package only an older
// generation lists is still found through that generation's primary table,
// held since a lookup read it before the push (rpm-push, §8.2).
func TestGenerations(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	// g1 lists km-data with a wrong checksum; g2 lists it right. Newest
	// first means the fetch is verified against g2's entry.
	bad := dataPkg
	bad.body = "not the published bytes"
	d1 := g1()
	d1.pkgs = []rpmPkg{helloR1, bad}
	b1 := u.publish(t, d1)
	u.put(pkgPath(d1, dataPkg), dataPkg.body)
	g.makecache(d1, b1)
	// A miss reads g1's primary index while g1 is the newest generation.
	g.do(http.MethodGet, baseOS+"Packages/z/made-up-1-1.x86_64.rpm")

	g.clock.advance(6 * time.Minute)
	b2 := u.publish(t, g2()) // adds release 2, drops release 1 from the index; the file stays
	g.makecache(g2(), b2)

	g.want(pkgPath(g2(), dataPkg), http.StatusOK, dataPkg.body, cache.Miss)
	g.want(pkgPath(g2(), helloR2), http.StatusOK, helloR2.body, cache.Miss)
	// Release 1 is in g1 only: a client that ran makecache before the push
	// still installs it, cached.
	g.want(pkgPath(g1(), helloR1), http.StatusOK, helloR1.body, cache.Miss)
	if got := g.generations("up", baseOS); len(got) != 2 {
		t.Errorf("generations %v", got)
	}
}

// evictPrimaries drops every primary table from the LRU, as its pressure
// does.
func evictPrimaries(g *rig) {
	l := g.fmt.lookups
	l.mu.Lock()
	defer l.mu.Unlock()
	for k, el := range l.items {
		if strings.HasPrefix(k, "primary\x00") {
			l.used -= el.Value.(*lookupEntry).cost
			l.order.Remove(el)
			delete(l.items, k)
		}
	}
}

// An older generation is a lookup source only through the primary table
// the LRU holds (rpm spec §4.4 step 4): once that table left, a miss
// neither parses its primary index again nor fetches it, however many
// generations the root has, so that made-up package paths cost no parse
// and no upstream request per generation. The newest generation's index
// is still read on demand; a fetch of it that fails is remembered, and
// tried again only after fetchRetry.
func TestOlderGenerationsHeldTablesOnly(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	b1 := u.publish(t, g1())
	g.makecache(g1(), b1)
	g.want(pkgPath(g1(), helloR1), http.StatusOK, "", cache.Miss)
	g.clock.advance(6 * time.Minute)
	b2 := u.publish(t, g2())
	g.makecache(g2(), b2)
	g.want(pkgPath(g2(), helloR2), http.StatusOK, "", cache.Miss)
	k1 := primaryKey(baseOS, checksum{algoSHA256, b1.primarySum})
	if _, ok := g.fmt.lookups.peek(k1); !ok {
		t.Fatal("g1's primary table is not held")
	}
	// g1's table held: a package only g1 lists is found through it.
	if err := g.eng.Delete(ctx, g.id("up", pkgPath(g1(), helloR1))); err != nil {
		t.Fatal(err)
	}
	g.want(pkgPath(g1(), helloR1), http.StatusOK, helloR1.body, cache.Miss)

	// Its table evicted, g1's primary index, still stored, is not parsed.
	evictPrimaries(g)
	g.do(http.MethodGet, baseOS+"Packages/z/made-up-1-1.x86_64.rpm")
	if _, ok := g.fmt.lookups.peek(k1); ok {
		t.Fatal("a miss parsed the older generation's primary index again")
	}

	// g1's primary index gone from the store and the upstream.
	u.remove(b1.primary)
	if err := g.eng.Delete(ctx, g.id("up", b1.primary)); err != nil {
		t.Fatal(err)
	}
	before := u.hitsOf(b1.primary)
	for i := range 5 {
		evictPrimaries(g)
		g.do(http.MethodGet, baseOS+"Packages/z/made-up-"+string(rune('a'+i))+"-1-1.x86_64.rpm")
	}
	if n := u.hitsOf(b1.primary) - before; n != 0 {
		t.Errorf("the older generation's primary index was asked of the upstream %d times", n)
	}
	// Its table not held, a package only g1 lists is proxied.
	if err := g.eng.Delete(ctx, g.id("up", pkgPath(g1(), helloR1))); err != nil {
		t.Fatal(err)
	}
	g.want(pkgPath(g1(), helloR1), http.StatusOK, helloR1.body, cache.Passthrough)

	// The newest generation's primary index gone too: fetched once, the
	// failure remembered, fetched again after fetchRetry.
	u.remove(b2.primary)
	if err := g.eng.Delete(ctx, g.id("up", b2.primary)); err != nil {
		t.Fatal(err)
	}
	before = u.hitsOf(b2.primary)
	for i := range 5 {
		evictPrimaries(g)
		g.do(http.MethodGet, baseOS+"Packages/z/made-up-"+string(rune('a'+i))+"-1-1.x86_64.rpm")
	}
	if n := u.hitsOf(b2.primary) - before; n != 1 {
		t.Errorf("the newest primary index was asked of the upstream %d times for 5 misses", n)
	}
	g.clock.advance(fetchRetry + time.Second)
	g.do(http.MethodGet, baseOS+"Packages/z/made-up-z-1-1.x86_64.rpm")
	if n := u.hitsOf(b2.primary) - before; n != 2 {
		t.Errorf("after fetchRetry, the newest primary index was asked of the upstream %d times", n)
	}
}

// At most maxParses primary indexes are parsed at once, format-wide (rpm
// spec §4.4 step 3): misses on many roots whose tables are not held, the
// shape of an anonymous flood, use that many cores and tables' memory
// whatever their number, and the others wait for a slot.
func TestParsesBounded(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	var primaries []string
	var primarySum string
	for i := range 8 {
		d := g1()
		d.root = fmt.Sprintf("9/R%d/x86_64/os/", i)
		b := u.publish(t, d)
		g.makecache(d, b)
		primaries, primarySum = append(primaries, b.primary), b.primarySum
	}
	g.fmt.lookups = newLookups(int64(config.DefaultRPMIndexCache))
	g.fmt.lookups.wait = time.Minute // every lookup gets a slot, however loaded the machine
	release := g.hooks.slowReads(primaries...)
	defer release()
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			g.do(http.MethodGet, fmt.Sprintf("9/R%d/x86_64/os/Packages/z/made-up-1-1.x86_64.rpm", i))
		})
	}
	eventually(t, "two parses to start", func() bool { return g.hooks.reading.Load() >= maxParses })
	if n := g.hooks.peakRd.Load(); n > maxParses {
		t.Errorf("%d primary indexes parsed at once", n)
	}
	release()
	wg.Wait()
	if n := g.hooks.peakRd.Load(); n > maxParses {
		t.Errorf("%d primary indexes parsed at once", n)
	}
	for i := range 8 {
		root := fmt.Sprintf("9/R%d/x86_64/os/", i)
		if _, ok := g.fmt.lookups.peek(primaryKey(root, checksum{algoSHA256, primarySum})); !ok {
			t.Errorf("the primary table of %s is not held", root)
		}
	}
}

// A lookup waiting for a parse slot leaves with its request (rpm spec
// §4.4 step 3): nothing is remembered of the index, which the next request
// reads, and a request that got no slot is never answered with an error.
func TestParseSlotLeftWithTheRequest(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	b := u.publish(t, g1())
	g.makecache(g1(), b)
	for range maxParses {
		g.fmt.lookups.parses <- struct{}{}
	}
	c, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	req, _ := http.NewRequestWithContext(c, http.MethodGet, g.front.URL+"/rocky/"+pkgPath(g1(), helloR1), nil)
	if resp, err := http.DefaultClient.Do(req); err == nil {
		resp.Body.Close()
		t.Fatalf("answered %d while every parse slot was taken", resp.StatusCode)
	}
	eventually(t, "the request to leave", func() bool { return g.active.Load() == 0 })
	for range maxParses {
		<-g.fmt.lookups.parses
	}
	k := primaryKey(baseOS, checksum{algoSHA256, b.primarySum})
	if g.fmt.lookups.remembered(k) {
		t.Error("a lookup that left is remembered as a failure")
	}
	g.want(pkgPath(g1(), helloR1), http.StatusOK, helloR1.body, cache.Miss)
	if ev := g.eventsWith("could not be read"); len(ev) != 0 {
		t.Errorf("events: %v", ev)
	}
}

// The wait for a parse slot is bounded (rpm spec §4.4 step 3): a request
// that gets none within it is proxied, although its client is still there,
// and nothing is remembered of the index, which the next request reads.
func TestParseSlotWaitBounded(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	b := u.publish(t, g1())
	g.makecache(g1(), b)
	g.fmt.lookups.wait = 200 * time.Millisecond
	free := g.takeParseSlots()
	defer free()
	done := make(chan string, 1)
	go func() {
		resp, got := g.get(pkgPath(g1(), helloR1))
		done <- fmt.Sprintf("%d %s %s", resp.StatusCode, resp.Header.Get(cache.CacheHeader), got)
	}()
	select {
	case r := <-done:
		if want := fmt.Sprintf("200 %s %s", cache.Passthrough, helloR1.body); r != want {
			t.Errorf("answered %q, want %q", r, want)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("still waiting for a parse slot 10 s in, with a bound of 200 ms")
	}
	free()
	if g.fmt.lookups.remembered(primaryKey(baseOS, checksum{algoSHA256, b.primarySum})) {
		t.Error("a lookup that got no slot is remembered as a failure")
	}
	if ev := g.eventsWith("could not be read"); len(ev) != 0 {
		t.Errorf("events: %v", ev)
	}
	g.want(pkgPath(g1(), helloR1), http.StatusOK, helloR1.body, cache.Miss)
}

// A lookup waiting for a parse slot holds no open file (rpm spec §4.4
// step 3): the primary index is fetched and verified first, then closed,
// and opened again once the slot is taken.
func TestParseSlotWaiterHoldsNoFile(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	b := u.publish(t, g1())
	g.makecache(g1(), b)
	g.hooks.count(b.primary)
	g.fmt.lookups.wait = time.Minute
	free := g.takeParseSlots()
	defer free()
	done := make(chan string, 1)
	go func() {
		resp, _ := g.do(http.MethodGet, pkgPath(g1(), helloR1))
		done <- resp.Header.Get("X-KissMirror-Cache")
	}()
	eventually(t, "the primary index to be opened and closed", func() bool { return g.hooks.closed.Load() >= 1 })
	if n := g.hooks.live.Load(); n != 0 {
		t.Errorf("%d primary index files open while the lookup waits for a slot", n)
	}
	select {
	case r := <-done:
		t.Fatalf("answered %q while every parse slot was taken", r)
	default:
	}
	free()
	if r := <-done; r != string(cache.Miss) {
		t.Errorf("answered %q, want a miss", r)
	}
	if n := g.hooks.live.Load(); n != 0 {
		t.Errorf("%d primary index files left open", n)
	}
}

// A primary index whose location is not an index file under its root (rpm
// spec §4.4 step 2), such as the repomd.xml itself, a package or the index
// of a root below, is no
// lookup source: nothing is opened, fetched or deleted under that path,
// the packages are proxied, and one event per repo says so.
func TestPrimaryHrefNotAnIndex(t *testing.T) {
	for _, href := range []string{repomdRel, "Packages/k/" + helloR1.file(), "sub/repodata/p.xml.gz"} {
		t.Run(href, func(t *testing.T) {
			g := newRig(t, rigOptions{})
			u := g.up()
			u.publish(t, g1())
			target := path.Join(baseOS, href)
			u.put(baseOS+repomdRel, repomdXML("1", dataFile{typ: "primary", href: href, body: "not the primary index"}))
			g.want(baseOS+repomdRel, http.StatusOK, "", cache.Miss)
			before := u.hitsOf(target)
			for i := range 3 {
				g.want(fmt.Sprintf("%sPackages/z/made-up-%d-1-1.x86_64.rpm", baseOS, i), http.StatusNotFound, "", "")
			}
			if !g.held("up", baseOS+repomdRel) {
				t.Error("the stored repomd.xml was deleted")
			}
			if n := u.hitsOf(target) - before; n != 0 {
				t.Errorf("%s was asked of the upstream %d times", target, n)
			}
			if ev := g.eventsWith("not an index file"); len(ev) != 1 {
				t.Errorf("events: %v", g.events.Recent())
			}
		})
	}
}

// A generation whose repomd.xml table has left the LRU, and whose bytes the
// store no longer holds, cannot be read any more (rpm spec §4.4 step 4): it
// is forgotten, and a file only it lists is proxied, uncached.
func TestGenerationGone(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	b1 := u.publish(t, g1())
	g.makecache(g1(), b1)
	g.clock.advance(6 * time.Minute)
	b2 := u.publish(t, g2())
	g.makecache(g2(), b2)
	g.fmt.lookups = newLookups(int64(config.DefaultRPMIndexCache)) // every table evicted
	g.want(pkgPath(g1(), helloR1), http.StatusOK, helloR1.body, cache.Passthrough)
	if g.held("up", pkgPath(g1(), helloR1)) {
		t.Error("stored without an index to verify it through")
	}
	if got := g.generations("up", baseOS); len(got) != 1 || got[0] != hexSum(b2.repomd) {
		t.Errorf("generations %v", got)
	}
}

// The upstream whose repomd.xml lists a file is the one it is fetched from
// (rpm spec §4.4 step 5), over the upstreams in order: a repomd.xml the
// first upstream does not have is served by the next, and so are the files
// it lists. The mark made before the serve is taken back for the upstream
// that did not serve it.
func TestUpstreamOfTheListingRepomd(t *testing.T) {
	g := newRig(t, rigOptions{upstreams: []string{"a", "b"}})
	a, b := g.up("a"), g.up("b")
	arm := g1()
	arm.root = "9/BaseOS/aarch64/os/"
	ba := a.publish(t, arm)
	bb := b.publish(t, g1())
	g.makecache(g1(), bb) // a answers 404, b serves it
	g.makecache(arm, ba)  // a serves it
	if g.fmt.gens.known(genKey{repo: "rocky", upstream: "a", root: baseOS}) || !g.fmt.gens.known(genKey{repo: "rocky", upstream: "b", root: baseOS}) {
		t.Error("the root is marked under the wrong upstream")
	}
	for _, c := range []struct {
		d repoTree
		n string
	}{{g1(), "b"}, {arm, "a"}} {
		p := pkgPath(c.d, helloR1)
		g.want(p, http.StatusOK, helloR1.body, cache.Miss)
		if !g.held(c.n, p) || !g.held(c.n, c.d.root+repomdRel) {
			t.Errorf("%s is not stored under %s: %v", p, c.n, g.keys())
		}
	}
	if a.hitsOf(pkgPath(g1(), helloR1)) != 0 || b.hitsOf(pkgPath(arm, helloR1)) != 0 {
		t.Error("an upstream was asked for a file its repomd.xml does not list")
	}
}

// A mark made before repomd.xml's serve is taken back when another upstream
// served it, even when a lookup meanwhile noted a generation under the
// mark (apk spec §12): a copy the store kept for the first upstream from
// before a restart is not a lookup source for a repomd.xml the second one
// served.
func TestMarkTakenBackAfterALookup(t *testing.T) {
	g := newRig(t, rigOptions{upstreams: []string{"a", "b"}})
	a, b := g.up("a"), g.up("b")
	old := a.publish(t, g1())
	g.makecache(g1(), old)
	g.restart()
	a.remove(baseOS + repomdRel) // a answers 404 now, b serves repomd.xml
	b.publish(t, g2())
	g.clock.advance(10 * time.Minute)
	release := a.hold(baseOS + repomdRel)
	defer release()
	done := make(chan int, 1)
	go func() {
		resp, _ := g.get(baseOS + repomdRel)
		done <- resp.StatusCode
	}()
	eventually(t, "the revalidation of a's copy", func() bool { return a.hitsOf(baseOS+repomdRel) == 2 })
	h := &repoHandler{f: g.fmt, repo: g.repo}
	h.lookup(ctx, classify(pkgPath(g1(), helloR1)))
	if !slices.Contains(g.fmt.gens.of(genKey{repo: "rocky", upstream: "a", root: baseOS}), hexSum(old.repomd)) {
		t.Fatal("the lookup did not note a's stored copy")
	}
	release()
	code := <-done
	if out := g.recorded(baseOS + repomdRel); code != http.StatusOK || out[len(out)-1].Upstream != "b" {
		t.Fatalf("repomd.xml: %d %v", code, out)
	}
	if g.fmt.gens.known(genKey{repo: "rocky", upstream: "a", root: baseOS}) {
		t.Error("a is still a lookup source of a repomd.xml b served")
	}
	if got := g.fmt.gens.inRoot(baseOS); slices.Contains(got, hexSum(old.repomd)) {
		t.Errorf("the root's generations hold a's stale copy: %v", got)
	}
}

// A mark never evicts a root the registry knows (rpm spec §4.2): with the
// repo's roots all taken, requests for repomd.xml files that do not exist
// leave every root known, and one actually served is noted after its serve.
func TestMarkNeverEvicts(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	b := u.publish(t, g1())
	for i := range maxRoots {
		g.fmt.gens.note(genKey{repo: "rocky", upstream: "up", root: fmt.Sprintf("r%d/", i)}, fmt.Sprint(i))
	}
	// Another repo's roots count for that repo only.
	g.fmt.gens.note(genKey{repo: "other", upstream: "up", root: "x/"}, "x")
	for i := range 10 {
		g.want(fmt.Sprintf("made-up/%d/", i)+repomdRel, http.StatusNotFound, "", "")
	}
	for i := range maxRoots {
		if !g.fmt.gens.known(genKey{repo: "rocky", upstream: "up", root: fmt.Sprintf("r%d/", i)}) {
			t.Fatalf("r%d/ was forgotten for a repomd.xml that does not exist", i)
		}
	}
	g.makecache(g1(), b)
	if !g.fmt.gens.known(genKey{repo: "rocky", upstream: "up", root: baseOS}) || g.fmt.gens.perRepo["rocky"] != maxRoots ||
		!g.fmt.gens.known(genKey{repo: "other", upstream: "up", root: "x/"}) {
		t.Errorf("a repomd.xml served with the registry full: %d roots", g.fmt.gens.perRepo["rocky"])
	}
}

// A file no primary index the mirror served lists is proxied from the first
// upstream, not stored, with one event per repo per start naming the first
// such file (rpm spec §4.4 step 6).
func TestUnlistedProxied(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	extra := rpmPkg{name: "km-extra", version: "1", release: "1", arch: "noarch", body: "extra"}
	second := rpmPkg{name: "km-extra2", version: "1", release: "1", arch: "noarch", body: "extra2"}
	d := g1()
	d.unlisted = []rpmPkg{extra, second}
	b := u.publish(t, d)
	p := pkgPath(d, helloR1)

	// Before any makecache through the mirror: the first unlisted file, so
	// it is the one the event names.
	g.want(p, http.StatusOK, helloR1.body, cache.Passthrough)
	g.makecache(d, b)
	for range 2 {
		g.want(pkgPath(d, extra), http.StatusOK, extra.body, cache.Passthrough)
	}
	g.want(pkgPath(d, second), http.StatusOK, second.body, cache.Passthrough)
	if g.held("up", pkgPath(d, extra)) {
		t.Error("an unlisted file was stored")
	}
	if ev := g.eventsWith("is listed in no primary index"); len(ev) != 1 || !strings.Contains(ev[0], p) {
		t.Errorf("events: %v", ev)
	}
	// After a restart, the registry is empty until the next makecache: a
	// miss is proxied, a hit served as ever.
	g.want(p, http.StatusOK, "", cache.Miss)
	g.restart()
	g.want(p, http.StatusOK, "", cache.Hit)
	g.want(pkgPath(d, dataPkg), http.StatusOK, "", cache.Passthrough)
	g.makecache(d, b)
	g.want(pkgPath(d, dataPkg), http.StatusOK, "", cache.Miss)
}

// A package the table left out (a checksum type the format does not verify
// with) is proxied, with one event per repo and index (rpm spec §4.4 step
// 2).
func TestLeftOutEntryProxied(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	legacy := rpmPkg{name: "km-legacy", version: "0.1", release: "1", arch: "noarch", body: "legacy"}
	u.publish(t, g1())
	u.put(pkgPath(g1(), legacy), legacy.body)
	extra := `<package type="rpm"><name>km-legacy</name><checksum type="md5">` + strings.Repeat("0", 32) + `</checksum><location href="` + defaultHref(legacy) + `"/></package>`
	primary := compress(t, primaryXML(primaryOpts{extra: extra}, helloR1, dataPkg), "gz")
	pn := "repodata/" + hexSum(primary) + "-primary.xml.gz"
	u.put(baseOS+pn, primary)
	u.put(baseOS+repomdRel, repomdXML("1", dataFile{typ: "primary", href: pn, body: primary}))
	g.want(baseOS+repomdRel, http.StatusOK, "", cache.Miss)
	for range 2 {
		g.want(pkgPath(g1(), legacy), http.StatusOK, legacy.body, cache.Passthrough)
	}
	g.want(pkgPath(g1(), helloR1), http.StatusOK, "", cache.Miss)
	if ev := g.eventsWith("lists 1 packages with no checksum"); len(ev) != 1 {
		t.Errorf("events: %v", ev)
	}
}

// A repomd.xml the store no longer holds (evicted by cleanup, purged) drops
// its root as a candidate (rpm spec §4.4 step 4): the files it listed are
// proxied until a client runs makecache again.
func TestRepomdEvictedDropped(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	b := u.publish(t, g1())
	g.makecache(g1(), b)
	g.want(pkgPath(g1(), dataPkg), http.StatusOK, "", cache.Miss)
	if err := g.eng.Delete(ctx, g.id("up", baseOS+repomdRel)); err != nil {
		t.Fatal(err)
	}
	g.want(pkgPath(g1(), helloR1), http.StatusOK, "", cache.Passthrough)
	if g.fmt.gens.known(genKey{repo: "rocky", upstream: "up", root: baseOS}) {
		t.Error("the root is still a candidate")
	}
	g.makecache(g1(), b)
	g.want(pkgPath(g1(), helloR1), http.StatusOK, "", cache.Miss)
}

// Roots are candidates longest first (rpm spec §4.4 step 1): a repository
// nested in another's tree is the one its packages are verified through.
func TestRootsLongestFirst(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	inner := repoTree{root: "9/", pkgs: []rpmPkg{helloR1}}
	outer := repoTree{root: "", href: func(p rpmPkg) string { return "9/" + defaultHref(p) }, pkgs: []rpmPkg{{name: helloR1.name, version: helloR1.version, release: helloR1.release, arch: helloR1.arch, body: "the outer bytes"}}}
	bo := u.publish(t, outer)
	bi := u.publish(t, inner) // the inner package's bytes are the ones upstream
	g.makecache(outer, bo)
	g.makecache(inner, bi)
	g.want(pkgPath(inner, helloR1), http.StatusOK, helloR1.body, cache.Miss)
}

// Amazon Linux's packages are not below their root: its primary index names
// them ../../../../blobstore/<sha>/<file>. A root qualifies when its table
// lists the path, scanned in the order of the roots' last serve, and at
// most one root whose tables are not held is read per request (rpm spec
// §4.4 step 1).
func TestAmazonOutOfRoot(t *testing.T) {
	const guid1 = "al2023/core/guids/aaaa/x86_64/"
	const guid2 = "al2023/core/guids/bbbb/x86_64/"
	blob := func(p rpmPkg) string { return "../../../../blobstore/" + p.sha256() + "/" + p.file() }
	blobPath := func(p rpmPkg) string { return "al2023/blobstore/" + p.sha256() + "/" + p.file() }
	g := newRig(t, rigOptions{})
	u := g.up()
	older := rpmPkg{name: "km-old", version: "1", release: "1.amzn2023", arch: "x86_64", body: "old"}
	d1 := repoTree{root: guid1, pkgs: []rpmPkg{older}, href: blob, plainNames: true}
	d2 := repoTree{root: guid2, pkgs: []rpmPkg{helloR1, dataPkg}, href: blob, plainNames: true}
	b1, b2 := u.publish(t, d1), u.publish(t, d2)
	g.makecache(d1, b1)
	g.makecache(d2, b2)
	g.want(blobPath(helloR1), http.StatusOK, helloR1.body, cache.Miss)
	g.want(blobPath(helloR1), http.StatusOK, helloR1.body, cache.Hit)
	if m := g.meta("up", blobPath(helloR1)); m.Verified != "sha256" || m.Name != "km-hello" {
		t.Errorf("sidecar %+v", m)
	}
	// A package of the root served before: its tables are held, found too.
	g.want(blobPath(older), http.StatusOK, older.body, cache.Miss)

	// With no table held, one root is read per request: the one served
	// last first.
	g.fmt.lookups = newLookups(int64(config.DefaultRPMIndexCache))
	g.want(blobPath(older), http.StatusOK, older.body, cache.Hit)
	g.want(blobPath(dataPkg), http.StatusOK, dataPkg.body, cache.Miss)
	if _, ok := g.fmt.lookups.peek(primaryKey(guid1, checksum{algoSHA256, hexSum(b1.primaryBody)})); ok {
		t.Error("a second root was read in the same request")
	}
	g.fmt.lookups = newLookups(int64(config.DefaultRPMIndexCache))
	unknown := "al2023/blobstore/" + hexSum("x") + "/km-none-1-1.x86_64.rpm"
	u.put(unknown, "none")
	g.want(unknown, http.StatusOK, "none", cache.Passthrough) // reads guid2's tables
	g.want(unknown, http.StatusOK, "none", cache.Passthrough) // reads guid1's
	g.want(unknown, http.StatusOK, "none", cache.Passthrough) // reads nothing
	if n := u.hitsOf(b1.primary) + u.hitsOf(b2.primary); n != 2 {
		t.Errorf("the primary indexes were fetched %d times", n)
	}
}

// A root whose table lists nothing outside it, as every preset's but Amazon
// Linux's, is not looked in by the out-of-root scan (rpm spec §4.4 step 1):
// made-up package paths do not parse the repo's primary indexes one by one
// once each was read.
func TestOutOfRootScanSkipsInsideRoots(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	arm := g1()
	arm.root = "9/BaseOS/aarch64/os/"
	for _, d := range []repoTree{g1(), arm} {
		g.makecache(d, u.publish(t, d))
		g.want(pkgPath(d, helloR1), http.StatusOK, "", cache.Miss)
	}
	for _, root := range []string{baseOS, arm.root} {
		if !g.fmt.gens.inside(genKey{repo: "rocky", upstream: "up", root: root}) {
			t.Errorf("%s is not known to list nothing outside it", root)
		}
	}
	g.fmt.lookups = newLookups(int64(config.DefaultRPMIndexCache))
	u.put("made-up/km-x-1-1.noarch.rpm", "x")
	for range 3 {
		g.want("made-up/km-x-1-1.noarch.rpm", http.StatusOK, "x", cache.Passthrough)
	}
	for _, root := range []string{baseOS, arm.root} {
		if _, ok := g.fmt.lookups.peek(repomdKey(g.generations("up", root)[0])); ok {
			t.Errorf("the scan read the tables of %s", root)
		}
	}
	// A new generation is not known until its table is read.
	g.clock.advance(6 * time.Minute)
	b2 := u.publish(t, g2())
	g.want(baseOS+repomdRel, http.StatusOK, b2.repomd, cache.Miss)
	if g.fmt.gens.inside(genKey{repo: "rocky", upstream: "up", root: baseOS}) {
		t.Error("a new generation kept the flag of the one before")
	}
}

// The LRU is bounded by rpm.index_cache (rpm spec §4.4 step 3): past it,
// the table used longest ago goes, and a table larger than the whole bound
// is used and not kept, remembered as oversize with one warning.
func TestLookupLRU(t *testing.T) {
	var one int64
	{
		b := newRig(t, rigOptions{}).up().publish(t, g1())
		_, cost, _, err := parsePrimary(strings.NewReader(b.primaryBody), baseOS, int64(len(b.primary)), 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		one = cost
	}
	d1, d2 := g1(), g1()
	d2.root = "9/BaseOS/aarch64/os/"
	for i := range d2.pkgs {
		d2.pkgs[i].arch, d2.pkgs[i].body = "aarch64", d2.pkgs[i].body+" arm"
	}
	g := newRig(t, rigOptions{indexCache: config.Size(one*2 + one/2)})
	u := g.up()
	b1, b2 := u.publish(t, d1), u.publish(t, d2)
	g.makecache(d1, b1)
	g.makecache(d2, b2)
	k1, k2 := primaryKey(d1.root, checksum{algoSHA256, b1.primarySum}), primaryKey(d2.root, checksum{algoSHA256, b2.primarySum})
	g.want(pkgPath(d1, helloR1), http.StatusOK, "", cache.Miss)
	if _, ok := g.fmt.lookups.peek(k1); !ok {
		t.Fatal("the first table is not held")
	}
	g.want(pkgPath(d2, d2.pkgs[0]), http.StatusOK, "", cache.Miss)
	if _, ok := g.fmt.lookups.peek(k1); ok {
		t.Error("the table used longest ago is still held past the bound")
	}
	if _, ok := g.fmt.lookups.peek(k2); !ok {
		t.Error("the newest table is not held")
	}
	// Evicted from the LRU, a table is read again from the store.
	g.want(pkgPath(d1, dataPkg), http.StatusOK, "", cache.Miss)

	// A primary index of many packages, whose table is larger than the
	// LRU, which its repomd.xml's table fits in.
	many := g1()
	for i := range 40 {
		many.pkgs = append(many.pkgs, rpmPkg{name: fmt.Sprintf("km-many%d", i), version: "1", release: "1", arch: "noarch", body: fmt.Sprint(i)})
	}
	small := newRig(t, rigOptions{indexCache: config.Size(one * 2)})
	bs := small.up().publish(t, many)
	small.makecache(many, bs)
	small.want(pkgPath(many, helloR1), http.StatusOK, "", cache.Miss)
	small.want(pkgPath(many, dataPkg), http.StatusOK, "", cache.Passthrough)
	k1 = primaryKey(many.root, checksum{algoSHA256, bs.primarySum})
	if _, ok := small.fmt.lookups.peek(k1); ok || !small.fmt.lookups.isOversize(k1) {
		t.Error("a table larger than the whole LRU is kept, or not remembered")
	}
	if ev := small.eventsWith("larger than rpm.index_cache"); len(ev) != 1 {
		t.Errorf("events: %v", ev)
	}
}

// A primary index that does not parse is remembered by its checksum (rpm
// spec §4.4 step 3): each package miss is proxied without inflating it
// again. A failure that is not the bytes' (a store that could not read the
// copy) is not remembered, and a later lookup reads the copy again.
func TestUnreadablePrimaryRemembered(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	u.publish(t, g1())
	bad := compress(t, "<metadata><package>", "gz")
	pn := "repodata/" + hexSum(bad) + "-primary.xml.gz"
	u.put(baseOS+pn, bad)
	u.put(baseOS+repomdRel, repomdXML("1", dataFile{typ: "primary", href: pn, body: bad}))
	g.want(baseOS+repomdRel, http.StatusOK, "", cache.Miss)
	for range 3 {
		g.want(pkgPath(g1(), helloR1), http.StatusOK, "", cache.Passthrough)
	}
	if ev := g.eventsWith("could not be read for package lookups"); len(ev) != 1 {
		t.Errorf("events: %v", ev)
	}
	if n := len(g.fmt.lookups.unreadable); n != 1 {
		t.Errorf("%d unreadable remembered", n)
	}
	for i := range maxUnreadable + 1 {
		g.fmt.lookups.load(ctx, fmt.Sprint(i), func() (table, int64, error) { return table{}, 0, unreadable{errDepth} })
	}
	if n := len(g.fmt.lookups.unreadable); n == 0 || n > maxUnreadable {
		t.Errorf("%d unreadable indexes remembered", n)
	}
}

func TestStoreReadFailureNotRemembered(t *testing.T) {
	g := newRig(t, rigOptions{})
	b := g.up().publish(t, g1())
	g.makecache(g1(), b)
	g.hooks.fail(b.primary, true)
	for range 2 {
		g.want(pkgPath(g1(), helloR1), http.StatusOK, "", cache.Passthrough)
	}
	if len(g.fmt.lookups.unreadable) != 0 {
		t.Fatal("a failure of the store was remembered")
	}
	g.hooks.fail(b.primary, false)
	g.want(pkgPath(g1(), helloR1), http.StatusOK, helloR1.body, cache.Miss)
}

// An rpm repo with several upstreams follows raw's rule for its repomd.xml
// (rpm spec §5.3): an upstream whose names match the path is asked alone;
// a package file follows the upstream whose primary index listed it, and is
// listed in the store under its path, which the engine's pin check matches.
func TestPinnedUpstream(t *testing.T) {
	g := newRig(t, rigOptions{upstreams: []string{"company", "up"}, names: map[string][]string{"company": {"9/acme/*"}}})
	acme := repoTree{root: "9/acme/x86_64/", pkgs: []rpmPkg{{name: "acme-tool", version: "3", release: "1", arch: "x86_64", body: "acme"}}}
	ba := g.up("company").publish(t, acme)
	bu := g.up("up").publish(t, g1())
	g.makecache(acme, ba)
	g.makecache(g1(), bu)
	if g.up("up").hitsOf(acme.root+repomdRel) != 0 || g.up("company").hitsOf(baseOS+repomdRel) != 0 {
		t.Error("a repomd.xml was asked of the wrong upstream")
	}
	p := pkgPath(acme, acme.pkgs[0])
	g.want(p, http.StatusOK, "acme", cache.Miss)
	g.want(p, http.StatusOK, "", cache.Hit)
	if m := g.meta("company", p); m.Verified != "sha256" || m.Name != p {
		t.Errorf("sidecar: verified %q, name %q", m.Verified, m.Name)
	}
	g.want(pkgPath(g1(), helloR1), http.StatusOK, "", cache.Miss)
	if m := g.meta("up", pkgPath(g1(), helloR1)); m.Name != "km-hello" {
		t.Errorf("an open upstream's package: name %q", m.Name)
	}
}

// A lookup never re-creates a registry entry that serveAnchor took back,
// and never drops one a serve re-created (apk spec §12).
func TestRegistryConditionalNoteAndDrop(t *testing.T) {
	g := newRegistry()
	a := genKey{repo: "rocky", upstream: "a", root: "r/"}
	if !g.mark(a) {
		t.Fatal("mark")
	}
	l, _ := g.entry(a)
	g.unmark(a)
	if g.noteIf(a, l, "stale") || g.known(a) {
		t.Error("a conditional note re-created an unmarked entry")
	}
	if !g.mark(a) {
		t.Error("mark failed after an unmark and a failed note")
	}
	old, _ := g.entry(a)
	g.unmark(a)
	g.served(a)
	g.note(a, "new")
	g.dropIf(a, old)
	if !g.known(a) || len(g.of(a)) != 1 {
		t.Error("a conditional drop dropped an entry a serve re-created")
	}
}

// The registry's entries by root and per repo follow every change: a note,
// a drop, a mark taken back, an eviction past maxRoots within a repo; and
// byLastServe gives a repo's roots, the one served last first.
func TestRegistryBookkeeping(t *testing.T) {
	g := newRegistry()
	key := func(i int, up string) genKey {
		return genKey{repo: "rocky", upstream: up, root: fmt.Sprintf("r%d/", i)}
	}
	for i := range maxRoots {
		g.note(key(i, "a"), fmt.Sprint(i))
	}
	g.note(genKey{repo: "other", upstream: "a", root: "r0/"}, "o")
	g.note(key(0, "b"), "b0") // past maxRoots in rocky: its oldest, r0/ of a, goes
	g.dropIf(key(1, "a"), mustEntry(g, key(1, "a")))
	g.mark(key(2, "b"))
	g.unmark(key(2, "b"))
	if g.known(key(0, "a")) || !g.known(genKey{repo: "other", upstream: "a", root: "r0/"}) || g.perRepo["rocky"] != maxRoots-1 || g.perRepo["other"] != 1 {
		t.Fatalf("eviction: r0/ of a known %v, %d rocky roots", g.known(key(0, "a")), g.perRepo["rocky"])
	}
	n := 0
	for _, m := range g.byRoot {
		n += len(m)
	}
	if n != len(g.roots) || g.byRoot["r1/"] != nil {
		t.Errorf("%d entries by root, %d in all", n, len(g.roots))
	}
	if got := g.inRoot("r0/"); !slices.Equal(slices.Sorted(slices.Values(got)), []string{"b0", "o"}) {
		t.Errorf("r0/: %v", got)
	}
	g.served(key(5, "a"))
	if order := g.byLastServe("rocky"); len(order) != maxRoots-1 || order[0] != key(5, "a") || order[1] != key(0, "b") {
		t.Errorf("by last serve: %v", order[:2])
	}
}

func mustEntry(g *registry, k genKey) *genList {
	l, ok := g.entry(k)
	if !ok {
		panic("no entry")
	}
	return l
}

// A load waiter that leaves stops waiting with its context's error, and the
// shared load goes on for the others.
func TestLoadWaiterLeaves(t *testing.T) {
	c := newLookups(1 << 20)
	started, finish := make(chan struct{}), make(chan struct{})
	go c.load(ctx, "slow", func() (table, int64, error) {
		close(started)
		<-finish
		return table{pkgs: map[string]pkgEntry{"k": {name: "pkg"}}}, 100, nil
	})
	<-started
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := c.load(cctx, "slow", nil); !errors.Is(err, context.Canceled) {
		t.Errorf("a waiter that left: %v", err)
	}
	close(finish)
	eventually(t, "the load", func() bool { _, ok := c.peek("slow"); return ok })
	if tb, err := c.load(ctx, "slow", nil); err != nil || len(tb.pkgs) != 1 {
		t.Errorf("the shared load: %v, %v", tb, err)
	}
}

// A load whose fn panics is not left behind (rpm spec §4.4 step 3): the
// panic goes on up, the requests that shared the load are answered with an
// error (and proxy their file), and the next request loads the index again.
func TestLoadPanicForgotten(t *testing.T) {
	c := newLookups(1 << 20)
	var call *loadCall
	func() {
		defer func() {
			if recover() == nil {
				t.Error("the panic did not go on up")
			}
		}()
		c.load(ctx, "k", func() (table, int64, error) {
			c.mu.Lock()
			call = c.loading["k"]
			c.mu.Unlock()
			panic("parse")
		})
	}()
	select {
	case <-call.done:
		if call.err == nil {
			t.Error("the requests that shared the load are answered with no error")
		}
	default:
		t.Fatal("the requests that shared the load wait for good")
	}
	c.mu.Lock()
	n := len(c.loading)
	c.mu.Unlock()
	if n != 0 {
		t.Fatalf("%d loads left behind", n)
	}
	ran := false
	if _, err := c.load(ctx, "k", func() (table, int64, error) { ran = true; return table{}, 1, nil }); err != nil || !ran {
		t.Errorf("the next load: ran %v, %v", ran, err)
	}
}
