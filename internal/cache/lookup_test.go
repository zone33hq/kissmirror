package cache

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/store"
)

// /raw/<path> is a raw file, looked up over the candidates of the repo;
// /list/<path> is a directory listing, which is only ever proxied.
func init() {
	testRoutes["/raw/"] = func(g *rig, w http.ResponseWriter, r *http.Request, rest string) {
		g.eng.ServeRevalidated(w, r, rawRequest(g, rest))
	}
	testRoutes["/list/"] = func(g *rig, w http.ResponseWriter, r *http.Request, rest string) {
		g.eng.ServePassthrough(w, r, rawRequest(g, rest))
	}
}

func rawRequest(g *rig, path string) LookupRequest {
	return LookupRequest{
		Repo: g.repo, Name: path, Key: path, Kind: store.KindRaw,
		URL: func(up *config.Upstream) string { return up.URL + path },
	}
}

func TestRevalidation(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	up := g.ups["up"]
	up.serve("/dist/node.tar.gz", "version one")

	resp, body := g.prime("/raw/dist/node.tar.gz", rawID("up", "dist/node.tar.gz"))
	if body != "version one" || resp.Header.Get(CacheHeader) != "miss" {
		t.Fatalf("%q %s", body, resp.Header.Get(CacheHeader))
	}
	resp, _ = g.mustGet("/raw/dist/node.tar.gz")
	if resp.Header.Get(CacheHeader) != "hit" || resp.Header.Get("Last-Modified") != "Wed, 29 May 2024 15:37:47 GMT" || resp.Header.Get("Cache-Control") != "" {
		t.Fatalf("a raw hit carries the upstream's Last-Modified and no Cache-Control: %v", resp.Header)
	}
	if up.hitsOf("/dist/node.tar.gz") != 1 {
		t.Fatal("a fresh object is served without asking the upstream")
	}

	// Past the ttl the upstream is asked with the stored validators; a 304
	// confirms the copy.
	g.advance(2 * time.Hour)
	resp, body = g.mustGet("/raw/dist/node.tar.gz")
	if body != "version one" || resp.Header.Get(CacheHeader) != "hit" || up.hitsOf("/dist/node.tar.gz") != 2 {
		t.Fatalf("%q %s, %d requests", body, resp.Header.Get(CacheHeader), up.hitsOf("/dist/node.tar.gz"))
	}
	if up.lastRequest().Header.Get("If-None-Match") == "" || up.lastRequest().Header.Get("If-Modified-Since") == "" {
		t.Errorf("the revalidation must be conditional: %v", up.lastRequest().Header)
	}
	if m, _ := g.st.Stat(ctx, rawID("up", "dist/node.tar.gz")); !m.CheckedAt.Equal(g.clock.now()) {
		t.Errorf("a 304 bumps checked_at: %v", m.CheckedAt)
	}
	g.mustGet("/raw/dist/node.tar.gz")
	if up.hitsOf("/dist/node.tar.gz") != 2 {
		t.Error("the confirmed copy is fresh again")
	}

	// The upstream has a new version: a 200 replaces the object.
	up.serve("/dist/node.tar.gz", "version two, longer")
	g.advance(2 * time.Hour)
	resp, body = g.mustGet("/raw/dist/node.tar.gz")
	if body != "version two, longer" || resp.Header.Get(CacheHeader) != "miss" {
		t.Fatalf("%q %s", body, resp.Header.Get(CacheHeader))
	}
	eventually(t, "the replacement", func() bool {
		m, err := g.st.Stat(ctx, rawID("up", "dist/node.tar.gz"))
		return err == nil && m.Size == int64(len("version two, longer"))
	})
	if resp, body = g.mustGet("/raw/dist/node.tar.gz"); body != "version two, longer" || resp.Header.Get(CacheHeader) != "hit" {
		t.Fatalf("after the replacement: %q %s", body, resp.Header.Get(CacheHeader))
	}
}

// An upstream 404 is an answer, not an outage: the copy goes, and the answer
// is remembered for not_found_ttl.
func TestNotFoundIsAnAnswer(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	up := g.ups["up"]
	up.serve("/removed.tar.gz", "malware")
	g.prime("/raw/removed.tar.gz", rawID("up", "removed.tar.gz"))

	up.remove("/removed.tar.gz")
	g.advance(2 * time.Hour)
	resp, _ := g.mustGet("/raw/removed.tar.gz")
	if resp.StatusCode != http.StatusNotFound || g.held(rawID("up", "removed.tar.gz")) {
		t.Fatalf("%d, held=%v", resp.StatusCode, g.held(rawID("up", "removed.tar.gz")))
	}
	if _, ok, _ := g.ix.Get("tools", "up", "removed.tar.gz"); ok {
		t.Error("the index row must go with the object")
	}

	g.settle() // so that the next requests cannot join the fill that answered
	before := up.hitsOf("/removed.tar.gz")
	g.mustGet("/raw/removed.tar.gz")
	if up.hitsOf("/removed.tar.gz") != before {
		t.Error("a fresh negative entry answers without asking")
	}
	g.advance(11 * time.Minute)
	g.mustGet("/raw/removed.tar.gz")
	if up.hitsOf("/removed.tar.gz") != before+1 {
		t.Error("after not_found_ttl the upstream is asked again")
	}
	var text strings.Builder
	g.reg.WriteText(&text)
	if !strings.Contains(text.String(), `kissmirror_negative_cache_hits_total{repo="tools"} 1`) ||
		!strings.Contains(text.String(), "kissmirror_negative_cache_entries 1") {
		t.Errorf("metrics:\n%s", text.String())
	}
}

