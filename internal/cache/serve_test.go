package cache

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/metrics"
	"github.com/zone33hq/kissmirror/internal/store"
)

// /object/<upstream>/<key> serves what the store holds, as a hit;
// /pass/<upstream>/<path> proxies the upstream without caching.
func init() {
	testRoutes["/object/"] = func(g *rig, w http.ResponseWriter, r *http.Request, rest string) {
		upName, key, _ := strings.Cut(rest, "/")
		id := rawID(upName, key)
		obj, m, err := g.st.Open(r.Context(), id)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		out := g.eng.serveObject(w, r, id, obj, m, Hit, ownURL)
		g.eng.Record(r, "tools", out, time.Millisecond)
	}
	testRoutes["/pass/"] = func(g *rig, w http.ResponseWriter, r *http.Request, rest string) {
		upName, path, _ := strings.Cut(rest, "/")
		up := g.upstream(upName)
		out, status := g.eng.passthrough(w, r, g.eng.client("tools", up), up.URL+path)
		if out.Result == "" {
			http.Error(w, "upstream status", 500+status%100)
			return
		}
		g.eng.Record(r, "tools", out, time.Millisecond)
	}
}

// commit stores an object through the engine, as a fill would.
func (g *rig) commit(id store.ID, kind store.Kind, body string, m store.Meta) {
	g.t.Helper()
	tmp, err := g.st.TempFile()
	if err != nil {
		g.t.Fatal(err)
	}
	io.WriteString(tmp, body)
	s := sha256.Sum256([]byte(body))
	m.Kind, m.Size, m.SHA256, m.URL = kind, int64(len(body)), hex.EncodeToString(s[:]), "https://up.example/"+id.Key
	m.FetchedAt, m.CheckedAt = g.clock.now(), g.clock.now()
	if err := g.eng.commit(ctx, id, tmp, &m); err != nil {
		g.t.Fatal(err)
	}
}

func TestNewRequiresItsParts(t *testing.T) {
	if _, err := New(Options{}); err == nil {
		t.Fatal("want an error")
	}
}

func TestServeObject(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.commit(rawID("up", "files/pkg/pkg-1.0.whl"), store.KindFile, "0123456789", store.Meta{Name: "pkg"})
	g.commit(rawID("up", "dist/tool.tar.gz"), store.KindRaw, "raw bytes", store.Meta{ContentType: "application/gzip", LastModified: "Wed, 29 May 2024 15:37:47 GMT"})
	if row, ok, _ := g.ix.Get("tools", "up", "dist/tool.tar.gz"); !ok || row.Size != 9 {
		t.Fatalf("a commit through the engine is indexed: %+v %v", row, ok)
	}

	resp, body := g.mustGet("/object/up/files/pkg/pkg-1.0.whl")
	etag := `"` + sum("0123456789") + `"`
	if body != "0123456789" || resp.Header.Get("ETag") != etag || resp.Header.Get("Cache-Control") != immutableCache ||
		resp.Header.Get("Content-Type") != octetStream || resp.Header.Get(CacheHeader) != "hit" || resp.Header.Get("Last-Modified") != "" {
		t.Fatalf("an immutable file: %q %v", body, resp.Header)
	}
	resp, body = g.mustGet("/object/up/dist/tool.tar.gz")
	if body != "raw bytes" || resp.Header.Get("Content-Type") != "application/gzip" || resp.Header.Get("Cache-Control") != "" ||
		resp.Header.Get("Last-Modified") != "Wed, 29 May 2024 15:37:47 GMT" {
		t.Fatalf("a raw file carries the upstream's Last-Modified and no Cache-Control: %v", resp.Header)
	}

	resp, body = g.mustGet("/object/up/files/pkg/pkg-1.0.whl", "Range", "bytes=2-5")
	if resp.StatusCode != http.StatusPartialContent || body != "2345" {
		t.Fatalf("range: %d %q", resp.StatusCode, body)
	}
	resp, body = g.mustGet("/object/up/files/pkg/pkg-1.0.whl", "If-None-Match", etag)
	if resp.StatusCode != http.StatusNotModified || body != "" {
		t.Fatalf("conditional: %d %q", resp.StatusCode, body)
	}
	resp, _, _ = g.do(http.MethodHead, "/object/up/files/pkg/pkg-1.0.whl")
	if resp.StatusCode != 200 || resp.ContentLength != 10 {
		t.Fatalf("HEAD: %d, length %d", resp.StatusCode, resp.ContentLength)
	}

	// Bytes are what was sent: 10 + 9 for the two full bodies, 4 for the
	// range, nothing for the 304 and the HEAD.
	want := metrics.Counts{ClientRequests: 5, Hits: 5, BytesFromCache: 23}
	if got := g.counts(5); got != want {
		t.Errorf("tallies %+v, want %+v", got, want)
	}
	stamps := map[string]int64{}
	for _, a := range g.eng.Stamps().Drain() {
		stamps[a.Key] = a.Hits
	}
	if stamps["files/pkg/pkg-1.0.whl"] != 4 || stamps["dist/tool.tar.gz"] != 1 {
		t.Errorf("every served object records an access stamp: %v", stamps)
	}
}

