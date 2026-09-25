package npm

import (
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/cache"
)

// TestATarballIsFetchedOnceThenServedFromTheStore is npm spec §4.3 and §4.4:
// the document says where the tarball is and what its sha512 is, the fill
// checks it, and the store answers from then on.
func TestATarballIsFetchedOnceThenServedFromTheStore(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "npmjs"})
	u := g.ups["npmjs"]
	u.publish("lodash", published{version: "4.17.21"})
	_, body := g.get("/npm/lodash", abbrevHeader...)
	link := tarballIn(t, docOf(t, body), "4.17.21")
	path := strings.TrimPrefix(link, g.front.URL)

	resp, got := g.get(path)
	if resp.StatusCode != http.StatusOK || got != "tarball of lodash@4.17.21" || resp.Header.Get(cache.CacheHeader) != "miss" {
		t.Fatalf("miss: %d %s %q", resp.StatusCode, resp.Header.Get(cache.CacheHeader), got)
	}
	m := g.committed("npmjs", "lodash/-/lodash-4.17.21.tgz")
	if m.Verified != "sha512" || m.Name != "lodash" {
		t.Errorf("stored with %+v, want verified sha512 under the package's name", m)
	}
	resp, got = g.get(path)
	if resp.StatusCode != http.StatusOK || got != "tarball of lodash@4.17.21" || resp.Header.Get(cache.CacheHeader) != "hit" {
		t.Errorf("hit: %d %s", resp.StatusCode, resp.Header.Get(cache.CacheHeader))
	}
	// HEAD and Range are served from the store, as for a PyPI file.
	resp, _ = g.do(http.MethodHead, path, "")
	if resp.StatusCode != http.StatusOK || resp.ContentLength != int64(len("tarball of lodash@4.17.21")) {
		t.Errorf("HEAD: %d, length %d", resp.StatusCode, resp.ContentLength)
	}
	resp, got = g.get(path, "Range", "bytes=0-6")
	if resp.StatusCode != http.StatusPartialContent || got != "tarball" {
		t.Errorf("Range: %d %q", resp.StatusCode, got)
	}
	if n := u.count("/lodash/-/lodash-4.17.21.tgz"); n != 1 {
		t.Errorf("the tarball was downloaded %d times", n)
	}
	if a := g.recorded(path); len(a) != 4 || a[0].out.Result != cache.Miss || a[1].out.Result != cache.Hit {
		t.Errorf("recorded %+v", a)
	}
}

// TestTheLockfileCase is npm spec §4.3: npm ci reads tarball URLs from the
// lockfile and asks for no document, so the mirror fetches one itself to
// know where the tarball is and what it must hash to.
func TestTheLockfileCase(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "npmjs"})
	u := g.ups["npmjs"]
	u.publish("@types/node", published{version: "20.1.0"})
	resp, got := g.get("/npm/@types/node/-/node-20.1.0.tgz")
	if resp.StatusCode != http.StatusOK || got != "tarball of @types/node@20.1.0" {
		t.Fatalf("%d %q", resp.StatusCode, got)
	}
	if m := g.committed("npmjs", "@types/node/-/node-20.1.0.tgz"); m.Verified != "sha512" {
		t.Errorf("verified %q", m.Verified)
	}
	docs := u.requests("/@types/node")
	if len(docs) != 1 || !strings.Contains(docs[0].accept, installAccept) {
		t.Errorf("the document was asked for %+v, want once, abbreviated", docs)
	}
	// The document it read is the one installs read: it is stored, and the
	// next install's metadata request is a hit.
	g.committed("npmjs", "@types/node/-/abbrev")
	resp, _ = g.get("/npm/@types%2fnode", abbrevHeader...)
	if resp.Header.Get(cache.CacheHeader) != "hit" {
		t.Errorf("the document after a lockfile install: %s", resp.Header.Get(cache.CacheHeader))
	}
}

