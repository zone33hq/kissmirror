package cache

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/metrics"
	"github.com/zone33hq/kissmirror/internal/store"
)

var wheelID = store.ID{Repo: "tools", Upstream: "up", Key: "files/pkg/pkg-1.0.whl"}

// /file/<upstream>/<name>?sha256=<hex> is an immutable file of the package
// "pkg", and ?hash=<algo>:<hex> hands Resolve's hash over as it is written
// (npm spec §4.4). resolves counts the calls to Resolve, which a hit must
// never make.
var resolves atomic.Int32

func init() {
	testRoutes["/file/"] = func(g *rig, w http.ResponseWriter, r *http.Request, rest string) {
		upName, name, _ := strings.Cut(rest, "/")
		up := g.upstream(upName)
		hash := r.URL.Query().Get("hash")
		if hex := r.URL.Query().Get("sha256"); hex != "" {
			hash = "sha256:" + hex
		}
		g.eng.ServeFile(w, r, FileRequest{
			Repo: g.repo, Upstream: up, Key: "files/pkg/" + name, Kind: store.KindFile, Package: "pkg",
			Resolve: func(context.Context) (string, string, error) {
				resolves.Add(1)
				return up.URL + "files/" + name, hash, nil
			},
		})
	}
}

func TestFileMissThenHit(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	body := strings.Repeat("wheel bytes ", 1000)
	g.ups["up"].serve("/files/pkg-1.0.whl", body)
	path := "/file/up/pkg-1.0.whl?sha256=" + strings.ToUpper(sum(body)) // the hash is compared without case
	before := resolves.Load()

	resp, got := g.prime(path, wheelID)
	if resp.StatusCode != 200 || got != body || resp.Header.Get(CacheHeader) != "miss" {
		t.Fatalf("first: %d, %q, %d bytes", resp.StatusCode, resp.Header.Get(CacheHeader), len(got))
	}
	if resp.Header.Get("Cache-Control") != immutableCache || resp.ContentLength != int64(len(body)) {
		t.Errorf("miss headers: %v", resp.Header)
	}
	if g.ups["up"].lastRequest().Header.Get("Accept-Encoding") != "identity" {
		t.Error("a fill must ask for the bytes as they are stored upstream")
	}

	resp, got = g.mustGet(path)
	if got != body || resp.Header.Get(CacheHeader) != "hit" || resp.Header.Get("ETag") != `"`+sum(body)+`"` ||
		resp.Header.Get("Cache-Control") != immutableCache || resp.Header.Get("Content-Type") != "application/x-test" {
		t.Fatalf("second: %v", resp.Header)
	}
	if n := g.ups["up"].hitsOf("/files/pkg-1.0.whl"); n != 1 {
		t.Fatalf("the upstream was asked %d times", n)
	}
	if n := resolves.Load() - before; n != 1 {
		t.Errorf("the file was resolved %d times: a hit must never read a page", n)
	}

	m, err := g.st.Stat(ctx, wheelID)
	if err != nil || m.Kind != store.KindFile || m.Name != "pkg" || m.SHA256 != sum(body) || !strings.HasSuffix(m.URL, "/files/pkg-1.0.whl") {
		t.Fatalf("sidecar %+v, %v", m, err)
	}
	if row, ok, _ := g.ix.Get("tools", "up", wheelID.Key); !ok || row.Size != int64(len(body)) {
		t.Errorf("index row %+v, %v", row, ok)
	}
	want := metrics.Counts{
		ClientRequests: 2, Hits: 1, Misses: 1, UpstreamRequests: 1,
		BytesFromCache: int64(len(body)), BytesFromUpstream: int64(len(body)), BytesFetched: int64(len(body)),
	}
	if got := g.counts(2); got != want {
		t.Errorf("tallies %+v\nwant    %+v", got, want)
	}
	if stamps := g.eng.Stamps().Drain(); len(stamps) != 1 || stamps[0].Hits != 2 {
		t.Errorf("every served object records an access stamp, the miss included: %+v", stamps)
	}

	// A conditional request for a held object costs no bytes.
	resp, got = g.mustGet(path, "If-None-Match", `"`+sum(body)+`"`)
	if resp.StatusCode != http.StatusNotModified || got != "" {
		t.Errorf("conditional: %d, %d bytes", resp.StatusCode, len(got))
	}
}