// Only a clean 404 moves to the next upstream; an error never does, unless
// the last known answer of that upstream was "not found".
func TestFallThroughAndLastKnownAnswer(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "first"}, upstreamSpec{name: "second"})
	first, second := g.ups["first"], g.ups["second"]
	second.serve("/tool.tar.gz", "from second")

	resp, body := g.mustGet("/raw/tool.tar.gz")
	if body != "from second" || first.hitsOf("/tool.tar.gz") != 1 {
		t.Fatalf("a 404 of the first upstream moves on: %q %v", body, resp.Header)
	}
	// The last byte reaches the client just before the commit.
	eventually(t, "the commit", func() bool { return g.held(rawID("second", "tool.tar.gz")) })

	// The first upstream goes down and its negative entry expires: its last
	// known answer is still "not found", so the lookup moves on.
	first.setDown(true)
	g.advance(30 * time.Minute)
	if _, body = g.mustGet("/raw/tool.tar.gz"); body != "from second" {
		t.Fatalf("the last known answer of the first upstream was a 404: %q", body)
	}

	// A name nobody asked for while the first upstream was up: no answer is
	// known, the lookup stops, and the second upstream is never asked.
	second.serve("/other.tar.gz", "must not be served")
	resp, _ = g.mustGet("/raw/other.tar.gz")
	if resp.StatusCode != http.StatusBadGateway || resp.Header.Get(CacheHeader) != "error" {
		t.Fatalf("%d %s", resp.StatusCode, resp.Header.Get(CacheHeader))
	}
	if second.hitsOf("/other.tar.gz") != 0 {
		t.Fatal("an outage must never change which upstream answers")
	}
}

// A pinned name never reaches another upstream, including while its own
// upstream is down.
func TestPinsUnderOutage(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "internal", names: []string{"acme/*"}}, upstreamSpec{name: "public"})
	internal, public := g.ups["internal"], g.ups["public"]
	internal.serve("/acme/tool.tar.gz", "internal build")
	public.serve("/acme/tool.tar.gz", "a squatter's build")
	public.serve("/open/tool.tar.gz", "public build")

	if _, body := g.prime("/raw/acme/tool.tar.gz", rawID("internal", "acme/tool.tar.gz")); body != "internal build" {
		t.Fatalf("%q", body)
	}
	if _, body := g.mustGet("/raw/open/tool.tar.gz"); body != "public build" || internal.hitsOf("/open/tool.tar.gz") != 0 {
		t.Fatalf("an upstream with names is asked for nothing else: %q", body)
	}
	internal.setDown(true)
	resp, _ := g.mustGet("/raw/acme/new.tar.gz")
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("a pinned name with its upstream down: %d", resp.StatusCode)
	}
	g.advance(2 * time.Hour)
	if resp, body := g.mustGet("/raw/acme/tool.tar.gz"); body != "internal build" || resp.Header.Get(CacheHeader) != "stale" {
		t.Fatalf("the held copy is served stale: %q %s", body, resp.Header.Get(CacheHeader))
	}
	if public.hitsOf("/acme/tool.tar.gz")+public.hitsOf("/acme/new.tar.gz") != 0 {
		t.Fatal("a pinned name reached the public upstream")
	}
}