func TestTheHashTheFillChecks(t *testing.T) {
	for _, c := range []struct {
		hashes   hashes
		verified string
	}{
		{withBoth, "sha512"},
		{withSHA512, "sha512"},
		{withSHA1, "sha1"},
		{withNeither, ""},
	} {
		g := newRig(t, upstreamSpec{name: "npmjs"})
		g.ups["npmjs"].publish("pkg", published{version: "1.0.0", hashes: c.hashes})
		resp, got := g.get("/npm/pkg/-/pkg-1.0.0.tgz")
		if resp.StatusCode != http.StatusOK || got != "tarball of pkg@1.0.0" {
			t.Fatalf("hashes %d: %d %q", c.hashes, resp.StatusCode, got)
		}
		if m := g.committed("npmjs", "pkg/-/pkg-1.0.0.tgz"); m.Verified != c.verified {
			t.Errorf("hashes %d: verified %q, want %q", c.hashes, m.Verified, c.verified)
		}
	}
}

// TestAVersionWithoutAHashIsNamedOnce is npm spec §4.4: stored unverified,
// with an info event naming the package once per name per start.
func TestAVersionWithoutAHashIsNamedOnce(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "npmjs"})
	g.ups["npmjs"].publish("old-pkg", published{version: "0.1.0", hashes: withNeither}, published{version: "0.2.0", hashes: withNeither})
	g.get("/npm/old-pkg/-/old-pkg-0.1.0.tgz")
	g.get("/npm/old-pkg/-/old-pkg-0.2.0.tgz")
	g.committed("npmjs", "old-pkg/-/old-pkg-0.2.0.tgz")
	if ev := g.eventsSaying("old-pkg"); len(ev) != 1 || ev[0].Level != "info" {
		t.Errorf("events %+v, want one info event naming old-pkg", g.events.Recent())
	}
}

// TestAMismatchIsNeverStored is npm spec §4.4 and acceptance criterion 5:
// the tarball does not match the document, the client gets a 502, the
// store keeps nothing; and a good copy already held keeps serving whatever
// the upstream does to the file afterwards.
func TestAMismatchIsNeverStored(t *testing.T) {
	for _, h := range []hashes{withWrongSHA512, withWrongSHA1} {
		g := newRig(t, upstreamSpec{name: "npmjs"})
		g.ups["npmjs"].publish("pkg", published{version: "1.0.0", hashes: h})
		// The first bytes may already be on their way when the hash is
		// checked, which is at the end: the connection is then cut, and
		// the client never sees the last byte of a body that is wrong.
		if status, err := g.try(http.MethodGet, "/npm/pkg/-/pkg-1.0.0.tgz"); err == nil && status == http.StatusOK {
			t.Errorf("hashes %d: a tarball that does not match its document was delivered whole", h)
		}
		g.settle()
		if g.held("npmjs", "pkg/-/pkg-1.0.0.tgz") {
			t.Errorf("hashes %d: a tarball that does not match its document was stored", h)
		}
		if len(g.eventsSaying("hash mismatch")) == 0 {
			t.Errorf("hashes %d: no event: %+v", h, g.events.Recent())
		}
	}

	g := newRig(t, upstreamSpec{name: "npmjs"})
	u := g.ups["npmjs"]
	u.publish("pkg", published{version: "1.0.0"})
	g.get("/npm/pkg/-/pkg-1.0.0.tgz")
	g.committed("npmjs", "pkg/-/pkg-1.0.0.tgz")
	u.alter("/pkg/-/pkg-1.0.0.tgz", []byte("altered"))
	resp, got := g.get("/npm/pkg/-/pkg-1.0.0.tgz")
	if resp.StatusCode != http.StatusOK || got != "tarball of pkg@1.0.0" || resp.Header.Get(cache.CacheHeader) != "hit" {
		t.Errorf("the good copy: %d %q", resp.StatusCode, got)
	}
}

