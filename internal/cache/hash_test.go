package cache

import (
	"crypto/sha1"
	"crypto/sha512"
	"encoding/hex"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/store"
)

func sum512(body string) string {
	s := sha512.Sum512([]byte(body))
	return hex.EncodeToString(s[:])
}

func sum1(body string) string {
	s := sha1.Sum([]byte(body))
	return hex.EncodeToString(s[:])
}

// hashedPath is the /file/ route of file_test.go with Resolve giving hash as
// it is written.
func hashedPath(name, hash string) string {
	return "/file/up/" + name + "?hash=" + url.QueryEscape(hash)
}

func TestParseHash(t *testing.T) {
	h256, h512, h1 := sum("x"), sum512("x"), sum1("x")
	for _, tc := range []struct {
		in   string
		want expected
	}{
		{"", expected{}},
		{"sha256:" + h256, expected{algo: "sha256", hex: h256}},
		{"sha512:" + h512, expected{algo: "sha512", hex: h512}},
		{"sha1:" + h1, expected{algo: "sha1", hex: h1}},
		// Upper-case digits are the same hash: a pypi page may write them so,
		// and step 1 compared without case.
		{"sha256:" + strings.ToUpper(h256), expected{algo: "sha256", hex: h256}},
	} {
		got, err := parseHash(tc.in)
		if err != nil || got != tc.want {
			t.Errorf("parseHash(%q) = %+v, %v", tc.in, got, err)
		}
	}
	for _, bad := range []string{
		h256,                    // no algorithm
		"md5:" + h256[:32],      // an algorithm the fill does not check
		"SHA256:" + h256,        // algorithms are lower case, as the formats write them
		"sha256:" + h256[:63],   // too short
		"sha512:" + h256,        // a sha256 under the name of a sha512
		"sha1:" + h1 + "0",      // too long
		"sha1:" + h1[:39] + "g", // not hexadecimal
		"sha512-" + h512,        // an SRI string is the format's to convert
		"sha256:",
		":",
	} {
		if got, err := parseHash(bad); err == nil || !strings.HasPrefix(err.Error(), "cache: ") {
			t.Errorf("parseHash(%q) = %+v, %v: want an error", bad, got, err)
		}
	}
	if s := (expected{algo: "sha512", hex: h512}).String(); s != "sha512:"+h512 {
		t.Errorf("String() = %q", s)
	}
}

// A file whose index gives a sha512 or a sha1 is verified with it, and stored
// with the store's own sha256 as its content digest and the algorithm that was
// checked in Verified (npm spec §4.4). A file the index gives no hash for is
// stored with Verified empty.
func TestAFillVerifiesTheHashItIsGiven(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	body := strings.Repeat("tarball bytes ", 800)
	for _, tc := range []struct{ name, hash, verified string }{
		{"a-512.tgz", "sha512:" + sum512(body), "sha512"},
		{"a-1.tgz", "sha1:" + sum1(body), "sha1"},
		{"a-256.tgz", "sha256:" + sum(body), "sha256"},
		{"a-none.tgz", "", ""},
	} {
		g.ups["up"].serve("/files/"+tc.name, body)
		id := rawID("up", "files/pkg/"+tc.name)
		resp, got := g.prime(hashedPath(tc.name, tc.hash), id)
		if resp.StatusCode != 200 || got != body || resp.Header.Get(CacheHeader) != "miss" {
			t.Fatalf("%s: %d, %s, %d bytes", tc.name, resp.StatusCode, resp.Header.Get(CacheHeader), len(got))
		}
		m, err := g.st.Stat(ctx, id)
		if err != nil || m.SHA256 != sum(body) || m.Verified != tc.verified {
			t.Fatalf("%s: sidecar %+v, %v", tc.name, m, err)
		}
		resp, got = g.mustGet(hashedPath(tc.name, tc.hash))
		if got != body || resp.Header.Get(CacheHeader) != "hit" || resp.Header.Get("ETag") != `"`+sum(body)+`"` {
			t.Errorf("%s: hit %s, ETag %s", tc.name, resp.Header.Get(CacheHeader), resp.Header.Get("ETag"))
		}
	}
	if ev := g.events.Recent(); len(ev) != 0 {
		t.Errorf("events: %+v", ev)
	}
}