// Fifty requesters for one uncached file: one download, and every one of
// them receives bytes before the download is over.
func TestFiftyRequestersOneDownload(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	half := strings.Repeat("x", 64<<10)
	release := make(chan struct{})
	g.ups["up"].handle("/files/big.whl", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "131072")
		io.WriteString(w, half)
		w.(http.Flusher).Flush()
		<-release
		io.WriteString(w, half)
	})

	const clients = 50
	var gotFirstHalf, done sync.WaitGroup
	var failures atomic.Int32
	for i := 0; i < clients; i++ {
		gotFirstHalf.Add(1)
		done.Add(1)
		go func() {
			defer done.Done()
			resp, err := http.Get(g.front.URL + "/file/up/big.whl")
			if err != nil {
				failures.Add(1)
				gotFirstHalf.Done()
				return
			}
			defer resp.Body.Close()
			buf := make([]byte, len(half))
			_, err = io.ReadFull(resp.Body, buf) // arrives while the upstream is still holding the rest
			gotFirstHalf.Done()
			rest, err2 := io.ReadAll(resp.Body)
			if err != nil || err2 != nil || string(buf)+string(rest) != half+half {
				failures.Add(1)
			}
		}()
	}
	gotFirstHalf.Wait()
	close(release)
	done.Wait()
	if failures.Load() != 0 {
		t.Fatalf("%d clients failed", failures.Load())
	}
	if n := g.ups["up"].hitsOf("/files/big.whl"); n != 1 {
		t.Fatalf("%d upstream downloads, want exactly one", n)
	}
	eventually(t, "the commit", func() bool { return g.held(rawID("up", "files/pkg/big.whl")) })
	if c := g.counts(clients); c.Misses != clients || c.BytesFetched != int64(2*len(half)) {
		t.Errorf("tallies %+v", c)
	}
}

// A client that gives up never aborts the download: the next client finds
// the object in the store.
func TestAClientThatGivesUp(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	release := make(chan struct{})
	g.ups["up"].handle("/files/slow.whl", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "first part, ")
		w.(http.Flusher).Flush()
		<-release
		io.WriteString(w, "second part")
	})
	cctx, cancel := context.WithCancel(ctx)
	req, _ := http.NewRequestWithContext(cctx, http.MethodGet, g.front.URL+"/file/up/slow.whl", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	io.ReadFull(resp.Body, make([]byte, 5))
	cancel() // the client goes away in the middle of the body
	resp.Body.Close()
	close(release)

	id := rawID("up", "files/pkg/slow.whl")
	eventually(t, "the download to finish without its client", func() bool { return g.held(id) })
	resp2, body := g.mustGet("/file/up/slow.whl")
	if body != "first part, second part" || resp2.Header.Get(CacheHeader) != "hit" || g.ups["up"].hitsOf("/files/slow.whl") != 1 {
		t.Fatalf("%q, %s, %d downloads", body, resp2.Header.Get(CacheHeader), g.ups["up"].hitsOf("/files/slow.whl"))
	}
}

// An upstream that breaks in the middle of a body, whether or not it
// declared a length: the client sees a broken transfer, nothing is cached,
// nothing is left in tmp/.
func TestUpstreamBreaksMidBody(t *testing.T) {
	for _, withLength := range []bool{true, false} {
		name := "declared length"
		if !withLength {
			name = "unknown length"
		}
		t.Run(name, func(t *testing.T) {
			g := newRig(t, upstreamSpec{name: "up"})
			g.ups["up"].handle("/files/cut.whl", func(w http.ResponseWriter, r *http.Request) {
				if withLength {
					w.Header().Set("Content-Length", "1000")
				}
				io.WriteString(w, "only the beginning")
				w.(http.Flusher).Flush()
				conn, _, _ := w.(http.Hijacker).Hijack()
				conn.Close()
			})
			// The client sees a broken transfer, or a clean 502 when the
			// download failed before the first byte was sent: never a short
			// body that looks complete.
			resp, body, err := g.getOnce("/file/up/cut.whl")
			if err == nil && resp.StatusCode != http.StatusBadGateway {
				t.Fatalf("status %d, body %q", resp.StatusCode, body)
			}
			if g.held(rawID("up", "files/pkg/cut.whl")) {
				t.Fatal("a broken download must not be cached")
			}
			eventually(t, "tmp/ to be empty", func() bool { return g.tmpIsEmpty() })
			g.settle() // so that the next request cannot join the fill that failed
			g.getOnce("/file/up/cut.whl")
			if n := g.ups["up"].hitsOf("/files/cut.whl"); n != 2 {
				t.Errorf("a failed download is not remembered: %d requests", n)
			}
		})
	}
}