func TestAFileNoDocumentListsIsNotFound(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "npmjs"})
	u := g.ups["npmjs"]
	u.publish("pkg", published{version: "1.0.0"})
	resp, _ := g.get("/npm/pkg/-/pkg-9.9.9.tgz")
	if resp.StatusCode != http.StatusNotFound || resp.Header.Get(cache.CacheHeader) != "notfound" {
		t.Errorf("an unlisted file: %d %s", resp.StatusCode, resp.Header.Get(cache.CacheHeader))
	}
	// The document was fetched for the first request, which is as fresh as
	// it gets, and then not asked about again for ten seconds: an unknown
	// file name cannot be used to hammer the upstream (step-1 spec §8.4).
	for i := 0; i < 3; i++ {
		g.get("/npm/pkg/-/pkg-9.9.9.tgz")
	}
	if n := u.count("/pkg"); n != 1 {
		t.Errorf("the document was asked %d times, want once", n)
	}
	// Past the floor, one more request is one revalidation, in case the
	// file was published since.
	g.clock.advance(11 * time.Second)
	g.get("/npm/pkg/-/pkg-9.9.9.tgz")
	if reqs := u.requests("/pkg"); len(reqs) != 2 || reqs[1].ifNoneMatch == "" {
		t.Errorf("the document was asked %+v, want one revalidation more", reqs)
	}
	if n := u.count("/pkg/-/pkg-9.9.9.tgz"); n != 0 {
		t.Errorf("the upstream was asked for a file no document lists")
	}
	resp, _ = g.get("/npm/unknown/-/unknown-1.0.0.tgz")
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("a package nobody has: %d", resp.StatusCode)
	}
}

// TestAFileJustPublishedIsFound: a lockfile made a minute ago can name a
// version a fresh document does not list yet; the document is revalidated
// once and the version is found.
func TestAFileJustPublishedIsFound(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "npmjs"})
	u := g.ups["npmjs"]
	u.publish("pkg", published{version: "1.0.0"})
	g.get("/npm/pkg", abbrevHeader...)
	g.committed("npmjs", "pkg/-/abbrev")
	g.clock.advance(11 * time.Second) // past the ten-second floor of a forced revalidation
	u.publish("pkg", published{version: "1.0.0"}, published{version: "1.1.0"})
	resp, got := g.get("/npm/pkg/-/pkg-1.1.0.tgz")
	if resp.StatusCode != http.StatusOK || got != "tarball of pkg@1.1.0" {
		t.Errorf("%d %q", resp.StatusCode, got)
	}
}

// TestTheUpstreamsAreTriedInOrder is npm spec §4.3 and §5.3 with two open
// upstreams: the first whose document lists the file wins, and once the
// mirror knows where a tarball comes from, a hit reads no document.
func TestTheUpstreamsAreTriedInOrder(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "first"}, upstreamSpec{name: "second"})
	first, second := g.ups["first"], g.ups["second"]
	second.publish("only-second", published{version: "1.0.0"})
	first.publish("both", published{version: "1.0.0"})
	second.publish("both", published{version: "1.0.0"})

	resp, got := g.get("/npm/only-second/-/only-second-1.0.0.tgz")
	if resp.StatusCode != http.StatusOK || got != "tarball of only-second@1.0.0" {
		t.Fatalf("%d %q", resp.StatusCode, got)
	}
	g.committed("second", "only-second/-/only-second-1.0.0.tgz")
	resp, _ = g.get("/npm/both/-/both-1.0.0.tgz")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("both: %d", resp.StatusCode)
	}
	g.committed("first", "both/-/both-1.0.0.tgz")
	if second.count("/both/-/both-1.0.0.tgz") != 0 {
		t.Error("the second upstream served a file the first one lists")
	}
	before := len(first.requests("")) + len(second.requests(""))
	for _, p := range []string{"/npm/only-second/-/only-second-1.0.0.tgz", "/npm/both/-/both-1.0.0.tgz"} {
		resp, _ := g.get(p)
		if resp.Header.Get(cache.CacheHeader) != "hit" {
			t.Errorf("%s: %s", p, resp.Header.Get(cache.CacheHeader))
		}
	}
	if after := len(first.requests("")) + len(second.requests("")); after != before {
		t.Errorf("the hits asked the upstreams %d times", after-before)
	}
}

