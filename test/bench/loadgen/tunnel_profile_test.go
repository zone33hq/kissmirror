package main

import (
	"bufio"
	"encoding/base64"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/tunnel"
)

// fakeProxy is the smallest CONNECT proxy: it checks the Basic credential,
// dials the target and copies both ways, which is all the scenario asks of a
// tunnel (tunnel spec §14).
func fakeProxy(t *testing.T, token string) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	want := "Basic " + base64.StdEncoding.EncodeToString([]byte("token:"+token))
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				br := bufio.NewReader(c)
				req, err := http.ReadRequest(br)
				if err != nil || req.Method != http.MethodConnect || req.Header.Get("Proxy-Authorization") != want {
					io.WriteString(c, "HTTP/1.1 407 Proxy Authentication Required\r\n\r\n")
					return
				}
				up, err := net.Dial("tcp", req.Host)
				if err != nil {
					io.WriteString(c, "HTTP/1.1 502 Bad Gateway\r\n\r\n")
					return
				}
				io.WriteString(c, "HTTP/1.1 200 Connection Established\r\n\r\n")
				// The real relay, not a copy loop: what the scenario
				// measures is internal/tunnel's.
				tunnel.Relay(&bufferedConn{Conn: c, r: br}, up, time.Minute, nil)
			}()
		}
	}()
	return ln.Addr().String()
}

func echoOrigin(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go serveEcho(ln)
	return ln.Addr().String()
}

// TestTunnelProfile: the scenario opens 1 and 1,000 concurrent tunnels to an
// echo origin and reports throughput and the connect latency of each, beside
// a direct connection's, so that what a tunnel adds is a difference of two
// columns of the same run (tunnel spec §14).
func TestTunnelProfile(t *testing.T) {
	origin := echoOrigin(t)
	proxy := fakeProxy(t, "s3cret")
	res, err := runTunnel(tunnelOptions{
		Proxy: proxy, Token: "s3cret", Target: origin, Direct: origin,
		Counts: []int{1, 1000}, Bytes: 4 << 20, Label: "loopback",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Legs) != 2 {
		t.Fatalf("%d legs, want one per count", len(res.Legs))
	}
	for _, l := range res.Legs {
		for name, r := range map[string]legResult{"direct": l.Direct, "tunnel": l.Tunnel} {
			if r.Failed != 0 || r.Opened != l.Conns {
				t.Errorf("%d conns, %s: opened %d, failed %d (%v)", l.Conns, name, r.Opened, r.Failed, r.Errors)
			}
			// Each connection echoes an equal whole share of the bytes.
			if want := int64(4<<20) / int64(l.Conns) * int64(l.Conns); r.Bytes != want {
				t.Errorf("%d conns, %s: %d bytes echoed, want %d", l.Conns, name, r.Bytes, want)
			}
			if r.Connect.n == 0 || r.Wall <= 0 {
				t.Errorf("%d conns, %s: no latency samples or no wall time", l.Conns, name)
			}
		}
	}
	md := res.Markdown()
	for _, want := range []string{"| 1 |", "| 1000 |", "added p50", "added p99", "MB/s", "loopback"} {
		if !strings.Contains(md, want) {
			t.Errorf("the table lacks %q:\n%s", want, md)
		}
	}
}

// A wrong token is a failed tunnel, counted and described, not a hang.
func TestTunnelProfileRefused(t *testing.T) {
	origin := echoOrigin(t)
	proxy := fakeProxy(t, "right")
	d := dialTunnel(proxy, "wrong", origin)
	done := make(chan error, 1)
	go func() { _, err := d(); done <- err }()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "407") {
			t.Fatalf("err = %v, want the proxy's 407", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a refused CONNECT hung")
	}
}

// A dialer that fails on some of the samples shows them in the failed column,
// for one connection as for many.
func TestTunnelProfileCountsSampleFailures(t *testing.T) {
	origin := echoOrigin(t)
	calls := 0
	d := func() (net.Conn, error) {
		calls++
		if calls%3 == 0 && calls <= singleSamples {
			return nil, io.ErrUnexpectedEOF
		}
		return dialDirect(origin)()
	}
	r, err := measureLeg(d, 1, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if r.Failed != singleSamples/3 || len(r.Errors) == 0 {
		t.Fatalf("failed = %d (%v), want %d", r.Failed, r.Errors, singleSamples/3)
	}
}