func TestHashMismatchIsNeverCached(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	sent := "not what the index promised"
	g.ups["up"].serve("/files/evil.whl", sent)
	resp, body, err := g.getOnce("/file/up/evil.whl?sha256=" + sum("what the index promised"))
	// Three answers are right, depending on how far the download had got when
	// this client reached it: a clean 502 if it had been sent nothing, a
	// broken transfer if it had, or the bytes the upstream sent, which do not
	// match the hash that was asked for. It is never handed a body that looks
	// right, and nothing is cached.
	switch {
	case err != nil:
	case resp.StatusCode == http.StatusBadGateway && body != sent:
	case resp.StatusCode == http.StatusOK && body == sent:
	default:
		t.Fatalf("status %d, body %q, err %v", resp.StatusCode, body, err)
	}
	eventually(t, "the fill to end", func() bool { return len(g.events.Recent()) > 0 })
	if g.held(rawID("up", "files/pkg/evil.whl")) {
		t.Fatal("a download with the wrong hash must never enter the cache")
	}
	eventually(t, "tmp/ to be empty", func() bool { return g.tmpIsEmpty() })
	ev := g.events.Recent()
	if len(ev) != 1 || ev[0].Level != "warn" || !strings.Contains(ev[0].Message, "hash mismatch") {
		t.Errorf("events: %+v", ev)
	}
	var text strings.Builder
	g.reg.WriteText(&text)
	if !strings.Contains(text.String(), `kissmirror_hash_mismatch_total{repo="tools",upstream="up"} 1`) {
		t.Errorf("metrics:\n%s", text.String())
	}
}

// An upstream is read, never written: anything but a GET or a HEAD is
// refused before the store or the upstream is touched.
func TestFileRefusesOtherMethods(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.ups["up"].serve("/files/pkg-1.0.whl", "0123456789")
	for _, method := range []string{http.MethodDelete, http.MethodPost, http.MethodPut} {
		resp, _, _ := g.do(method, "/file/up/pkg-1.0.whl")
		if resp.StatusCode != http.StatusMethodNotAllowed || resp.Header.Get("Allow") != "GET, HEAD" {
			t.Fatalf("%s: %d, Allow %q", method, resp.StatusCode, resp.Header.Get("Allow"))
		}
	}
	if n := g.ups["up"].totalHits(); n != 0 {
		t.Errorf("%d refused requests reached the upstream", n)
	}
	// A refused method is a request with no result: the hit ratio is left
	// alone.
	c := g.counts(3)
	if c.ClientRequests != 3 || c.Hits+c.Misses+c.Stale+c.NotFound+c.Passthrough+c.Denied+c.Errors != 0 {
		t.Errorf("tallies %+v", c)
	}
}

// The deny list and the pins are checked again by the engine: a hand-made
// URL must not get past what the format checked (spec §6.5, §8.4).
func TestFileChecksTheDenyListAndThePins(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.repo.Deny = []string{"*.exe"}
	g.ups["up"].serve("/files/setup.exe", "binary")
	resp, _ := g.mustGet("/file/up/setup.exe")
	if resp.StatusCode != http.StatusForbidden || resp.Header.Get(CacheHeader) != "denied" {
		t.Fatalf("the file name is matched against the deny list: %d", resp.StatusCode)
	}
	g.repo.Deny = nil
	g.repo.Upstreams[0].Names = []string{"other-*"} // "pkg" is no longer this upstream's
	g.ups["up"].serve("/files/pkg-1.0.whl", "0123456789")
	resp, _ = g.mustGet("/file/up/pkg-1.0.whl")
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("an upstream that does not serve the package: %d", resp.StatusCode)
	}
	if n := g.ups["up"].totalHits(); n != 0 {
		t.Errorf("%d refused requests reached the upstream", n)
	}
}

// /resolve/<how> is a file whose Resolve fails.
func init() {
	testRoutes["/resolve/"] = func(g *rig, w http.ResponseWriter, r *http.Request, rest string) {
		err := errors.New("the page could not be parsed")
		switch rest {
		case "notfound":
			err = ErrNotFound
		case "denied":
			err = ErrDenied
		}
		g.eng.ServeFile(w, r, FileRequest{
			Repo: g.repo, Upstream: g.upstream("up"), Key: "files/pkg/x.whl", Kind: store.KindFile, Package: "pkg",
			Resolve: func(context.Context) (string, string, error) { return "", "", err },
		})
	}
}

func TestResolveFailures(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	for path, want := range map[string]int{"notfound": 404, "denied": 403, "broken": 502} {
		if resp, _ := g.mustGet("/resolve/" + path); resp.StatusCode != want {
			t.Errorf("%s: %d, want %d", path, resp.StatusCode, want)
		}
	}
}

// A fill follows a redirect to the storage host the upstream names.
func TestAFillFollowsARedirectToAnotherHost(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	storage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "the real bytes")
	}))
	defer storage.Close()
	g.ups["up"].handle("/files/moved.whl", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, storage.URL+"/signed/moved.whl", http.StatusFound)
	})
	id := rawID("up", "files/pkg/moved.whl")
	resp, body := g.prime("/file/up/moved.whl", id)
	if body != "the real bytes" || resp.Header.Get(CacheHeader) != "miss" {
		t.Fatalf("%q %s", body, resp.Header.Get(CacheHeader))
	}
	if resp, body := g.mustGet("/file/up/moved.whl"); body != "the real bytes" || resp.Header.Get(CacheHeader) != "hit" {
		t.Fatalf("%q %s", body, resp.Header.Get(CacheHeader))
	}
}