// A sha512 or a sha1 that does not match fails the fill exactly as a sha256
// does: nothing is stored, the event and the metric say why, and the client
// is never handed a body that looks right (TestHashMismatchIsNeverCached).
func TestAFillRefusesAMismatchOfEveryAlgorithm(t *testing.T) {
	sent, promised := "not what the index promised", "what the index promised"
	for i, hash := range []string{"sha512:" + sum512(promised), "sha1:" + sum1(promised)} {
		g := newRig(t, upstreamSpec{name: "up"})
		g.ups["up"].serve("/files/evil.tgz", sent)
		resp, body, err := g.getOnce(hashedPath("evil.tgz", hash))
		switch {
		case err != nil:
		case resp.StatusCode == http.StatusBadGateway && body != sent:
		default:
			t.Fatalf("%s: status %d, body %q", hash, resp.StatusCode, body)
		}
		eventually(t, "the fill to end", func() bool { return len(g.events.Recent()) > 0 })
		if g.held(rawID("up", "files/pkg/evil.tgz")) {
			t.Fatalf("%s: a download with the wrong hash must never enter the cache", hash)
		}
		eventually(t, "tmp/ to be empty", func() bool { return g.tmpIsEmpty() })
		ev := g.events.Recent()
		if len(ev) != 1 || ev[0].Level != "warn" || ev[0].Message != "hash mismatch on files/pkg/evil.tgz, discarded" {
			t.Errorf("%d: events %+v", i, ev)
		}
		var text strings.Builder
		g.reg.WriteText(&text)
		if !strings.Contains(text.String(), `kissmirror_hash_mismatch_total{repo="tools",upstream="up"} 1`) {
			t.Errorf("%d: metrics:\n%s", i, text.String())
		}
	}
}

// The error of a mismatch names the key, the digest the bytes have in the
// index's algorithm and the hash the index gave, so that the log line says
// which of the two to believe.
func TestAMismatchNamesBothHashes(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.ups["up"].serve("/files/evil.tgz", "sent")
	want, err := parseHash("sha512:" + sum512("promised"))
	if err != nil {
		t.Fatal(err)
	}
	id := rawID("up", "files/pkg/evil.tgz")
	f, err := g.eng.startFill(id, source{
		client: g.eng.client("tools", g.upstream("up")), url: g.upstream("up").URL + "files/evil.tgz", want: want,
		meta: store.Meta{Kind: store.KindFile, Name: "pkg"},
	})
	if err != nil || f == nil {
		t.Fatalf("startFill: %v, %v", f, err)
	}
	defer f.release()
	got := f.waitDone(ctx)
	wantMsg := "cache: hash mismatch on files/pkg/evil.tgz: got " + sum512("sent") + ", the index says sha512:" + sum512("promised")
	if got == nil || got.Error() != wantMsg {
		t.Errorf("error %v\nwant  %s", got, wantMsg)
	}
}

// A hash the fill cannot check is an error of the resolve, answered 502 with
// a message before the upstream is asked: a check that is silently skipped
// would store bytes nobody verified under a sidecar that says they were.
func TestAHashThatCannotBeCheckedIsA502(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.ups["up"].serve("/files/odd.tgz", "bytes")
	for _, hash := range []string{"md5:" + sum("x")[:32], "sha512:" + sum("x"), "sha1:xyz"} {
		resp, body := g.mustGet(hashedPath("odd.tgz", hash))
		if resp.StatusCode != http.StatusBadGateway || resp.Header.Get(CacheHeader) != "error" ||
			!strings.Contains(body, "hash") {
			t.Errorf("%s: %d %s %q", hash, resp.StatusCode, resp.Header.Get(CacheHeader), body)
		}
	}
	if n := g.ups["up"].totalHits(); n != 0 {
		t.Errorf("the upstream was asked %d times", n)
	}
	if g.held(rawID("up", "files/pkg/odd.tgz")) {
		t.Error("nothing may be stored")
	}
	if c := g.counts(3); c.Errors != 3 {
		t.Errorf("tallies %+v", c)
	}
}