// With the upstream down, held copies are served stale, and once the breaker
// is open the network is not even tried.
func TestStaleAndBreaker(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	up := g.ups["up"]
	up.serve("/a.tar.gz", "held copy")
	g.prime("/raw/a.tar.gz", rawID("up", "a.tar.gz"))
	g.advance(2 * time.Hour)
	up.setDown(true)

	for i := 0; i < 5; i++ {
		resp, body := g.mustGet("/raw/a.tar.gz")
		if body != "held copy" || resp.Header.Get(CacheHeader) != "stale" {
			t.Fatalf("request %d: %q %s", i, body, resp.Header.Get(CacheHeader))
		}
	}
	hits := up.hitsOf("/a.tar.gz")
	resp, body := g.mustGet("/raw/a.tar.gz")
	if body != "held copy" || resp.Header.Get(CacheHeader) != "stale" || up.hitsOf("/a.tar.gz") != hits {
		t.Fatalf("with the breaker open the upstream is not asked: %d then %d requests", hits, up.hitsOf("/a.tar.gz"))
	}
	if c := g.counts(7); c.Stale != 6 || c.UpstreamErrors != 5 {
		t.Errorf("tallies %+v", c)
	}

	// 30 seconds later one probe goes through; the upstream is back.
	up.setDown(false)
	g.advance(31 * time.Second)
	if resp, _ := g.mustGet("/raw/a.tar.gz"); resp.Header.Get(CacheHeader) != "hit" {
		t.Fatalf("after the probe: %s", resp.Header.Get(CacheHeader))
	}
	// The failures are announced once, then the breaker opening, then its
	// closing. Newest first. The breaker closes at the headers of the probe,
	// so that the requests behind it are not held for the length of its body;
	// the fill is settled all the same, so that nothing is still running.
	g.settle()
	ev := g.events.Recent()
	if len(ev) != 3 || ev[0].Level != "info" || ev[1].Level != "warn" || ev[2].Level != "warn" {
		t.Errorf("one run of failures, one opening and one closing: %+v", ev)
	}
}

// P1, found by the demo's Act 3: the network dies under a pooled HTTP/2
// connection, and a held object that must be revalidated is asked for. The
// revalidation used to go down the dead connection and wait the whole header
// timeout, 30 s, before the stale answer (and once per attempt of the page).
// The client's health check finds the connection dead within 20 s of its
// last frame (upstream.pingAfter + pingTimeout, 5 s + 15 s), the retries dial
// and fail at once, and the stale answer follows; the request after it
// dials, fails at once, and is answered stale well under a second. The test
// runs on the real durations, which it is about: it takes up to 20 s, so
// `go test -short` skips it.
func TestACutNetworkIsAnsweredStaleWithoutWaitingTheHeaderTimeout(t *testing.T) {
	if testing.Short() {
		t.Skip("runs on the client's real health-check durations, up to 20 s")
	}
	g := newRig(t, upstreamSpec{name: "up", tls: true, h2: true})
	up := g.ups["up"]
	up.serve("/a.tar.gz", "held copy")
	g.prime("/raw/a.tar.gz", rawID("up", "a.tar.gz"))
	if r := up.lastRequest(); r.ProtoMajor != 2 {
		t.Fatalf("the fill went over %s, want HTTP/2", r.Proto)
	}
	g.advance(2 * time.Hour)
	up.cut()

	start := time.Now()
	resp, body := g.mustGet("/raw/a.tar.gz")
	if body != "held copy" || resp.Header.Get(CacheHeader) != "stale" {
		t.Fatalf("the held copy is served stale: %q %s", body, resp.Header.Get(CacheHeader))
	}
	// 20 s, and room for a loaded machine; the header timeout alone is 30 s.
	if took := time.Since(start); took > 25*time.Second {
		t.Fatalf("the stale answer came after %s", took)
	}

	start = time.Now()
	resp, body = g.mustGet("/raw/a.tar.gz")
	if body != "held copy" || resp.Header.Get(CacheHeader) != "stale" {
		t.Fatalf("the held copy is served stale: %q %s", body, resp.Header.Get(CacheHeader))
	}
	if took := time.Since(start); took > time.Second {
		t.Fatalf("the second stale answer came after %s", took)
	}
}

// An open breaker must not queue for a download slot: the answer is known
// before the queue, and a held copy is served at once even while every slot
// is taken by a long download.
func TestAnOpenBreakerDoesNotWaitForASlot(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.eng.slots[clientKey{"tools", "up"}] = make(chan struct{}, 1)
	up := g.ups["up"]
	up.serve("/held.bin", "held copy")
	g.prime("/raw/held.bin", rawID("up", "held.bin"))
	g.advance(2 * time.Hour)

	release := make(chan struct{})
	defer close(release)
	up.handle("/big.bin", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "100")
		io.WriteString(w, "start")
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})
	// The download takes the only slot and keeps it. Its first bytes reaching
	// this client prove that its own request was counted: what follows cannot
	// have its successes and its failures the wrong way round.
	long, err := http.Get(g.front.URL + "/raw/big.bin")
	if err != nil {
		t.Fatal(err)
	}
	defer long.Body.Close()
	if _, err := io.ReadFull(long.Body, make([]byte, len("start"))); err != nil {
		t.Fatalf("the long download must have started: %v", err)
	}

	// Five failures through a path that needs no slot open the breaker.
	up.setDown(true)
	for i := 0; i < 5; i++ {
		g.do(http.MethodHead, "/raw/nothing"+formatInt(int64(i)))
	}
	if !g.eng.client("tools", g.upstream("up")).BreakerOpen() {
		t.Fatal("the breaker must be open")
	}
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(cctx, http.MethodGet, g.front.URL+"/raw/held.bin", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("the held copy must be served without waiting for the slot: %v", err)
	}
	defer resp.Body.Close()
	if resp.Header.Get(CacheHeader) != "stale" {
		t.Fatalf("answered %s", resp.Header.Get(CacheHeader))
	}
}