// The hit path must keep sendfile: the response writer is handed the
// *os.File itself (behind the LimitedReader of net/http), never a reader
// wrapped around it.
func TestServeObjectKeepsSendfile(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.commit(rawID("up", "big.bin"), store.KindRaw, strings.Repeat("x", 1<<16), store.Meta{})
	spy := &readerFromRecorder{ResponseRecorder: httptest.NewRecorder()}
	g.route(spy, httptest.NewRequest(http.MethodGet, "/object/up/big.bin", nil))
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

func TestPassthrough(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.ups["up"].serve("/f.bin", "0123456789")

	resp, body := g.mustGet("/pass/up/f.bin", "Range", "bytes=2-4", "Cookie", "session=secret")
	if resp.StatusCode != http.StatusPartialContent || body != "234" || resp.Header.Get("Content-Range") != "bytes 2-4/10" ||
		resp.Header.Get(CacheHeader) != "passthrough" || resp.Header.Get("ETag") == "" {
		t.Fatalf("%d %q %v", resp.StatusCode, body, resp.Header)
	}
	sent := g.ups["up"].lastRequest().Header
	if sent.Get("Range") != "bytes=2-4" || sent.Get("Cookie") != "" {
		t.Errorf("only the range and the validators of the client go upstream: %v", sent)
	}
	resp, _, _ = g.do(http.MethodHead, "/pass/up/f.bin")
	if resp.StatusCode != 200 || resp.ContentLength != 10 || g.ups["up"].lastRequest().Method != http.MethodHead {
		t.Fatalf("HEAD: %d, length %d", resp.StatusCode, resp.ContentLength)
	}
	if g.held(rawID("up", "f.bin")) {
		t.Error("a pass-through caches nothing")
	}
	want := metrics.Counts{ClientRequests: 2, Passthrough: 2, BytesFromUpstream: 3, UpstreamRequests: 2, BytesFetched: 3}
	if got := g.counts(2); got != want {
		t.Errorf("tallies %+v, want %+v", got, want)
	}

	// Without a body to relay, the caller gets the upstream's status and
	// decides: nothing was written.
	if resp, _ := g.mustGet("/pass/up/absent"); resp.StatusCode != 504 {
		t.Errorf("a 404 upstream is handed to the caller: %d", resp.StatusCode)
	}
	g.ups["up"].setDown(true)
	if resp, _ := g.mustGet("/pass/up/f.bin"); resp.StatusCode != 500 {
		t.Errorf("a 5xx upstream is handed to the caller: %d", resp.StatusCode)
	}
}

func TestRecordFeedsTheMetrics(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	g.eng.Record(req, "tools", Outcome{Result: Hit, Status: 200, Bytes: 7}, 20*time.Millisecond)
	g.eng.Record(req, "tools", Outcome{Result: Miss, Status: 200, Bytes: 5}, time.Second)
	g.eng.Record(req, "tools", Outcome{Result: Refused, Status: 403}, time.Millisecond)
	// A request that was not answered at all: only the request is counted,
	// and the histogram gets the "none" label, so the hit ratio is untouched.
	g.eng.Record(req, "tools", Outcome{Status: clientClosedRequest}, time.Millisecond)
	g.eng.Record(req, "absent-repo", Outcome{Result: Hit, Status: 200, Bytes: 99}, time.Millisecond)
	var b strings.Builder
	g.reg.WriteText(&b)
	for _, want := range []string{
		`kissmirror_client_requests_total{repo="tools",format="raw",result="hit"} 1`,
		`kissmirror_client_requests_total{repo="tools",format="raw",result="denied"} 1`,
		`kissmirror_client_response_bytes_total{repo="tools",source="cache"} 7`,
		`kissmirror_client_response_bytes_total{repo="tools",source="upstream"} 5`,
		`kissmirror_client_request_duration_seconds_count{repo="tools",result="miss"} 1`,
		`kissmirror_client_request_duration_seconds_count{repo="tools",result="none"} 1`,
		"kissmirror_negative_cache_entries 0",
	} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("the metrics lack %s", want)
		}
	}
	if strings.Contains(b.String(), "absent-repo") {
		t.Error("a repo that is not configured is ignored")
	}
	if c := g.tallies.Snapshot()["tools"]; c.ClientRequests != 4 || c.Hits != 1 {
		t.Errorf("tallies %+v", c)
	}
}