// A disk with no room left is a failure of this side, never of the upstream:
// the client is served by pass-through, and nothing is blamed on the
// upstream (spec §13.1).
func TestAFullDiskIsNotAnUpstreamFailure(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	body := "0123456789"
	g.ups["up"].serve("/files/pkg-1.0.whl", body)
	g.eng.store = fullStore{g.eng.store}
	resp, got := g.mustGet("/file/up/pkg-1.0.whl?sha256=" + sum(body))
	if resp.StatusCode != 200 || got != body || resp.Header.Get(CacheHeader) != "passthrough" {
		t.Fatalf("%d %q %s", resp.StatusCode, got, resp.Header.Get(CacheHeader))
	}
	if g.held(wheelID) {
		t.Error("nothing can be cached while the disk is full")
	}
	c := g.counts(1)
	if c.Errors != 0 || c.UpstreamErrors != 0 || g.eng.client("tools", g.upstream("up")).BreakerOpen() {
		t.Errorf("a local failure must not be blamed on the upstream: %+v", c)
	}
	if !g.eng.lowDisk.Load() {
		t.Error("a store that reports ENOSPC switches the engine to pass-through")
	}
}

// A client below HTTP/1.1 has neither a length nor chunking to tell a short
// body from a complete one: it waits for the whole object.
func TestHTTP10AndAnUnknownLength(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.ups["up"].handle("/files/cut.whl", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, strings.Repeat("b", 5000)) // no length: the flush makes it chunked
		w.(http.Flusher).Flush()
		conn, _, _ := w.(http.Hijacker).Hijack()
		conn.Close()
	})
	resp, body, err := g.getHTTP10("/file/up/cut.whl")
	if err == nil && resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("an HTTP/1.0 client was handed %d with %d bytes and no way to know", resp.StatusCode, len(body))
	}
	g.ups["up"].handle("/files/ok.whl", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "comp")
		w.(http.Flusher).Flush()
		io.WriteString(w, "lete")
	})
	resp, body, err = g.getHTTP10("/file/up/ok.whl")
	if err != nil || resp.StatusCode != 200 || body != "complete" {
		t.Fatalf("a complete object: %d %q %v", resp.StatusCode, body, err)
	}
}

// A client that leaves before it was sent anything is a request with no
// result: it must not count as a miss.
func TestAClientThatLeavesHasNoResult(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	release, arrived := make(chan struct{}), make(chan struct{})
	g.ups["up"].handle("/files/slow.whl", func(w http.ResponseWriter, r *http.Request) {
		close(arrived)
		<-release
		io.WriteString(w, "x")
	})
	cctx, cancel := context.WithCancel(ctx)
	req, _ := http.NewRequestWithContext(cctx, http.MethodGet, g.front.URL+"/file/up/slow.whl", nil)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if resp, err := http.DefaultClient.Do(req); err == nil {
			resp.Body.Close()
		}
	}()
	<-arrived
	cancel()
	<-done
	c := g.counts(1)
	close(release)
	if c.ClientRequests != 1 || c.Misses != 0 || c.Errors != 0 {
		t.Errorf("tallies %+v", c)
	}
	var b strings.Builder
	g.reg.WriteText(&b)
	if !strings.Contains(b.String(), `kissmirror_client_request_duration_seconds_count{repo="tools",result="none"} 1`) {
		t.Errorf("metrics:\n%s", b.String())
	}
}

func TestFileNotFoundUpstream(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	resp, _ := g.mustGet("/file/up/absent.whl")
	if resp.StatusCode != http.StatusNotFound || resp.Header.Get(CacheHeader) != "notfound" {
		t.Fatalf("%d %s", resp.StatusCode, resp.Header.Get(CacheHeader))
	}
	g.ups["up"].setDown(true)
	resp, _ = g.mustGet("/file/up/other.whl")
	if resp.StatusCode != http.StatusBadGateway || resp.Header.Get(CacheHeader) != "error" {
		t.Fatalf("%d %s", resp.StatusCode, resp.Header.Get(CacheHeader))
	}
	if c := g.counts(2); c.NotFound != 1 || c.Errors != 1 {
		t.Errorf("tallies %+v", c)
	}
}