// TestAnUpstreamThatFailsStopsTheSearch: the order is a security decision
// (npm spec §5.3), so a first upstream that cannot answer is not skipped in
// favour of the next one.
func TestAnUpstreamThatFailsStopsTheSearch(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "first"}, upstreamSpec{name: "second"})
	g.ups["first"].handle("/pkg", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "down", http.StatusInternalServerError)
	})
	g.ups["second"].publish("pkg", published{version: "1.0.0"})
	resp, _ := g.get("/npm/pkg/-/pkg-1.0.0.tgz")
	if resp.StatusCode != http.StatusBadGateway {
		t.Errorf("status %d", resp.StatusCode)
	}
	if n := g.ups["second"].count("/pkg/-/pkg-1.0.0.tgz"); n != 0 {
		t.Errorf("the second upstream served the file while the first was down")
	}
}

func TestAPinnedTarballComesFromItsUpstream(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "internal", names: []string{"@myco/*"}}, upstreamSpec{name: "npmjs"})
	g.ups["internal"].publish("@myco/lib", published{version: "1.0.0"})
	g.ups["npmjs"].publish("@myco/lib", published{version: "1.0.0"})
	resp, _ := g.get("/npm/@myco%2Flib/-/lib-1.0.0.tgz")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%d", resp.StatusCode)
	}
	g.committed("internal", "@myco/lib/-/lib-1.0.0.tgz")
	if n := len(g.ups["npmjs"].requests("")); n != 0 {
		t.Errorf("the public registry was asked %d times for a pinned scope", n)
	}
}

func TestAnIntegrityThatDoesNotReadIsRefused(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "npmjs"})
	u := g.ups["npmjs"]
	u.setDoc("bad", `{"name":"bad","versions":{"1.0.0":{"dist":{"tarball":"`+u.URL+`/bad/-/bad-1.0.0.tgz","integrity":"sha512-not*base64"}}}}`)
	u.alter("/bad/-/bad-1.0.0.tgz", []byte("x"))
	resp, _ := g.get("/npm/bad/-/bad-1.0.0.tgz")
	if resp.StatusCode != http.StatusBadGateway {
		t.Errorf("status %d", resp.StatusCode)
	}
	if u.count("/bad/-/bad-1.0.0.tgz") != 0 || g.held("npmjs", "bad/-/bad-1.0.0.tgz") {
		t.Error("a tarball whose integrity cannot be read was fetched")
	}
}

func TestHashOf(t *testing.T) {
	sum := sha512.Sum512([]byte("x"))
	hex512 := hex.EncodeToString(sum[:])
	sum2 := sha256.Sum256([]byte("x"))
	hex256 := hex.EncodeToString(sum2[:])
	for _, c := range []struct {
		integrity, shasum, want string
		ok                      bool
	}{
		{sri512([]byte("x")), "", "sha512:" + hex512, true},
		// The strongest of several, whatever their order; options after
		// "?" are part of SRI and say nothing about the digest.
		{"sha1-AAAA " + sri512([]byte("x")) + "?foo", "", "sha512:" + hex512, true},
		{"sha384-" + strings.Repeat("A", 64) + " " + sri512([]byte("x")), "", "sha512:" + hex512, true},
		// An SRI string without sha512 leaves the choice to shasum.
		{"sha1-" + "C+7Hteo/D9vJXQ3UfzxbwnXaijM=", "0BEEC7B5EA3F0FDBC95D0DD47F3C5BC275DA8A33", "sha1:0beec7b5ea3f0fdbc95d0dd47f3c5bc275da8a33", true},
		{"", "0beec7b5ea3f0fdbc95d0dd47f3c5bc275da8a33", "sha1:0beec7b5ea3f0fdbc95d0dd47f3c5bc275da8a33", true},
		{"", "", "", true},
		// An SRI sha256 is the engine's sha256 (review 1 M6): after sha512,
		// before shasum.
		{sri256([]byte("x")), "", "sha256:" + hex256, true},
		{sri256([]byte("x")) + " " + sri512([]byte("x")), "", "sha512:" + hex512, true},
		{sri256([]byte("x")), "0beec7b5ea3f0fdbc95d0dd47f3c5bc275da8a33", "sha256:" + hex256, true},
		{"sha256-" + strings.Repeat("A", 44), "", "", false},
		{"sha256-not*base64", "0beec7b5ea3f0fdbc95d0dd47f3c5bc275da8a33", "", false},
		// Unpadded base64 is still base64.
		{strings.TrimRight(sri512([]byte("x")), "="), "", "sha512:" + hex512, true},
		{"sha512-not*base64", "", "", false},
		{"sha512-AAAA", "", "", false},
		{"", "xyz", "", false},
		{"", strings.Repeat("a", 64), "", false},
	} {
		got, err := hashOf(c.integrity, c.shasum)
		if (err == nil) != c.ok || got != c.want {
			t.Errorf("hashOf(%q, %q) = %q, %v; want %q, ok %v", c.integrity, c.shasum, got, err, c.want, c.ok)
		}
	}
}

