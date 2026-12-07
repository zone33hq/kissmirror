package main

import (
	"bufio"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"syscall"
	"time"
)

// What the scenario does as a tunnel's client does (tunnel spec §10, §14):
// a CONNECT on the tunnel listener with the token as the password of Basic
// authentication, then the bytes of the connection to the target.

// dialer opens one connection to the target, directly or through a tunnel.
type dialer func() (net.Conn, error)

const connectTimeout = 30 * time.Second

func dialDirect(target string) dialer {
	return func() (net.Conn, error) { return net.DialTimeout("tcp", target, connectTimeout) }
}

// dialTunnel returns once the proxy has answered 200: the time that takes is
// the connect latency of a tunnel, the TCP connect to the listener included.
func dialTunnel(proxy, token, target string) dialer {
	cred := "Basic " + base64.StdEncoding.EncodeToString([]byte("token:"+token))
	return func() (net.Conn, error) {
		c, err := net.DialTimeout("tcp", proxy, connectTimeout)
		if err != nil {
			return nil, err
		}
		c.SetDeadline(time.Now().Add(connectTimeout))
		if _, err := fmt.Fprintf(c, "CONNECT %s HTTP/1.1\r\nHost: %s\r\nProxy-Authorization: %s\r\n\r\n", target, target, cred); err != nil {
			c.Close()
			return nil, err
		}
		br := bufio.NewReader(c)
		resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
		if err != nil {
			c.Close()
			return nil, err
		}
		if resp.StatusCode != http.StatusOK {
			c.Close()
			return nil, fmt.Errorf("CONNECT %s: %s", target, resp.Status)
		}
		c.SetDeadline(time.Time{})
		// Nothing follows the 200 until we speak, so the reader holds no
		// bytes of the tunnel; keep it anyway, as a client would.
		return &bufferedConn{Conn: c, r: br}, nil
	}
}

type bufferedConn struct {
	net.Conn
	r *bufio.Reader
}

func (b *bufferedConn) Read(p []byte) (int, error) { return b.r.Read(p) }

// serveEcho is the origin: every byte it reads goes back. The scenario's
// load is symmetric, so a tunnel is measured in both directions at once.
func serveEcho(ln net.Listener) {
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		go func() {
			defer c.Close()
			io.Copy(c, c)
		}()
	}
}

func waitForSignal() {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGINT, syscall.SIGTERM)
	<-ch
}

// serveZone answers A queries over UDP from a name table, the resolver a
// tunnel repo's hosts are looked up with (tunnel.resolver, spec ruling 12):
// the origin is on a private address, which a real name would not be, and
// loopback is refused whatever repo asks (tunnel spec §7.2). It is the shape
// of internal/tunnel's test fixture.
func serveZone(pc net.PacketConn, zone map[string]netip.Addr) {
	buf := make([]byte, 512)
	for {
		n, from, err := pc.ReadFrom(buf)
		if err != nil {
			return
		}
		if resp := zoneAnswer(buf[:n], zone); resp != nil {
			pc.WriteTo(resp, from)
		}
	}
}

func zoneAnswer(q []byte, zone map[string]netip.Addr) []byte {
	if len(q) < 12 {
		return nil
	}
	name, i := "", 12
	for i < len(q) && q[i] != 0 {
		l := int(q[i])
		if i+1+l > len(q) {
			return nil
		}
		if name != "" {
			name += "."
		}
		name += string(q[i+1 : i+1+l])
		i += 1 + l
	}
	if i+5 > len(q) {
		return nil
	}
	qtype := uint16(q[i+1])<<8 | uint16(q[i+2])
	question := q[12 : i+5]
	addr, known := zone[name]
	var answers []byte
	count := 0
	if known && qtype == 1 && addr.Is4() {
		raw := addr.AsSlice()
		answers = append([]byte{0xc0, 0x0c, 0, 1, 0, 1, 0, 0, 0, 60, 0, 4}, raw...)
		count = 1
	}
	rcode := byte(0)
	if !known {
		rcode = 3
	}
	resp := []byte{q[0], q[1], 0x81, 0x80 | rcode, 0, 1, 0, byte(count), 0, 0, 0, 0}
	resp = append(resp, question...)
	return append(resp, answers...)
}