func TestDenyList(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.repo.Deny = []string{"*.exe"}
	g.ups["up"].serve("/setup.exe", "binary")
	resp, _ := g.mustGet("/raw/setup.exe")
	if resp.StatusCode != http.StatusForbidden || resp.Header.Get(CacheHeader) != "denied" || g.ups["up"].hitsOf("/setup.exe") != 0 {
		t.Fatalf("%d %s", resp.StatusCode, resp.Header.Get(CacheHeader))
	}
	if g.counts(1).Denied != 1 {
		t.Error("a refusal is counted")
	}
}

// A Range on something that is not held passes through; on a stale copy the
// revalidation happens first and the range is answered from the store.
func TestRawRangeAndHead(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "first"}, upstreamSpec{name: "second"})
	g.ups["second"].serve("/f.bin", "0123456789")

	resp, body := g.mustGet("/raw/f.bin", "Range", "bytes=0-3")
	if resp.StatusCode != http.StatusPartialContent || body != "0123" || resp.Header.Get(CacheHeader) != "passthrough" {
		t.Fatalf("%d %q %s", resp.StatusCode, body, resp.Header.Get(CacheHeader))
	}
	if g.held(rawID("second", "f.bin")) {
		t.Fatal("a pass-through caches nothing")
	}
	g.prime("/raw/f.bin", rawID("second", "f.bin"))
	g.ups["second"].serve("/f.bin", "abcdefghij")
	g.advance(2 * time.Hour)
	// The refresh runs for everybody else; this request is answered by the
	// upstream itself, at once.
	resp, body = g.mustGet("/raw/f.bin", "Range", "bytes=0-3")
	if resp.StatusCode != http.StatusPartialContent || body != "abcd" || resp.Header.Get(CacheHeader) != "passthrough" {
		t.Fatalf("a range on a stale copy sees the new version: %d %q %s", resp.StatusCode, body, resp.Header.Get(CacheHeader))
	}
	eventually(t, "the refresh", func() bool {
		m, err := g.st.Stat(ctx, rawID("second", "f.bin"))
		return err == nil && m.SHA256 == sum("abcdefghij")
	})
	// When the upstream cannot be reached, the held copy answers instead.
	g.ups["second"].setDown(true)
	g.advance(2 * time.Hour)
	resp, body = g.mustGet("/raw/f.bin", "Range", "bytes=0-3")
	if resp.StatusCode != http.StatusPartialContent || body != "abcd" || resp.Header.Get(CacheHeader) != "stale" {
		t.Fatalf("the held copy answers: %d %q %s", resp.StatusCode, body, resp.Header.Get(CacheHeader))
	}
}

// A path that is both a file and a directory cannot be stored: it is served
// without caching, with one warning, and the next requests are proxied
// instead of being downloaded again (spec §4.3).
func TestAPathThatCannotBeStored(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.ups["up"].serve("/a", "file a")
	g.ups["up"].serve("/a/b", "file a/b")
	g.prime("/raw/a", rawID("up", "a"))
	if resp, body := g.mustGet("/raw/a/b"); body != "file a/b" || resp.Header.Get(CacheHeader) != "miss" {
		t.Fatalf("%q %s", body, resp.Header.Get(CacheHeader))
	}
	eventually(t, "the warning", func() bool { return len(g.events.Recent()) > 0 })
	for i := 0; i < 3; i++ {
		if resp, body := g.mustGet("/raw/a/b"); body != "file a/b" || resp.Header.Get(CacheHeader) != "passthrough" {
			t.Fatalf("%q %s", body, resp.Header.Get(CacheHeader))
		}
	}
	if g.held(rawID("up", "a/b")) || !g.held(rawID("up", "a")) || !strings.Contains(g.events.Recent()[0].Message, "cannot be stored") {
		t.Fatalf("events %+v", g.events.Recent())
	}
	if n := len(g.events.Recent()); n != 1 {
		t.Errorf("one warning per key, got %d events: %+v", n, g.events.Recent())
	}
	if !g.tmpIsEmpty() {
		t.Error("a commit that conflicts leaves nothing in tmp/")
	}
	// The object it conflicted with may well be cleaned up: after an hour the
	// path is tried once more.
	g.advance(unstorableFor + time.Minute)
	if resp, body := g.mustGet("/raw/a/b"); body != "file a/b" || resp.Header.Get(CacheHeader) != "miss" {
		t.Fatalf("%q %s", body, resp.Header.Get(CacheHeader))
	}
}