// Every configured repo and upstream has its series before its first
// request, so that a dashboard draws them from the start.
func TestTheSeriesExistFromTheStart(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "first"}, upstreamSpec{name: "second"})
	var b strings.Builder
	g.reg.WriteText(&b)
	for _, want := range []string{
		`kissmirror_downloads_in_flight{repo="tools"} 0`,
		`kissmirror_upstream_breaker_open{repo="tools",upstream="first"} 0`,
		`kissmirror_upstream_breaker_open{repo="tools",upstream="second"} 0`,
		`kissmirror_client_requests_total{repo="tools",format="raw",result="hit"} 0`,
		`kissmirror_client_requests_total{repo="tools",format="raw",result="error"} 0`,
		`kissmirror_client_response_bytes_total{repo="tools",source="cache"} 0`,
		`kissmirror_client_response_bytes_total{repo="tools",source="upstream"} 0`,
	} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("the metrics lack %s\n%s", want, b.String())
		}
	}
}

// Every answered request goes through one hook, aborted transfers included:
// it is where the request log hangs.
func TestOnRequestSeesEveryRequest(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	var mu sync.Mutex
	var seen []string
	g.eng.onRequest = func(r *http.Request, repo string, o Outcome, took time.Duration) {
		mu.Lock()
		seen = append(seen, fmt.Sprintf("%s %s %s %d", r.Method, repo, o.Result, o.Status))
		mu.Unlock()
	}
	g.commit(rawID("up", "a.bin"), store.KindRaw, "bytes", store.Meta{})
	g.mustGet("/object/up/a.bin")
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 1 || seen[0] != "GET tools hit 200" {
		t.Fatalf("hook saw %v", seen)
	}
}

// Delete and Invalidate are how cleanup, purge and invalidate change the
// store: under the object's lock, with the index kept in step.
func TestDeleteAndInvalidateAnObject(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	id := rawID("up", "a.tar.gz")
	g.commit(id, store.KindRaw, "bytes", store.Meta{})

	if err := g.eng.Invalidate(ctx, id); err != nil {
		t.Fatal(err)
	}
	if m, err := g.st.Stat(ctx, id); err != nil || !m.CheckedAt.IsZero() {
		t.Fatalf("an invalidated object stays, with a zero checked_at: %+v, %v", m, err)
	}
	if err := g.eng.Delete(ctx, id); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := g.ix.Get("tools", "up", "a.tar.gz"); ok || g.held(id) {
		t.Fatal("Delete removes the object and its row")
	}
	if err := g.eng.Delete(ctx, id); err != nil {
		t.Errorf("deleting twice: %v", err)
	}
	if err := g.eng.Invalidate(ctx, id); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("Invalidate of nothing: %v", err)
	}
}