// A Range or a HEAD for an object that is not cached goes to the upstream
// unchanged and is not cached; on a cached object it is served locally.
func TestRangeAndHeadOnAMiss(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.ups["up"].serve("/files/pkg-1.0.whl", "0123456789")

	resp, body := g.mustGet("/file/up/pkg-1.0.whl", "Range", "bytes=2-4")
	if resp.StatusCode != http.StatusPartialContent || body != "234" || resp.Header.Get(CacheHeader) != "passthrough" ||
		resp.Header.Get("Content-Range") != "bytes 2-4/10" {
		t.Fatalf("range on a miss: %d %q %v", resp.StatusCode, body, resp.Header)
	}
	if g.ups["up"].lastRequest().Header.Get("Range") != "bytes=2-4" {
		t.Error("the Range header must reach the upstream unchanged")
	}
	resp, _, _ = g.do(http.MethodHead, "/file/up/pkg-1.0.whl")
	if resp.StatusCode != 200 || resp.Header.Get(CacheHeader) != "passthrough" || resp.ContentLength != 10 {
		t.Fatalf("HEAD on a miss: %d %v", resp.StatusCode, resp.Header)
	}
	if g.ups["up"].lastRequest().Method != http.MethodHead || g.held(wheelID) {
		t.Fatal("a HEAD must not start a download")
	}
	resp, _ = g.mustGet("/file/up/absent.whl", "Range", "bytes=0-1")
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("range on something the upstream lacks: %d", resp.StatusCode)
	}

	g.prime("/file/up/pkg-1.0.whl", wheelID) // now it is cached
	before := g.ups["up"].hitsOf("/files/pkg-1.0.whl")
	resp, body = g.mustGet("/file/up/pkg-1.0.whl", "Range", "bytes=7-")
	if resp.StatusCode != http.StatusPartialContent || body != "789" || resp.Header.Get(CacheHeader) != "hit" {
		t.Fatalf("range on a hit: %d %q", resp.StatusCode, body)
	}
	resp, _, _ = g.do(http.MethodHead, "/file/up/pkg-1.0.whl")
	if resp.Header.Get(CacheHeader) != "hit" || g.ups["up"].hitsOf("/files/pkg-1.0.whl") != before {
		t.Error("a cached object answers Range and HEAD locally")
	}
	c := g.counts(6)
	if c.Passthrough != 2 || c.BytesFromCache != 3 || c.BytesFromUpstream != 3+10 {
		t.Errorf("tallies %+v (a range counts the bytes that were sent, not the size of the file)", c)
	}
}

func TestLowDiskPassesThrough(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.ups["up"].serve("/files/pkg-1.0.whl", "0123456789")
	g.eng.SetLowDisk(true)
	resp, body := g.mustGet("/file/up/pkg-1.0.whl")
	if body != "0123456789" || resp.Header.Get(CacheHeader) != "passthrough" || g.held(wheelID) {
		t.Fatalf("%q %s held=%v", body, resp.Header.Get(CacheHeader), g.held(wheelID))
	}
	g.eng.SetLowDisk(false)
	if resp, _ := g.mustGet("/file/up/pkg-1.0.whl"); resp.Header.Get(CacheHeader) != "miss" {
		t.Error("caching resumes when the disk has room again")
	}
}

// At most max_downloads fills run per upstream; the others wait. The proof
// that they wait is that all four fills exist while only two of them have
// reached the upstream.
func TestMaxDownloads(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.repo.Upstreams[0].MaxDownloads = 2
	g.eng.slots[clientKey{"tools", "up"}] = make(chan struct{}, 2)
	var running, peak atomic.Int32
	release := make(chan struct{})
	names := []string{"a", "b", "c", "d"}
	for _, name := range names {
		g.ups["up"].handle("/files/"+name, func(w http.ResponseWriter, r *http.Request) {
			n := running.Add(1)
			for {
				p := peak.Load()
				if n <= p || peak.CompareAndSwap(p, n) {
					break
				}
			}
			<-release
			running.Add(-1)
			io.WriteString(w, "x")
		})
	}
	var wg sync.WaitGroup
	for _, name := range names {
		wg.Add(1)
		go func(name string) {
			defer wg.Done()
			g.get("/file/up/" + name)
		}(name)
	}
	eventually(t, "four downloads to be queued and two to run", func() bool {
		g.eng.mu.Lock()
		queued := len(g.eng.fills)
		g.eng.mu.Unlock()
		return queued == len(names) && running.Load() == 2
	})
	if n := g.ups["up"].totalHits(); n != 2 {
		t.Fatalf("%d downloads reached the upstream while the two slots were taken", n)
	}
	close(release)
	wg.Wait()
	if peak.Load() != 2 {
		t.Fatalf("%d downloads ran at once, want at most 2", peak.Load())
	}
}