func sri256(b []byte) string {
	s := sha256.Sum256(b)
	return "sha256-" + base64.StdEncoding.EncodeToString(s[:])
}

// TestATarballWithASHA256IntegrityIsVerified is review 1 M6: a registry that
// writes a sha256 SRI alone gets its tarballs checked against it.
func TestATarballWithASHA256IntegrityIsVerified(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "npmjs"})
	u := g.ups["npmjs"]
	good, bad := []byte("tarball of s@1.0.0"), []byte("tarball of s@1.0.1")
	u.alter("/s/-/s-1.0.0.tgz", good)
	u.alter("/s/-/s-1.0.1.tgz", bad)
	u.setDoc("s", `{"name":"s","versions":{
	  "1.0.0":{"dist":{"tarball":"`+u.URL+`/s/-/s-1.0.0.tgz","integrity":"`+sri256(good)+`"}},
	  "1.0.1":{"dist":{"tarball":"`+u.URL+`/s/-/s-1.0.1.tgz","integrity":"`+sri256([]byte("something else"))+`"}}}}`)
	resp, got := g.get("/npm/s/-/s-1.0.0.tgz")
	if resp.StatusCode != http.StatusOK || got != string(good) {
		t.Fatalf("%d %q", resp.StatusCode, got)
	}
	if m := g.committed("npmjs", "s/-/s-1.0.0.tgz"); m.Verified != "sha256" {
		t.Errorf("stored with verified %q, want sha256", m.Verified)
	}
	g.try(http.MethodGet, "/npm/s/-/s-1.0.1.tgz")
	g.settle()
	if g.held("npmjs", "s/-/s-1.0.1.tgz") {
		t.Error("a tarball whose sha256 does not match was stored")
	}
}