// An invalidated object is asked about again on the next request, and is
// kept meanwhile.
func TestInvalidateForcesARevalidation(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.ups["up"].serve("/a.tar.gz", "bytes")
	id := rawID("up", "a.tar.gz")
	g.prime("/raw/a.tar.gz", id)
	if err := g.eng.Invalidate(ctx, id); err != nil {
		t.Fatal(err)
	}
	if resp, _ := g.mustGet("/raw/a.tar.gz"); resp.Header.Get(CacheHeader) != "hit" || g.ups["up"].hitsOf("/a.tar.gz") != 2 {
		t.Fatalf("%s after %d upstream requests", resp.Header.Get(CacheHeader), g.ups["up"].hitsOf("/a.tar.gz"))
	}
}

// failingIndex fails every write.
type failingIndex struct{}

func (failingIndex) Upsert(index.Row) error      { return errors.New("disk I/O error") }
func (failingIndex) Delete(_, _, _ string) error { return errors.New("disk I/O error") }

// An index write error is logged and counted; it never fails a request.
func TestIndexErrorsNeverFailARequest(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.eng.index = failingIndex{}
	g.ups["up"].serve("/a.tar.gz", "bytes")
	if resp, body := g.mustGet("/raw/a.tar.gz"); resp.StatusCode != 200 || body != "bytes" {
		t.Fatalf("%d %q", resp.StatusCode, body)
	}
	eventually(t, "the commit", func() bool { return g.held(rawID("up", "a.tar.gz")) })
	// The index write comes after the commit, and the fill outlives the
	// response: a reader is finished as soon as every declared byte is out.
	g.settle()
	var text strings.Builder
	g.reg.WriteText(&text)
	if !strings.Contains(text.String(), "kissmirror_index_write_errors_total 1") {
		t.Errorf("metrics:\n%s", text.String())
	}
}

// One set of counters: the metrics endpoint reports what the tallies hold.
func TestMetricsComeFromTheTallies(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.ups["up"].serve("/a.tar.gz", "12345")
	g.prime("/raw/a.tar.gz", rawID("up", "a.tar.gz"))
	g.mustGet("/raw/a.tar.gz")
	g.mustGet("/raw/absent")
	// A page that a format rendered.
	g.eng.Record(httptest.NewRequest(http.MethodGet, "/x", nil), "tools", Outcome{Result: Hit, Status: 200, Bytes: 7}, time.Millisecond)
	g.counts(4)
	eventually(t, "the download to be over", func() bool { return g.eng.m.inFlight.Value("tools") == 0 })

	var b strings.Builder
	g.reg.WriteText(&b)
	text := b.String()
	for _, want := range []string{
		`kissmirror_client_requests_total{repo="tools",format="raw",result="hit"} 2`,
		`kissmirror_client_requests_total{repo="tools",format="raw",result="miss"} 1`,
		`kissmirror_client_requests_total{repo="tools",format="raw",result="notfound"} 1`,
		`kissmirror_client_response_bytes_total{repo="tools",source="cache"} 12`,
		`kissmirror_client_response_bytes_total{repo="tools",source="upstream"} 5`,
		`kissmirror_client_request_duration_seconds_count{repo="tools",result="hit"} 2`,
		`kissmirror_upstream_requests_total{repo="tools",upstream="up",code_class="2xx"} 1`,
		`kissmirror_upstream_requests_total{repo="tools",upstream="up",code_class="404"} 1`,
		`kissmirror_downloads_in_flight{repo="tools"} 0`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the metrics lack %s", want)
		}
	}
	c := g.tallies.Snapshot()["tools"]
	if c.ClientRequests != 4 || c.Hits != 2 || c.Misses != 1 || c.NotFound != 1 || c.BytesFromCache != 12 {
		t.Errorf("tallies %+v", c)
	}
}

// A 410 is an answer like a 404: the lookup moves to the next candidate.
func TestGoneMovesToTheNextUpstream(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "first"}, upstreamSpec{name: "second"})
	g.ups["first"].handle("/z.bin", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusGone) })
	g.ups["second"].serve("/z.bin", "from second")
	resp, body := g.mustGet("/raw/z.bin")
	if resp.StatusCode != 200 || body != "from second" {
		t.Fatalf("%d %q", resp.StatusCode, body)
	}
	// The 410 is remembered like a 404: the first upstream is not asked again.
	before := g.ups["first"].hitsOf("/z.bin")
	g.mustGet("/raw/z.bin")
	if g.ups["first"].hitsOf("/z.bin") != before {
		t.Error("a 410 fills the negative cache")
	}
}