// A hit whose copy to the client fails halfway must be recorded as aborted,
// so that the connection is dropped. http.ServeContent returns nothing, so
// without this the answer reads as a 200 with a short body and the connection
// is kept alive: the next response on it looks like the rest of this one.
func TestAHitThatCouldNotBeDeliveredIsAborted(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	// Far more than the socket buffers hold, so that the write really fails
	// once the client is gone. 4 MiB was not: Linux lets a loopback sender
	// buffer up to 4 MiB (tcp_wmem) and the receiver 6 MiB (tcp_rmem), so the
	// whole body could be accepted before the client left. The client's
	// receive buffer is pinned small below, and the body is four times the
	// sender's maximum.
	body := strings.Repeat("0123456789abcdef", 16<<16) // 16 MiB
	id := rawID("up", "files/pkg/big.whl")
	g.ups["up"].serve("/files/big.whl", body)
	path := "/file/up/big.whl?sha256=" + sum(body)

	// The hook is set before anything is served: assigning it later would
	// race with a request in flight.
	outcomes := make(chan Outcome, 8)
	g.eng.onRequest = func(_ *http.Request, _ string, o Outcome, _ time.Duration) { outcomes <- o }
	g.prime(path, id)
	if o := <-outcomes; o.Result != Miss {
		t.Fatalf("the first fetch was %+v, want the miss that fills the cache", o)
	}

	// A client that reads a little of the file and goes away.
	u, _ := url.Parse(g.front.URL)
	conn, err := net.Dial("tcp", u.Host)
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.(*net.TCPConn).SetReadBuffer(4096); err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(conn, "GET %s HTTP/1.1\r\nHost: %s\r\n\r\n", path, u.Host)
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(resp.Body, make([]byte, 1024)); err != nil {
		t.Fatalf("the first bytes must reach the client: %v", err)
	}
	conn.Close()

	var cut Outcome
	select {
	case cut = <-outcomes:
	case <-time.After(10 * time.Second):
		t.Fatal("the cut hit was never recorded")
	}
	if !cut.Aborted() {
		t.Errorf("a hit the client never received whole was recorded as %+v", cut)
	}
	if cut.Result != Hit || cut.Status != http.StatusOK {
		t.Errorf("recorded %+v", cut)
	}
	if cut.Bytes >= int64(len(body)) {
		t.Errorf("recorded %d bytes of %d: the transfer was not cut", cut.Bytes, len(body))
	}

	// What was delivered whole is not aborted: a full read, a HEAD, and a
	// range that sent exactly what it promised.
	if resp, got := g.mustGet(path); resp.StatusCode != http.StatusOK || got != body {
		t.Fatalf("status %d, %d bytes", resp.StatusCode, len(got))
	}
	if o := <-outcomes; o.Aborted() || o.Bytes != int64(len(body)) {
		t.Errorf("a full read was recorded as %+v", o)
	}
	if _, _, err := g.do(http.MethodHead, path); err != nil {
		t.Fatal(err)
	}
	if o := <-outcomes; o.Aborted() || o.Bytes != 0 {
		t.Errorf("a HEAD sends no body and is complete, recorded as %+v", o)
	}
	if resp, got := g.mustGet(path, "Range", "bytes=0-99"); resp.StatusCode != http.StatusPartialContent || len(got) != 100 {
		t.Fatalf("range: status %d, %d bytes", resp.StatusCode, len(got))
	}
	if o := <-outcomes; o.Aborted() || o.Bytes != 100 {
		t.Errorf("a range delivered whole was recorded as %+v", o)
	}
}