func TestCloseCancelsDownloads(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.ups["up"].handle("/files/never.whl", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "100")
		io.WriteString(w, "a start")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	// What the reader sees depends on when Close lands: a broken transfer
	// once the answer has begun, a 502 when the upstream's first bytes had
	// not reached it yet (the upstream's hit, which the test waits for, comes
	// before them). Never the file as if it were whole.
	errs := make(chan error, 1)
	go func() {
		resp, _, err := g.get("/file/up/never.whl")
		if err == nil && resp.StatusCode >= 500 {
			err = fmt.Errorf("status %d", resp.StatusCode)
		}
		errs <- err
	}()
	eventually(t, "the download to start", func() bool { return g.ups["up"].hitsOf("/files/never.whl") == 1 })
	closed := make(chan struct{})
	go func() { g.eng.Close(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("Close must cancel the downloads in progress")
	}
	if err := <-errs; err == nil {
		t.Error("the reader of a cancelled download must see a broken transfer or a 502")
	}
	if !g.tmpIsEmpty() {
		t.Error("a download that Close cancelled leaves nothing in tmp/")
	}
	// Once the engine is closed no new fill starts: the request is refused,
	// it does not hang.
	resp, _ := g.mustGet("/file/up/never.whl")
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("after Close: %d", resp.StatusCode)
	}
}

// The whole hit path keeps sendfile, from the entry point down.
func TestTheHitPathKeepsSendfile(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.ups["up"].serve("/files/pkg-1.0.whl", strings.Repeat("x", 1<<16))
	g.prime("/file/up/pkg-1.0.whl", wheelID)

	spy := &readerFromRecorder{ResponseRecorder: httptest.NewRecorder()}
	g.route(spy, httptest.NewRequest(http.MethodGet, "/file/up/pkg-1.0.whl", nil))
	src := spy.source
	if lr, ok := src.(*io.LimitedReader); ok {
		src = lr.R
	}
	if _, ok := src.(*os.File); !ok {
		t.Fatalf("the response writer was given a %T, not the file: sendfile is lost", spy.source)
	}
	if spy.Body.Len() != 1<<16 {
		t.Errorf("body of %d bytes", spy.Body.Len())
	}
}

// commitFails is a store whose commits fail for good: a quota, a permission,
// an I/O error under objects/ — anything that ENOSPC's pass-through does not
// heal.
type commitFails struct{ store.Store }

func (c commitFails) Commit(_ context.Context, _ store.ID, tmp *os.File, _ *store.Meta) error {
	store.Discard(tmp)
	return &os.PathError{Op: "rename", Path: "objects/x", Err: syscall.EDQUOT}
}

// A commit that fails must not break the readers: every byte reached the
// temporary file and was verified, and they read through a descriptor that
// follows it. Nothing is cached, so every request downloads again.
func TestACommitThatFailsStillServesTheReaders(t *testing.T) {
	for _, withLength := range []bool{true, false} {
		name := "declared length"
		if !withLength {
			name = "unknown length"
		}
		t.Run(name, func(t *testing.T) {
			g := newRig(t, upstreamSpec{name: "up"})
			var mu sync.Mutex
			var aborts int
			g.eng.onRequest = func(_ *http.Request, _ string, o Outcome, _ time.Duration) {
				mu.Lock()
				if o.Aborted() {
					aborts++
				}
				mu.Unlock()
			}
			body := strings.Repeat("z", 9000)
			g.ups["up"].handle("/files/c.whl", func(w http.ResponseWriter, r *http.Request) {
				if withLength {
					w.Header().Set("Content-Length", formatInt(int64(len(body))))
				}
				io.WriteString(w, body[:4000])
				w.(http.Flusher).Flush()
				io.WriteString(w, body[4000:])
			})
			g.eng.store = commitFails{g.eng.store}
			const requests = 3
			for i := 0; i < requests; i++ {
				resp, got, err := g.get("/file/up/c.whl?sha256=" + sum(body))
				if err != nil || resp.StatusCode != 200 || got != body {
					t.Fatalf("request %d: status %d, %d of %d bytes, err %v", i+1, resp.StatusCode, len(got), len(body), err)
				}
				g.settle()
			}
			if g.held(rawID("up", "files/pkg/c.whl")) {
				t.Error("a commit that failed must cache nothing")
			}
			if n := g.ups["up"].hitsOf("/files/c.whl"); n != requests {
				t.Errorf("%d downloads for %d requests", n, requests)
			}
			g.counts(requests)
			mu.Lock()
			defer mu.Unlock()
			if aborts != 0 {
				t.Errorf("%d transfers were aborted although every byte was there", aborts)
			}
		})
	}
}

