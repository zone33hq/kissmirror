package upstream

import (
	"context"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/config"
)

// cuttable is a listener whose network can be cut the way a partition or a
// `docker network disconnect` cuts it: the connections already open stay
// open but carry nothing more in either direction — a read gets no byte, a
// write never leaves — and a new connection fails at once. Nothing is closed,
// so no FIN or RST tells the client: exactly what a pooled connection sees
// when the route to its peer disappears.
type cuttable struct {
	net.Listener
	cutOnce, releaseOnce sync.Once
	cutC                 chan struct{} // closed by cut
	released             chan struct{} // closed at the end of the test, to let everything go
}

func newCuttable(l net.Listener) *cuttable {
	return &cuttable{Listener: l, cutC: make(chan struct{}), released: make(chan struct{})}
}

func (l *cuttable) cut()     { l.cutOnce.Do(func() { close(l.cutC) }) }
func (l *cuttable) release() { l.releaseOnce.Do(func() { close(l.released) }) }

func (l *cuttable) isCut() bool {
	select {
	case <-l.cutC:
		return true
	default:
		return false
	}
}

func (l *cuttable) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		if l.isCut() {
			// A dial after the cut fails at once, as ENETUNREACH does: the
			// connection is dropped before a byte is exchanged.
			c.Close()
			continue
		}
		return &cuttableConn{Conn: c, l: l}, nil
	}
}

type cuttableConn struct {
	net.Conn
	l *cuttable
}

// Read blocks for good once the network is cut. A read already waiting when
// the cut comes returns what the kernel had, and that is thrown away: a byte
// the client sent after the cut never reached the server.
func (c *cuttableConn) Read(p []byte) (int, error) {
	if !c.l.isCut() {
		n, err := c.Conn.Read(p)
		if !c.l.isCut() {
			return n, err
		}
	}
	<-c.l.released
	return 0, net.ErrClosed
}

func (c *cuttableConn) Write(p []byte) (int, error) {
	if c.l.isCut() {
		<-c.l.released
		return 0, net.ErrClosed
	}
	return c.Conn.Write(p)
}

// cuttableServer starts an upstream over TLS whose network the test can cut,
// speaking HTTP/2 when h2 is set and HTTP/1.1 otherwise, and a client that
// trusts it.
func cuttableServer(t *testing.T, h2 bool, h http.Handler) (*Client, *cuttable, string) {
	t.Helper()
	srv := httptest.NewUnstartedServer(h)
	srv.EnableHTTP2 = h2
	l := newCuttable(srv.Listener)
	srv.Listener = l
	srv.StartTLS()
	t.Cleanup(srv.Close)
	// Registered after srv.Close, so run before it: the handlers and the
	// connections blocked by the cut are let go first.
	t.Cleanup(l.release)

	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	return newClient(t, newDeps(), srv.URL, nil, config.Egress{CAFile: ca}), l, srv.URL
}

// shortPings shortens the health check of HTTP/2 connections for one test.
func shortPings(t *testing.T) {
	t.Helper()
	after, timeout := pingAfter, pingTimeout
	pingAfter, pingTimeout = 100*time.Millisecond, 100*time.Millisecond
	t.Cleanup(func() { pingAfter, pingTimeout = after, timeout })
}

// patience bounds a request after the cut, so that a test that fails says so
// in seconds rather than after the header timeout.
func patience(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// get fetches path and reads its body, and says which protocol answered.
func get(t *testing.T, c *Client, url string) (string, string) {
	t.Helper()
	resp, err := c.Fetch(ctx, http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	return body(t, resp), resp.Proto
}

// P1: the network dies under a pooled HTTP/2 connection. The next request
// goes down that connection, which nothing has closed, and used to wait the
// whole response header timeout (30 s, and 90 s over the three attempts of a
// page) before the engine could answer stale. The health check of the
// connection finds it dead within pingAfter + pingTimeout; the request fails
// then, and the one after it dials, which fails at once.
func TestARequestOnADeadHTTP2ConnectionFailsFast(t *testing.T) {
	shortPings(t)
	c, l, url := cuttableServer(t, true, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "ok")
	}))
	if b, proto := get(t, c, url+"/a"); b != "ok" || proto != "HTTP/2.0" {
		t.Fatalf("the first fetch: %q over %s", b, proto)
	}

	l.cut()
	start := time.Now()
	_, err := c.Fetch(patience(t), http.MethodGet, url+"/a", nil)
	if err == nil {
		t.Fatal("a request after the cut must fail")
	}
	// Ten times the health check's bound, and a fraction of the 30 s the
	// request waited before.
	if took := time.Since(start); took > 2*time.Second {
		t.Fatalf("the request failed after %s: the dead connection was not detected (%v)", took, err)
	}

	// The dead connection is gone: the next request dials, and a dial that
	// cannot reach the upstream fails at once.
	start = time.Now()
	if _, err := c.Fetch(patience(t), http.MethodGet, url+"/a", nil); err == nil {
		t.Fatal("a request after the cut must fail")
	}
	if took := time.Since(start); took > 500*time.Millisecond {
		t.Fatalf("the request after the first failure took %s", took)
	}
}

