package rpm

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/store"
)

// repomd.xml is a revalidated object (rpm spec §4.2): fresh for the ttl,
// revalidated with the upstream's validators when stale, with a max-age of
// the ttl; and each generation served is noted for the lookups, its table
// read at once.
func TestRepomdRevalidation(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	b1 := u.publish(t, g1())
	p := baseOS + repomdRel

	resp := g.want(p, http.StatusOK, b1.repomd, cache.Miss)
	if cc := resp.Header.Get("Cache-Control"); cc != "max-age=300" {
		t.Errorf("Cache-Control %q", cc)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "application/xml" {
		t.Errorf("Content-Type %q", ct)
	}
	if m := g.meta("up", p); m.Kind != store.KindPage || m.SHA256 != hexSum(b1.repomd) {
		t.Errorf("stored as %s, %s", m.Kind, m.SHA256)
	}
	if _, ok := g.fmt.lookups.peek(repomdKey(hexSum(b1.repomd))); !ok {
		t.Error("the served generation's table was not read")
	}
	g.want(p, http.StatusOK, b1.repomd, cache.Hit)
	if n := u.hitsOf(p); n != 1 {
		t.Errorf("the upstream was asked %d times within the ttl", n)
	}

	// Stale, unchanged: a 304 from the upstream, the copy kept.
	g.clock.advance(6 * time.Minute)
	g.want(p, http.StatusOK, b1.repomd, cache.Hit)
	if n := u.hitsOf(p); n != 2 {
		t.Errorf("the upstream was asked %d times, want a revalidation", n)
	}
	if got := g.generations("up", baseOS); len(got) != 1 || got[0] != hexSum(b1.repomd) {
		t.Errorf("generations %v", got)
	}
	// Stale, changed: the new generation is served, and both are
	// candidates.
	b2 := u.publish(t, g2())
	g.clock.advance(6 * time.Minute)
	g.want(p, http.StatusOK, b2.repomd, cache.Miss)
	if got := g.generations("up", baseOS); len(got) != 2 || got[0] != hexSum(b2.repomd) || got[1] != hexSum(b1.repomd) {
		t.Errorf("generations %v", got)
	}

	// A client's own copy: a 304, which notes the generation too.
	g.restart()
	resp, _ = g.get(p, "If-None-Match", `"`+hexSum(b2.repomd)+`"`)
	if resp.StatusCode != http.StatusNotModified || resp.Header.Get("Cache-Control") != "max-age=300" {
		t.Errorf("a conditional request: %d, %q", resp.StatusCode, resp.Header.Get("Cache-Control"))
	}
	if got := g.generations("up", baseOS); len(got) != 1 || got[0] != hexSum(b2.repomd) {
		t.Errorf("generations after a 304: %v", got)
	}
}

// repomd.xml.asc and repomd.xml.key are revalidated on their own, like
// repomd.xml, and are not lookup sources (rpm spec §4.2).
func TestRepomdSignatureFiles(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	u.publish(t, g1())
	u.put(baseOS+repomdAscRel, "-----BEGIN PGP SIGNATURE-----\n")
	u.put(baseOS+repomdKeyRel, "-----BEGIN PGP PUBLIC KEY BLOCK-----\n")
	for _, rel := range []string{repomdAscRel, repomdKeyRel} {
		resp := g.want(baseOS+rel, http.StatusOK, "", cache.Miss)
		if cc := resp.Header.Get("Cache-Control"); cc != "max-age=300" {
			t.Errorf("%s: Cache-Control %q", rel, cc)
		}
		g.want(baseOS+rel, http.StatusOK, "", cache.Hit)
		if m := g.meta("up", baseOS+rel); m.Kind != store.KindPage {
			t.Errorf("%s: stored as %s", rel, m.Kind)
		}
	}
	if g.fmt.gens.known(genKey{repo: "rocky", upstream: "up", root: baseOS}) {
		t.Error("a signature file noted the root")
	}
	// A new signature upstream is fetched when its own ttl runs out, and
	// only then.
	u.put(baseOS+repomdAscRel, "-----BEGIN PGP SIGNATURE-----\nnew\n")
	g.want(baseOS+repomdAscRel, http.StatusOK, "-----BEGIN PGP SIGNATURE-----\n", cache.Hit)
	g.clock.advance(6 * time.Minute)
	g.want(baseOS+repomdAscRel, http.StatusOK, "-----BEGIN PGP SIGNATURE-----\nnew\n", cache.Miss)
}

// An index file is served as the immutable object of the checksum the
// served repomd.xml gives (rpm spec §4.3): fetched once, verified, stored
// under its path, served from the store after.
func TestIndexFileResolved(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	b := u.publish(t, g1())
	g.want(baseOS+repomdRel, http.StatusOK, "", cache.Miss)
	resp := g.want(b.primary, http.StatusOK, b.primaryBody, cache.Miss)
	if ct := resp.Header.Get("Content-Type"); ct != "application/gzip" {
		t.Errorf("Content-Type %q", ct)
	}
	g.want(b.primary, http.StatusOK, b.primaryBody, cache.Hit)
	g.want(b.others, http.StatusOK, "", cache.Miss)
	if n := u.hitsOf(b.primary); n != 1 {
		t.Errorf("the upstream was asked %d times", n)
	}
	if m := g.meta("up", b.primary); m.Kind != store.KindFile || m.Verified != "sha256" || m.SHA256 != b.primarySum {
		t.Errorf("sidecar: kind %s, verified %q, sha256 %s", m.Kind, m.Verified, m.SHA256)
	}
}

// An index file whose bytes are not the ones repomd.xml names fails with
// 502, stores nothing and is counted as a hash mismatch (rpm spec §4.3).
func TestIndexFileMismatch(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	b := u.publish(t, g1())
	g.want(baseOS+repomdRel, http.StatusOK, "", cache.Miss)
	u.put(b.primary, "not the bytes repomd.xml names")
	if !g.refused(b.primary) {
		t.Fatal("an altered index file was served whole")
	}
	if g.held("up", b.primary) {
		t.Error("an altered index file was stored")
	}
	if got := g.metric(`kissmirror_hash_mismatch_total{repo="rocky",upstream="up"}`); len(got) != 1 || strings.HasSuffix(got[0], " 0") {
		t.Errorf("mismatch counter: %v", got)
	}
}

// An index path no noted generation lists is proxied uncached (rpm spec
// §4.3): the client verifies it against its own repomd.xml. So is every
// index path after a start, until repomd.xml is served again.
func TestIndexFileNotListed(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	b := u.publish(t, g1())
	u.put(baseOS+"repodata/extra.xml.gz", "extra")
	g.want(baseOS+repomdRel, http.StatusOK, "", cache.Miss)
	for range 2 {
		g.want(baseOS+"repodata/extra.xml.gz", http.StatusOK, "extra", cache.Passthrough)
	}
	g.want(baseOS+"repodata/none.xml.gz", http.StatusNotFound, "", "")
	g.restart()
	g.want(b.primary, http.StatusOK, b.primaryBody, cache.Passthrough)
	if g.held("up", b.primary) || g.held("up", baseOS+"repodata/extra.xml.gz") {
		t.Errorf("an unlisted index file was stored: %v", g.keys())
	}
	g.want(baseOS+repomdRel, http.StatusOK, "", cache.Hit)
	g.want(b.primary, http.StatusOK, b.primaryBody, cache.Miss)
}

// A client that fetched the older repomd.xml before a push still gets that
// generation's index files, resolved through its table, which is held
// (rpm spec §4.3): every preset's index files are content-addressed, and
// the upstream keeps the older ones for a while.
func TestIndexFileOfAnOlderGeneration(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	b1 := u.publish(t, g1())
	g.want(baseOS+repomdRel, http.StatusOK, "", cache.Miss)
	g.clock.advance(6 * time.Minute)
	b2 := u.publish(t, g2())
	g.want(baseOS+repomdRel, http.StatusOK, b2.repomd, cache.Miss)
	g.want(b1.primary, http.StatusOK, b1.primaryBody, cache.Miss)
	g.want(b2.primary, http.StatusOK, b2.primaryBody, cache.Miss)
	if m := g.meta("up", b1.primary); m.SHA256 != b1.primarySum {
		t.Errorf("the older primary index is stored as %s", m.SHA256)
	}
}

// An upstream that reuses an index file's name, as Amazon Linux names its
// primary.xml.gz, leaves a held copy that is another generation's: the
// file is proxied rather than served from it, with one event per repo
// (rpm spec §11). The held copy is told from the one repomd.xml names by
// every checksum type the format verifies with.
func TestIndexFileNameReused(t *testing.T) {
	for _, algo := range []string{algoSHA256, algoSHA512, algoSHA1} {
		t.Run(algo, func(t *testing.T) { testIndexFileNameReused(t, algo) })
	}
}

func testIndexFileNameReused(t *testing.T, algo string) {
	g := newRig(t, rigOptions{})
	u := g.up()
	d1, d2 := g1(), g2()
	d1.plainNames, d2.plainNames = true, true
	d1.sumType, d2.sumType = algo, algo
	b1 := u.publish(t, d1)
	g.makecache(d1, b1)
	g.clock.advance(6 * time.Minute)
	b2 := u.publish(t, d2)
	if b1.primary != b2.primary {
		t.Fatal("the names differ")
	}
	g.want(baseOS+repomdRel, http.StatusOK, b2.repomd, cache.Miss)
	for range 2 {
		g.want(b2.primary, http.StatusOK, b2.primaryBody, cache.Passthrough)
	}
	if ev := g.eventsWith("reuses index file names"); len(ev) != 1 {
		t.Errorf("events: %v", ev)
	}
	// Its packages are still verified through the new primary index: the
	// lookup replaces the held copy with the one the new repomd.xml names.
	g.want(pkgPath(d2, helloR2), http.StatusOK, helloR2.body, cache.Miss)
	if m := g.meta("up", b2.primary); m.SHA256 != b2.primarySum {
		t.Errorf("the primary index held is %s", m.SHA256)
	}
	g.want(b2.primary, http.StatusOK, b2.primaryBody, cache.Hit)
}

// While the upstream is down, the held repomd.xml is served stale, and so
// are the index and package files the store holds (rpm spec §4.2).
func TestUpstreamDown(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	b := u.publish(t, g1())
	g.makecache(g1(), b)
	g.want(pkgPath(g1(), helloR1), http.StatusOK, helloR1.body, cache.Miss)

	u.setDown(true)
	g.clock.advance(time.Hour)
	g.want(baseOS+repomdRel, http.StatusOK, b.repomd, cache.Stale)
	g.want(b.primary, http.StatusOK, b.primaryBody, cache.Hit)
	g.want(pkgPath(g1(), helloR1), http.StatusOK, helloR1.body, cache.Hit)

	// Nothing held: a 502, which carries no max-age for a cache in front.
	resp, _ := g.get("9/AppStream/x86_64/os/" + repomdRel)
	if resp.StatusCode != http.StatusBadGateway || resp.Header.Get("Cache-Control") != "" {
		t.Errorf("a repomd.xml never held, upstream down: %d, Cache-Control %q", resp.StatusCode, resp.Header.Get("Cache-Control"))
	}
	u.setDown(false)
	resp, _ = g.get("9/AppStream/x86_64/os/" + repomdRel)
	if resp.StatusCode != http.StatusNotFound || resp.Header.Get("Cache-Control") != "" {
		t.Errorf("a repomd.xml the upstream does not have: %d, Cache-Control %q", resp.StatusCode, resp.Header.Get("Cache-Control"))
	}
}

// The max-age of the anchor is the shortest ttl of the upstreams that may
// answer for it, capped at an hour (rpm spec §4.2).
func TestAnchorMaxAge(t *testing.T) {
	for _, c := range []struct {
		ttl  time.Duration
		want string
	}{{time.Minute, "max-age=60"}, {24 * time.Hour, "max-age=3600"}} {
		g := newRig(t, rigOptions{ttl: c.ttl})
		g.up().publish(t, g1())
		if cc := g.want(baseOS+repomdRel, http.StatusOK, "", cache.Miss).Header.Get("Cache-Control"); cc != c.want {
			t.Errorf("ttl %v: %q, want %q", c.ttl, cc, c.want)
		}
	}
}

// A repomd.xml that does not parse, or is larger than 1 MiB, is served as
// the upstream wrote it and is no lookup source, with one event per repo
// and generation (rpm spec §4.2): its index and package files are proxied.
func TestUnreadableRepomd(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	b := u.publish(t, g1())
	bad := "<repomd><data type=\"primary\">"
	u.put(baseOS+repomdRel, bad)
	for range 2 {
		g.want(baseOS+repomdRel, http.StatusOK, bad, "")
		g.want(b.primary, http.StatusOK, b.primaryBody, cache.Passthrough)
		g.want(pkgPath(g1(), helloR1), http.StatusOK, helloR1.body, cache.Passthrough)
	}
	if ev := g.eventsWith("could not be read for lookups"); len(ev) != 1 {
		t.Errorf("events: %v", ev)
	}
	big := b.repomd + strings.Repeat("<!-- padding -->", maxRepomd/16)
	u.put(baseOS+repomdRel, big)
	g.clock.advance(6 * time.Minute)
	g.want(baseOS+repomdRel, http.StatusOK, big, cache.Miss)
	if ev := g.eventsWith("larger than"); len(ev) != 1 {
		t.Errorf("events: %v", ev)
	}
}

// dnf reads a zchunk index (primary.xml.zck) by ranges only: a range of an
// index file not held is proxied, and a .zck file its repomd.xml lists with
// a size is fetched whole and verified in the background, once, so that the
// next client's ranges are hits (rpm spec §4.3). A range fetches nothing
// more for a file the repomd.xml does not list, for another form than
// zchunk, or for an entry with no size; and the fill reads no more than the
// size, and is not tried again for the same checksum.
func TestIndexFileByRanges(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	zck, gz, nosize, long := "the zchunk primary index", "a gzip other index", "a zchunk index with no size", "short"
	rel := func(typ, body, ext string) string { return "repodata/" + hexSum(body) + "-" + typ + ".xml" + ext }
	x := repomdXML("1",
		dataFile{typ: "primary_zck", href: rel("primary", zck, ".zck"), body: zck},
		dataFile{typ: "other", href: rel("other", gz, ".gz"), body: gz},
		dataFile{typ: "filelists_zck", href: rel("filelists", nosize, ".zck"), body: nosize},
		dataFile{typ: "other_zck", href: rel("other", long, ".zck"), body: long},
	)
	x = strings.Replace(x, fmt.Sprintf("<size>%d</size>", len(nosize)), "", 1)
	u.put(baseOS+repomdRel, x)
	u.put(baseOS+rel("primary", zck, ".zck"), zck)
	u.put(baseOS+rel("other", gz, ".gz"), gz)
	u.put(baseOS+rel("filelists", nosize, ".zck"), nosize)
	u.put(baseOS+rel("other", long, ".zck"), long+" and then a great deal more than repomd.xml gives")
	u.put(baseOS+"repodata/extra.xml.zck", "extra bytes")
	g.want(baseOS+repomdRel, http.StatusOK, x, cache.Miss)

	p := baseOS + rel("primary", zck, ".zck")
	// The fill is held until the first range was answered, so that it
	// cannot commit first and make that range a hit.
	release := u.hold(p)
	resp, body := g.do(http.MethodGet, p, "Range", "bytes=0-9")
	release()
	if resp.StatusCode != http.StatusPartialContent || body != zck[:10] || resp.Header.Get(cache.CacheHeader) != string(cache.Passthrough) {
		t.Fatalf("the first range: %d %s %q", resp.StatusCode, resp.Header.Get(cache.CacheHeader), body)
	}
	eventually(t, "the index to be stored", func() bool { return g.held("up", p) })
	g.settle()
	if m := g.meta("up", p); m.Verified != "sha256" || m.SHA256 != hexSum(zck) {
		t.Errorf("sidecar %+v", m)
	}
	resp, body = g.do(http.MethodGet, p, "Range", "bytes=10-19")
	if resp.StatusCode != http.StatusPartialContent || body != zck[10:20] || resp.Header.Get(cache.CacheHeader) != string(cache.Hit) {
		t.Errorf("the next range: %d %s %q", resp.StatusCode, resp.Header.Get(cache.CacheHeader), body)
	}
	if n := u.hitsOf(p); n != 2 {
		t.Errorf("the index was fetched %d times, want the proxied range and the fill", n)
	}

	// A file longer than its size is refused, not stored, and a range of it
	// again fetches the range alone.
	lp := baseOS + rel("other", long, ".zck")
	for i := range 2 {
		g.do(http.MethodGet, lp, "Range", "bytes=0-1")
		g.settle()
		if i == 0 {
			eventually(t, "the refused fill", func() bool { return len(g.eventsWith("the upstream sent more than the 5 bytes")) == 1 })
		}
	}
	if g.held("up", lp) {
		t.Error("a file longer than its size was stored")
	}
	if n := u.hitsOf(lp); n != 3 {
		t.Errorf("the long file was fetched %d times, want two ranges and one fill", n)
	}

	// Nothing more for an unlisted file, a gzip index or an entry without
	// a size.
	for _, q := range []string{baseOS + "repodata/extra.xml.zck", baseOS + rel("other", gz, ".gz"), baseOS + rel("filelists", nosize, ".zck")} {
		g.do(http.MethodGet, q, "Range", "bytes=0-1")
		g.do(http.MethodGet, q, "Range", "bytes=0-1")
		g.settle()
		if n := u.hitsOf(q); n != 2 || g.held("up", q) {
			t.Errorf("%s: fetched %d times, stored %v: want the two ranges alone", q, n, g.held("up", q))
		}
	}
}

// A zchunk fill that failed is tried again by the first range fetchRetry
// after (rpm spec §4.3), not before; and a .zck file two roots list with
// the same checksum is filled under each root's path.
func TestZchunkFillRetried(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	zck := "the zchunk primary index"
	rel := "repodata/" + hexSum(zck) + "-primary.xml.zck"
	x := repomdXML("1", dataFile{typ: "primary_zck", href: rel, body: zck})
	const other = "9/AppStream/x86_64/os/"
	for _, root := range []string{baseOS, other} {
		u.put(root+repomdRel, x)
		u.put(root+rel, zck)
		g.want(root+repomdRel, http.StatusOK, x, "")
	}
	p := baseOS + rel
	u.setDown(true)
	g.do(http.MethodGet, p, "Range", "bytes=0-9")
	g.settle()
	eventually(t, "the failed fill", func() bool { return u.hitsOf(p) == 2 })
	u.setDown(false)
	g.do(http.MethodGet, p, "Range", "bytes=0-9")
	g.settle()
	if n := u.hitsOf(p); n != 3 || g.held("up", p) {
		t.Fatalf("within fetchRetry: fetched %d times, held %v; want the ranges alone", n, g.held("up", p))
	}
	g.clock.advance(fetchRetry)
	g.do(http.MethodGet, p, "Range", "bytes=0-9")
	eventually(t, "the index to be stored", func() bool { return g.held("up", p) })
	g.settle()
	// The other root's copy of the same file.
	g.do(http.MethodGet, other+rel, "Range", "bytes=0-9")
	eventually(t, "the other root's index to be stored", func() bool { return g.held("up", other+rel) })
	g.settle()
}

// fillSet starts a fill of each key once while it runs or after it
// succeeded, again fetchRetry after it failed, and remembers at most its
// bound of keys, the oldest forgotten first.
func TestFillSet(t *testing.T) {
	c := &clock{t: time.Date(2026, 9, 25, 12, 0, 0, 0, time.UTC)}
	s := newFillSet(2, c.now)
	for _, k := range []struct {
		key   string
		start bool
	}{{"a", true}, {"a", false}, {"b", true}, {"c", true}, {"b", false}, {"a", true}, {"c", false}, {"b", true}} {
		end, ok := s.start(k.key)
		if ok != k.start {
			t.Errorf("%s: %v, want %v", k.key, ok, k.start)
		}
		if ok {
			end(nil)
		}
	}
	if len(s.fills) != 2 || len(s.order) != 2 {
		t.Errorf("%d keys remembered", len(s.fills))
	}
	end, _ := s.start("x")
	end(errors.New("upstream down"))
	if _, ok := s.start("x"); ok {
		t.Error("a failed fill started again at once")
	}
	c.advance(fetchRetry)
	end, ok := s.start("x")
	if !ok {
		t.Fatal("a failed fill not started again after fetchRetry")
	}
	if _, ok := s.start("x"); ok {
		t.Error("a fill started again while it runs")
	}
	end(nil)
	c.advance(fetchRetry)
	if _, ok := s.start("x"); ok {
		t.Error("a fill started again after it succeeded")
	}
}