// Every request reaches the hook, whatever became of it: a transfer that was
// aborted halfway, a method that was refused, a client that left. This is
// what Plan C's request log is built on.
func TestTheHookSeesEveryKindOfRequest(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	var mu sync.Mutex
	var seen []string
	var bytes []int64
	g.eng.onRequest = func(r *http.Request, repo string, o Outcome, took time.Duration) {
		mu.Lock()
		seen = append(seen, fmt.Sprintf("%s repo=%s result=%q status=%d aborted=%v", r.Method, repo, o.Result, o.Status, o.Aborted()))
		bytes = append(bytes, o.Bytes)
		mu.Unlock()
	}
	// 1. a transfer the upstream cut after the client had part of it. The
	// upstream waits for the client to hold those bytes, so that this is the
	// aborted case and not a download that failed before anything was sent.
	const half = 5000
	cut := make(chan struct{})
	g.ups["up"].handle("/files/cut.whl", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", formatInt(2*half))
		io.WriteString(w, strings.Repeat("b", half))
		w.(http.Flusher).Flush()
		<-cut
		conn, _, _ := w.(http.Hijacker).Hijack()
		conn.Close()
	})
	resp, err := http.Get(g.front.URL + "/file/up/cut.whl")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(resp.Body, make([]byte, half)); err != nil {
		t.Fatalf("the first half must reach the client: %v", err)
	}
	close(cut)
	if _, err := io.ReadAll(resp.Body); err == nil {
		t.Fatal("the client must see a broken transfer")
	}
	resp.Body.Close()
	// 2. a method that is refused.
	g.do(http.MethodPost, "/file/up/cut.whl")
	// 3. a client that leaves before it was sent anything.
	release, arrived := make(chan struct{}), make(chan struct{})
	defer close(release)
	g.ups["up"].handle("/files/slow.whl", func(w http.ResponseWriter, r *http.Request) {
		close(arrived)
		<-release
	})
	cctx, cancel := context.WithCancel(ctx)
	req, _ := http.NewRequestWithContext(cctx, http.MethodGet, g.front.URL+"/file/up/slow.whl", nil)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if resp, err := http.DefaultClient.Do(req); err == nil {
			resp.Body.Close()
		}
	}()
	<-arrived
	cancel()
	<-done
	g.counts(3)

	mu.Lock()
	defer mu.Unlock()
	want := []string{
		`GET repo=tools result="miss" status=200 aborted=true`,
		`POST repo=tools result="" status=405 aborted=false`,
		`GET repo=tools result="" status=499 aborted=false`,
	}
	if !reflect.DeepEqual(seen, want) {
		t.Errorf("the hook saw\n%q\nwant\n%q", seen, want)
	}
	if len(bytes) == 3 && (bytes[0] != half || bytes[1] != 0 || bytes[2] != 0) {
		t.Errorf("body bytes %v: the aborted transfer sent what the client received, the others nothing", bytes)
	}
}

// The deny list of a repo covers the metadata of a file it names, even when
// the entry is written for the distribution itself.
func TestMetadataIsDeniedWithItsFile(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.repo.Deny = []string{"evil-*.whl"}
	g.ups["up"].serve("/files/evil-1.0.whl.metadata", "the metadata")
	testRoutes["/meta/"] = func(g *rig, w http.ResponseWriter, r *http.Request, rest string) {
		up := g.upstream("up")
		g.eng.ServeFile(w, r, FileRequest{
			Repo: g.repo, Upstream: up, Key: "files/pkg/" + rest, Kind: store.KindMetadata, Package: "pkg",
			Resolve: func(context.Context) (string, string, error) { return up.URL + "files/" + rest, "", nil },
		})
	}
	resp, _ := g.mustGet("/meta/evil-1.0.whl.metadata")
	if resp.StatusCode != http.StatusForbidden || resp.Header.Get(CacheHeader) != "denied" {
		t.Fatalf("%d %s", resp.StatusCode, resp.Header.Get(CacheHeader))
	}
	if n := g.ups["up"].totalHits(); n != 0 {
		t.Errorf("%d requests reached the upstream", n)
	}
}

// /resolve/late is a file whose Resolve waits for the client to leave.
func TestAClientThatLeavesDuringResolve(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	arrived := make(chan struct{})
	here := sync.OnceFunc(func() { close(arrived) }) // the route outlives the test
	testRoutes["/late/"] = func(g *rig, w http.ResponseWriter, r *http.Request, rest string) {
		g.eng.ServeFile(w, r, FileRequest{
			Repo: g.repo, Upstream: g.upstream("up"), Key: "files/pkg/late.whl", Kind: store.KindFile, Package: "pkg",
			Resolve: func(rctx context.Context) (string, string, error) {
				here()
				<-rctx.Done() // the page the format is reading never arrives
				return "", "", errors.New("the page could not be read")
			},
		})
	}
	cctx, cancel := context.WithCancel(ctx)
	req, _ := http.NewRequestWithContext(cctx, http.MethodGet, g.front.URL+"/late/x", nil)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if resp, err := http.DefaultClient.Do(req); err == nil {
			resp.Body.Close()
		}
	}()
	<-arrived
	cancel()
	<-done
	c := g.counts(1)
	if c.ClientRequests != 1 || c.Errors != 0 {
		t.Errorf("a client that left while its file was being located is not an error: %+v", c)
	}
}