// Every reader of one shared "not found" gets the same answer, and the
// consequences are drawn once, by the fill.
func TestEveryReaderSharesOne404(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	ci := &countingIndex{Indexer: g.eng.index}
	g.eng.index = ci
	up := g.ups["up"]
	up.serve("/gone.bin", "bytes")
	g.prime("/raw/gone.bin", rawID("up", "gone.bin"))
	g.advance(2 * time.Hour)
	release := make(chan struct{})
	up.handle("/gone.bin", func(w http.ResponseWriter, r *http.Request) {
		<-release
		http.NotFound(w, r)
	})
	const readers = 20
	var wg sync.WaitGroup
	statuses := make(chan int, readers)
	for i := 0; i < readers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, _, err := g.get("/raw/gone.bin")
			if err != nil {
				statuses <- 0
				return
			}
			statuses <- resp.StatusCode
		}()
	}
	eventually(t, "the readers to join the fill", func() bool { return g.eng.m.coalesced.Value("tools") == readers-1 })
	close(release)
	wg.Wait()
	close(statuses)
	for status := range statuses {
		if status != http.StatusNotFound {
			t.Fatalf("a reader was answered %d", status)
		}
	}
	if n := up.hitsOf("/gone.bin"); n != 2 { // the first fetch, then the shared 404
		t.Errorf("%d upstream requests", n)
	}
	if n := ci.deletes.Load(); n != 1 {
		t.Errorf("the index row was deleted %d times, want once", n)
	}
	if g.held(rawID("up", "gone.bin")) {
		t.Error("an upstream 404 removes the copy")
	}
}

// countingIndex counts the deletes it receives.
type countingIndex struct {
	Indexer
	deletes atomic.Int32
}

func (c *countingIndex) Delete(repo, up, key string) error {
	c.deletes.Add(1)
	return c.Indexer.Delete(repo, up, key)
}

// hookStore parks the return of one Open, so that a caller can be
// descheduled just after it looked at the store.
type hookStore struct {
	store.Store
	mu    sync.Mutex
	armed bool
	gate  chan struct{}
}

func (h *hookStore) Open(ctx context.Context, id store.ID) (store.Object, *store.Meta, error) {
	obj, m, err := h.Store.Open(ctx, id)
	h.mu.Lock()
	block := h.armed
	h.armed = false
	h.mu.Unlock()
	if block {
		<-h.gate
	}
	return obj, m, err
}

func (h *hookStore) arm() {
	h.mu.Lock()
	h.armed = true
	h.mu.Unlock()
}

func (h *hookStore) fired() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return !h.armed
}