// TestListedReadsTheDocumentTheWayTheRewriteDoes is re-review 1 N2: the
// version a tarball is fetched for is the one the document advertises,
// its keys matched exactly and the last of equal keys winning, as the
// rewrite reads them, where encoding/json's struct decoding folded case
// and merged duplicates.
func TestListedReadsTheDocumentTheWayTheRewriteDoes(t *testing.T) {
	sha := strings.Repeat("a", 40)
	for _, c := range []struct{ what, doc, url, shasum string }{
		{"a key in another case is another key",
			`{"versions":{"1.0.0":{"dist":{"tarball":"https://registry.example/x/-/x-1.0.0.tgz","shasum":"` + sha + `"}}},` +
				`"Versions":{"1.0.0":{"dist":{"tarball":"https://registry.example/other/x-1.0.0.tgz"}}}}`,
			"https://registry.example/x/-/x-1.0.0.tgz", sha},
		{"the last versions wins",
			`{"versions":{"1.0.0":{"dist":{"tarball":"https://registry.example/first/x-1.0.0.tgz"}}},` +
				`"versions":{"1.0.0":{"dist":{"tarball":"https://registry.example/last/x-1.0.0.tgz"}}}}`,
			"https://registry.example/last/x-1.0.0.tgz", ""},
		{"the last of a version wins",
			`{"versions":{"1.0.0":{"dist":{"tarball":"https://registry.example/first/x-1.0.0.tgz"}},` +
				`"1.0.0":{"dist":{"tarball":"https://registry.example/last/x-1.0.0.tgz"}}}}`,
			"https://registry.example/last/x-1.0.0.tgz", ""},
		{"the last dist wins whole",
			`{"versions":{"1.0.0":{"dist":{"tarball":"https://registry.example/first/x-1.0.0.tgz","shasum":"` + sha + `"},` +
				`"dist":{"tarball":"https://registry.example/last/x-1.0.0.tgz"}}}}`,
			"https://registry.example/last/x-1.0.0.tgz", ""},
		{"escapes are read",
			`{"versions":{"1.0.0":{"dist":{"tarball":"https://registry.example/x/-/x-1.0.0.tgz","shasum":"` + sha + `"}}}}`,
			"https://registry.example/x/-/x-1.0.0.tgz", sha},
		{"a later null versions lists nothing",
			`{"versions":{"1.0.0":{"dist":{"tarball":"https://registry.example/x/-/x-1.0.0.tgz"}}},"versions":null}`, "", ""},
		{"a tarball that is not a string lists nothing",
			`{"versions":{"1.0.0":{"dist":{"tarball":1}}}}`, "", ""},
		{"a shasum that is not a string lists nothing",
			`{"versions":{"1.0.0":{"dist":{"tarball":"https://registry.example/x/-/x-1.0.0.tgz","shasum":1}}}}`, "", ""},
	} {
		v, ok, err := listed([]byte(c.doc), "x", "x-1.0.0.tgz", docURL, nil)
		if err != nil || ok != (c.url != "") || v.url != c.url || v.shasum != c.shasum {
			t.Errorf("%s: %+v %v %v", c.what, v, ok, err)
		}
		if !ok {
			continue
		}
		// And it is the version the rewrite advertises.
		d, err := rewrite([]byte(c.doc), "x", docURL, nil)
		if err != nil || !strings.Contains(string(expand(d.body, base)), "x-1.0.0.tgz") {
			t.Errorf("%s: the rewrite does not advertise it: %v", c.what, err)
		}
	}
	for _, doc := range []string{`{"versions":[]}`, `{"versions":1,"versions":{}}`, `[]`, `{"versions":`} {
		if _, _, err := listed([]byte(doc), "x", "x-1.0.0.tgz", docURL, nil); err == nil {
			t.Errorf("%s: no error", doc)
		}
	}
	if _, ok, err := listed([]byte(`{}`), "x", "x-1.0.0.tgz", docURL, nil); ok || err != nil {
		t.Errorf("no versions: %v %v", ok, err)
	}
}

// TestListedCopiesNothingOfTheDocument is re-review 1 N2: a tarball miss
// reads the document where it lies, allocating an index of its versions
// and each version's tarball URL, parsed, and not a copy of it, outside the
// render slots as it is. The copy alone would be the whole document; the
// bound is half of it.
func TestListedCopiesNothingOfTheDocument(t *testing.T) {
	var b strings.Builder
	b.WriteString(`{"name":"x","versions":{`)
	const versions = 1000
	for i := range versions {
		if i > 0 {
			b.WriteString(",")
		}
		v := "1.0." + strconv.Itoa(i)
		b.WriteString(`"` + v + `":{"name":"x","version":"` + v + `","dependencies":{"a":"` + strings.Repeat("1", 2000) + `"},` +
			`"dist":{"tarball":"https://registry.example/x/-/x-` + v + `.tgz","shasum":"` + strings.Repeat("a", 40) + `"}}`)
	}
	b.WriteString(`}}`)
	doc := []byte(b.String())
	if _, ok, err := listed(doc, "x", "x-1.0.999.tgz", docURL, nil); !ok || err != nil {
		t.Fatalf("not listed: %v", err)
	}
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	v, ok, err := listed(doc, "x", "x-1.0.999.tgz", docURL, nil)
	runtime.ReadMemStats(&after)
	allocated := after.TotalAlloc - before.TotalAlloc
	t.Logf("document %d bytes: %d bytes allocated", len(doc), allocated)
	if !ok || err != nil || !strings.HasSuffix(v.url, "/x-1.0.999.tgz") {
		t.Fatalf("%+v %v %v", v, ok, err)
	}
	if bound := uint64(len(doc) / 2); allocated > bound {
		t.Errorf("finding one tarball in a %d-byte document allocated %d bytes, over %d", len(doc), allocated, bound)
	}
}