// The same through Page, whose three attempts each used to wait the header
// timeout on the same dead connection.
func TestAPageOnADeadHTTP2ConnectionFailsFast(t *testing.T) {
	shortPings(t)
	c, l, url := cuttableServer(t, true, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "<html>page</html>")
	}))
	if p, err := c.Page(ctx, url+"/simple/x/", nil); err != nil || p.Status != http.StatusOK {
		t.Fatalf("the first page: %+v %v", p, err)
	}
	l.cut()
	start := time.Now()
	if _, err := c.Page(patience(t), url+"/simple/x/", nil); err == nil {
		t.Fatal("a page after the cut must fail")
	}
	// The health check's bound plus the two retry delays (1.2 s), with room.
	if took := time.Since(start); took > 3*time.Second {
		t.Fatalf("the page failed after %s", took)
	}
}

// The health check tells a dead connection from a slow upstream: a server
// that takes its time before its headers, or between the bytes of a body,
// still answers the pings, and its answer arrives whole. The waits are many
// times the health check's bound.
func TestASlowHTTP2UpstreamIsNotADeadOne(t *testing.T) {
	shortPings(t)
	wait := 5 * (pingAfter + pingTimeout)
	c, _, url := cuttableServer(t, true, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(wait) // a slow registry token realm, a busy repository manager
		w.Header().Set("Content-Length", "6")
		io.WriteString(w, "abc")
		w.(http.Flusher).Flush()
		time.Sleep(wait) // a body that trickles
		io.WriteString(w, "def")
	}))
	if b, proto := get(t, c, url+"/slow"); b != "abcdef" || proto != "HTTP/2.0" {
		t.Fatalf("a slow upstream: %q over %s", b, proto)
	}
	if c.BreakerOpen() {
		t.Error("a slow upstream is not a failing one")
	}
}

// HTTP/1.1 has no ping: a request on a dead pooled connection waits the
// header timeout, which is the documented limit. What the client does ensure
// is that it waits once: the failure closes the other idle connections of
// the upstream, which died with the network, so the next request dials —
// and fails at once — instead of taking the next dead one from the pool.
func TestAFailureClosesTheIdleConnections(t *testing.T) {
	c, l, url := cuttableServer(t, false, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/wait" {
			// Holds two requests together, so that the pool ends with two
			// connections.
			time.Sleep(100 * time.Millisecond)
		}
		io.WriteString(w, "ok")
	}))
	c.http.Transport.(*http.Transport).ResponseHeaderTimeout = 200 * time.Millisecond
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			if b, proto := get(t, c, url+"/wait"); b != "ok" || proto != "HTTP/1.1" {
				t.Errorf("the first fetches: %q over %s", b, proto)
			}
		})
	}
	wg.Wait()

	l.cut()
	_, err := c.Fetch(ctx, http.MethodGet, url+"/a", nil)
	if err == nil || !strings.Contains(err.Error(), "timeout awaiting response headers") {
		t.Fatalf("the first request after the cut waits the header timeout: %v", err)
	}
	_, err = c.Fetch(ctx, http.MethodGet, url+"/a", nil)
	var ne net.Error
	if err == nil || (errors.As(err, &ne) && ne.Timeout()) {
		t.Fatalf("the second request must dial and fail at once, not wait on the other dead connection: %v", err)
	}
}