// A caller whose copy was replaced while it was descheduled must look at the
// store again instead of downloading the same version twice.
func TestAStaleRequesterDoesNotDownloadTwice(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	hs := &hookStore{Store: g.eng.store, gate: make(chan struct{})}
	g.eng.store = hs
	up := g.ups["up"]
	up.serve("/v.bin", "version one")
	id := rawID("up", "v.bin")
	g.prime("/raw/v.bin", id)
	g.advance(2 * time.Hour)
	up.serve("/v.bin", "version two!")
	var fulls atomic.Int32
	up.handle("/v.bin", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("If-None-Match") != `"`+sum("version two!")[:16]+`"` {
			fulls.Add(1)
		}
		w.Header().Set("ETag", `"`+sum("version two!")[:16]+`"`)
		w.Header().Set("Last-Modified", "Wed, 29 May 2024 15:37:47 GMT")
		if r.Header.Get("If-None-Match") == `"`+sum("version two!")[:16]+`"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		io.WriteString(w, "version two!")
	})

	hs.arm()
	bDone := make(chan string, 1)
	go func() { // B: its Stat sees the stale copy, then it is parked
		resp, _, _ := g.get("/raw/v.bin")
		bDone <- resp.Header.Get(CacheHeader)
	}()
	eventually(t, "B to be parked after its Stat", hs.fired)
	g.mustGet("/raw/v.bin") // A: revalidates, downloads version two, commits
	eventually(t, "A's commit", func() bool { m, err := g.st.Stat(ctx, id); return err == nil && m.Size == 12 })
	eventually(t, "A's fill to leave the table", func() bool {
		g.eng.mu.Lock()
		defer g.eng.mu.Unlock()
		return len(g.eng.fills) == 0
	})
	close(hs.gate)
	if res := <-bDone; res != "hit" {
		t.Errorf("B was answered %q, want the copy A had just stored", res)
	}
	if n := fulls.Load(); n != 1 {
		t.Errorf("version two was downloaded %d times, want once", n)
	}
}

// A sidecar that cannot be rewritten on a 304 does not fail the request: the
// object is still good, it will only be asked about again sooner.
type noPutMeta struct{ store.Store }

func (noPutMeta) PutMeta(context.Context, store.ID, *store.Meta) error {
	return errors.New("read-only file system")
}

func TestAPutMetaThatFailsOnA304StillServes(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.ups["up"].serve("/a.bin", "bytes")
	id := rawID("up", "a.bin")
	g.prime("/raw/a.bin", id)
	g.eng.store = noPutMeta{g.eng.store}
	g.advance(2 * time.Hour)
	resp, body := g.mustGet("/raw/a.bin")
	if resp.StatusCode != 200 || body != "bytes" || resp.Header.Get(CacheHeader) != "hit" {
		t.Fatalf("%d %q %s", resp.StatusCode, body, resp.Header.Get(CacheHeader))
	}
	// The copy was not confirmed, so the next request asks again — once the
	// fill that answered has left the table, or the request would join it.
	g.settle()
	before := g.ups["up"].hitsOf("/a.bin")
	g.mustGet("/raw/a.bin")
	if g.ups["up"].hitsOf("/a.bin") != before+1 {
		t.Error("a sidecar that was not refreshed is asked about again")
	}
}

// A fill asks for identity, so nothing decodes its body: an upstream that
// answers with Content-Encoding all the same is sending bytes that are not
// the object, and the store has no field to say so. They are refused rather
// than cached under a sidecar that describes the object. A pass-through hands
// the client the upstream's own bytes, so it relays the header with them.
func TestAnEncodedBodyIsRefusedAndNeverCached(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	io.WriteString(zw, "the plain text")
	zw.Close()
	g.ups["up"].handle("/notes.txt", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.Header().Set("Content-Encoding", "gzip")
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(gz.Bytes()))
	})
	id := rawID("up", "notes.txt")
	resp, body := g.mustGet("/raw/notes.txt")
	if resp.StatusCode != http.StatusBadGateway || resp.Header.Get(CacheHeader) != string(Failed) {
		t.Fatalf("%d %s %q", resp.StatusCode, resp.Header.Get(CacheHeader), body)
	}
	g.settle()
	if g.held(id) {
		t.Error("encoded bytes must not be stored as the object")
	}
	if !g.tmpIsEmpty() {
		t.Error("nothing is written: the answer is refused before the first byte")
	}
	var warnings int
	for _, ev := range g.events.Recent() {
		if ev.Level == "warn" && strings.Contains(ev.Message, "Content-Encoding") {
			warnings++
		}
	}
	if warnings != 1 {
		t.Errorf("%d warnings about the encoding, want one", warnings)
	}
	// The same object through a pass-through: the bytes are relayed as they
	// came, and so is what the client needs to decode them.
	resp, body = g.mustGet("/raw/notes.txt", "Range", "bytes=0-3")
	if resp.StatusCode != http.StatusPartialContent || resp.Header.Get("Content-Encoding") != "gzip" {
		t.Fatalf("%d, Content-Encoding %q", resp.StatusCode, resp.Header.Get("Content-Encoding"))
	}
	if body != string(gz.Bytes()[:4]) {
		t.Errorf("a pass-through relays the encoded bytes as they were sent: %q", body)
	}
	if g.held(id) {
		t.Error("a pass-through caches nothing")
	}
}

// A full disk is a failure of this side: the lookup must not move to the
// next upstream because of it (spec §13.1).
func TestAFullDiskDoesNotChangeWhichUpstreamAnswers(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "first"}, upstreamSpec{name: "second"})
	g.ups["second"].serve("/y.bin", "from second")
	g.mustGet("/raw/y.bin") // first says 404, second serves
	eventually(t, "the commit", func() bool { return g.held(rawID("second", "y.bin")) })

	g.ups["first"].serve("/y.bin", "from first")
	g.advance(11 * time.Minute) // first's negative entry expired; second's copy is still fresh
	g.eng.store = fullStore{g.eng.store}
	resp, body := g.mustGet("/raw/y.bin")
	if resp.StatusCode != 200 || body != "from first" || resp.Header.Get(CacheHeader) != "passthrough" {
		t.Fatalf("%d %q %s", resp.StatusCode, body, resp.Header.Get(CacheHeader))
	}
	if n := g.ups["second"].hitsOf("/y.bin"); n != 1 {
		t.Errorf("the second upstream was asked %d times: a local failure must not fall through", n)
	}
	// From now on the engine knows the disk is full and proxies straight away.
	if resp, body := g.mustGet("/raw/y.bin"); body != "from first" || resp.Header.Get(CacheHeader) != "passthrough" {
		t.Fatalf("%q %s", body, resp.Header.Get(CacheHeader))
	}
}

// Under low disk a stale copy is not replaced: the request is proxied, and
// the held copy answers when the upstream cannot be reached.
func TestLowDiskDoesNotReplaceAStaleCopy(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.ups["up"].serve("/a.bin", "version one")
	id := rawID("up", "a.bin")
	g.prime("/raw/a.bin", id)
	g.advance(2 * time.Hour)
	g.ups["up"].serve("/a.bin", "version two")
	g.eng.SetLowDisk(true)

	resp, body := g.mustGet("/raw/a.bin")
	if body != "version two" || resp.Header.Get(CacheHeader) != "passthrough" {
		t.Fatalf("%q %s", body, resp.Header.Get(CacheHeader))
	}
	if m, _ := g.st.Stat(ctx, id); m.Size != int64(len("version one")) {
		t.Error("the stale copy must not be replaced while the disk is full")
	}
	g.ups["up"].setDown(true)
	resp, body = g.mustGet("/raw/a.bin")
	if body != "version one" || resp.Header.Get(CacheHeader) != "stale" {
		t.Fatalf("with the upstream down the held copy answers: %q %s", body, resp.Header.Get(CacheHeader))
	}
}

// Answers nobody reads must not cost a connection each: the body is drained
// to its end before it is closed, and Go's transport puts the connection back
// in the pool before it hands the reader EOF, so one connection serves them
// all. settle() makes sure the drain of each answer is over before the next
// request. Without the drain it is one connection per request.
func TestAnswersThatAreNotReadKeepTheConnection(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	const requests = 10
	for i := 0; i < requests; i++ {
		g.ups["up"].notFoundWithAPage("/absent" + formatInt(int64(i)))
		if resp, _ := g.mustGet("/raw/absent" + formatInt(int64(i))); resp.StatusCode != http.StatusNotFound {
			t.Fatalf("%d", resp.StatusCode)
		}
		g.settle()
	}
	if n := g.ups["up"].conns.Load(); n > 1 {
		t.Errorf("%d 404s used %d connections", requests, n)
	}
	// A listing that is proxied and answers 404 relays nothing either.
	for i := 0; i < requests; i++ {
		g.ups["up"].notFoundWithAPage("/listing" + formatInt(int64(i)) + "/")
		if resp, _ := g.mustGet("/list/listing" + formatInt(int64(i)) + "/"); resp.StatusCode != http.StatusNotFound {
			t.Fatalf("%d", resp.StatusCode)
		}
	}
	if n := g.ups["up"].conns.Load(); n > 1 {
		t.Errorf("%d more 404s through the pass-through used %d connections in all", requests, n)
	}
}

// Anything but a GET or a HEAD is refused, on both raw entry points.
func TestRawRefusesOtherMethods(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.ups["up"].serve("/x.bin", "0123456789")
	g.eng.SetLowDisk(true) // the pass-through path must refuse it too
	for _, path := range []string{"/raw/x.bin", "/list/x.bin"} {
		for _, method := range []string{http.MethodDelete, http.MethodPost} {
			resp, _, _ := g.do(method, path)
			if resp.StatusCode != http.StatusMethodNotAllowed || resp.Header.Get("Allow") != "GET, HEAD" {
				t.Fatalf("%s %s: %d, Allow %q", method, path, resp.StatusCode, resp.Header.Get("Allow"))
			}
		}
	}
	// Not even with a Range, which would otherwise be proxied as it is.
	resp, _, _ := g.do(http.MethodPost, "/raw/x.bin", "Range", "bytes=0-1")
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("%d", resp.StatusCode)
	}
	if n := g.ups["up"].totalHits(); n != 0 {
		t.Errorf("%d refused requests reached the upstream", n)
	}
}

// A directory listing is proxied over the same candidates as a lookup and
// cached nowhere (spec §8.5).
func TestServePassthroughOverTheCandidates(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "first"}, upstreamSpec{name: "second"})
	g.ups["second"].serve("/dist/", "<html>a listing</html>")

	resp, body := g.mustGet("/list/dist/")
	if resp.StatusCode != 200 || body != "<html>a listing</html>" || resp.Header.Get(CacheHeader) != "passthrough" {
		t.Fatalf("%d %q %s", resp.StatusCode, body, resp.Header.Get(CacheHeader))
	}
	if g.held(rawID("second", "dist/")) || g.held(rawID("first", "dist/")) {
		t.Error("a listing is never cached")
	}
	// The 404 of the first upstream is remembered: it is not asked again.
	before := g.ups["first"].hitsOf("/dist/")
	g.mustGet("/list/dist/")
	if g.ups["first"].hitsOf("/dist/") != before {
		t.Error("a fresh negative entry answers without asking")
	}
	// Nothing anywhere: a 404.
	if resp, _ := g.mustGet("/list/absent/"); resp.StatusCode != http.StatusNotFound {
		t.Errorf("%d", resp.StatusCode)
	}
	// An upstream that cannot be reached, with no answer known: a 502, and
	// the next candidate is never asked.
	g.ups["first"].setDown(true)
	g.ups["second"].serve("/other/", "must not be served")
	resp, _ = g.mustGet("/list/other/")
	if resp.StatusCode != http.StatusBadGateway || g.ups["second"].hitsOf("/other/") != 0 {
		t.Fatalf("%d, second asked %d times", resp.StatusCode, g.ups["second"].hitsOf("/other/"))
	}
	if g.repo.Deny = []string{"secret/*"}; true {
		if resp, _ := g.mustGet("/list/secret/"); resp.StatusCode != http.StatusForbidden {
			t.Errorf("the deny list applies to listings too: %d", resp.StatusCode)
		}
	}
}