// A Resolve that gives up because the engine is closing is a 503, not a 502:
// it says "come back", not "the upstream is broken".
func TestResolveWhileClosingIsATemporaryRefusal(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	testRoutes["/closing/"] = func(g *rig, w http.ResponseWriter, r *http.Request, rest string) {
		g.eng.ServeFile(w, r, FileRequest{
			Repo: g.repo, Upstream: g.upstream("up"), Key: "files/pkg/x.whl", Kind: store.KindFile, Package: "pkg",
			Resolve: func(context.Context) (string, string, error) { return "", "", ErrClosed },
		})
	}
	if resp, _ := g.mustGet("/closing/x"); resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("%d", resp.StatusCode)
	}
}

// blockingCommit holds every commit until it is released, so that a fill is
// still running long after its last byte reached the client.
type blockingCommit struct {
	store.Store
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (b *blockingCommit) Commit(ctx context.Context, id store.ID, tmp *os.File, m *store.Meta) error {
	b.once.Do(func() { close(b.entered) })
	<-b.release
	return b.Store.Commit(ctx, id, tmp, m)
}

// A miss whose upstream declared a length is finished, for the client, the
// moment every declared byte has been written: the hash check and the commit
// are the fill's business, not this client's. Waiting for them would hold a
// client that has the whole file — and a one-shot client that closes as soon
// as Content-Length bytes arrive would then cancel its context while the
// reader waited, so that a transfer delivered whole was recorded as aborted
// and the connection dropped for nothing.
func TestAMissDeliveredWholeIsNotAborted(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	blocker := &blockingCommit{Store: g.eng.store, entered: make(chan struct{}), release: make(chan struct{})}
	g.eng.store = blocker
	release := sync.OnceFunc(func() { close(blocker.release) })
	defer release()

	body := strings.Repeat("whole ", 4096)
	g.ups["up"].handle("/files/whole.whl", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", formatInt(int64(len(body))))
		io.WriteString(w, body)
	})

	type record struct {
		out   Outcome
		bytes int64
	}
	seen := make(chan record, 4)
	g.eng.onRequest = func(_ *http.Request, _ string, o Outcome, _ time.Duration) {
		seen <- record{out: o, bytes: o.Bytes}
	}

	// A client that reads exactly Content-Length bytes and closes, as curl
	// and any one-shot downloader do.
	u, _ := url.Parse(g.front.URL)
	conn, err := net.Dial("tcp", u.Host)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(conn, "GET /file/up/whole.whl HTTP/1.1\r\nHost: %s\r\n\r\n", u.Host)
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(resp.Body)
	if err != nil || string(got) != body {
		t.Fatalf("the client got %d of %d bytes: %v", len(got), len(body), err)
	}
	resp.Body.Close()
	conn.Close()

	// The response was complete before the fill was: this is the point. The
	// commit is still blocked here, and the request is already answered and
	// recorded.
	<-blocker.entered
	var rec record
	select {
	case rec = <-seen:
	case <-time.After(5 * time.Second):
		t.Fatal("the request was not recorded while the commit was still running")
	}
	if rec.out.Aborted() {
		t.Error("a transfer that delivered every declared byte was recorded as aborted")
	}
	if rec.out.Status != http.StatusOK || rec.out.Result != Miss {
		t.Errorf("recorded %+v", rec.out)
	}
	if rec.bytes != int64(len(body)) {
		t.Errorf("recorded %d bytes of %d", rec.bytes, len(body))
	}

	release()
	eventually(t, "the commit", func() bool { return g.held(rawID("up", "files/pkg/whole.whl")) })
	g.settle()
}

// An upstream that declares no length gives the reader no way to know the
// body is complete: it still waits for the fill, as before.
func TestAMissWithoutALengthStillWaitsForTheFill(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	body := strings.Repeat("chunked ", 2048)
	g.ups["up"].handle("/files/chunked.whl", func(w http.ResponseWriter, r *http.Request) {
		// No Content-Length: net/http chunks it.
		io.WriteString(w, body[:100])
		w.(http.Flusher).Flush()
		io.WriteString(w, body[100:])
	})
	resp, got, err := g.get("/file/up/chunked.whl")
	if err != nil || resp.StatusCode != http.StatusOK || got != body {
		t.Fatalf("status %v, %d of %d bytes, err %v", resp, len(got), len(body), err)
	}
	if resp.Header.Get("Content-Length") != "" {
		t.Errorf("a body of unknown length must not declare one: %v", resp.Header)
	}
	g.settle()
	if !g.held(rawID("up", "files/pkg/chunked.whl")) {
		t.Error("the download was not committed")
	}
}
