package tunnel

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"io"
	"math/big"
	"net"
	"testing"
	"time"
)

// tcpPair returns the two ends of a real loopback TCP connection, so that
// CloseWrite exists on both.
func tcpPair(t *testing.T) (a, b net.Conn) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	ch := make(chan net.Conn, 1)
	go func() {
		c, _ := ln.Accept()
		ch <- c
	}()
	a, err = net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	b = <-ch
	t.Cleanup(func() { a.Close(); b.Close() })
	return a, b
}

// relayRig wires: peerC <-> client ==Relay== dest <-> peerD. The test plays
// peerC (the real client) and peerD (the destination).
type relayRig struct {
	peerC, peerD net.Conn
	client, dest net.Conn
	c            *Counters
	done         chan error
}

func startRelay(t *testing.T, idle time.Duration) *relayRig {
	t.Helper()
	r := &relayRig{c: &Counters{}, done: make(chan error, 1)}
	r.peerC, r.client = tcpPair(t)
	r.dest, r.peerD = tcpPair(t)
	go func() { r.done <- Relay(r.client, r.dest, idle, r.c) }()
	return r
}

func (r *relayRig) wait(t *testing.T) error {
	t.Helper()
	select {
	case err := <-r.done:
		return err
	case <-time.After(10 * time.Second):
		t.Fatal("Relay did not return")
		return nil
	}
}

func TestRelayBothWays(t *testing.T) {
	r := startRelay(t, time.Minute)
	const n = 1 << 20
	up := bytes.Repeat([]byte("u"), n)
	down := bytes.Repeat([]byte("d"), n)
	gotUp := make(chan []byte, 1)
	gotDown := make(chan []byte, 1)
	go func() { b, _ := io.ReadAll(r.peerD); gotUp <- b }()
	go func() { b, _ := io.ReadAll(r.peerC); gotDown <- b }()
	go func() { r.peerC.Write(up); r.peerC.(*net.TCPConn).CloseWrite() }()
	go func() { r.peerD.Write(down); r.peerD.(*net.TCPConn).CloseWrite() }()
	if !bytes.Equal(<-gotUp, up) || !bytes.Equal(<-gotDown, down) {
		t.Fatal("bytes differ")
	}
	if err := r.wait(t); err != nil {
		t.Fatalf("Relay = %v", err)
	}
	if r.c.In.Load() != n || r.c.Out.Load() != n {
		t.Fatalf("counters in=%d out=%d, want %d each", r.c.In.Load(), r.c.Out.Load(), n)
	}
}

func TestRelayHalfCloseClient(t *testing.T) {
	r := startRelay(t, time.Minute)
	r.peerC.Write([]byte("request"))
	r.peerC.(*net.TCPConn).CloseWrite()
	got, err := io.ReadAll(r.peerD)
	if err != nil || string(got) != "request" {
		t.Fatalf("dest read %q, %v", got, err)
	}
	reply := bytes.Repeat([]byte("r"), 100000)
	r.peerD.Write(reply)
	r.peerD.Close()
	back, _ := io.ReadAll(r.peerC)
	if !bytes.Equal(back, reply) {
		t.Fatalf("client read %d bytes, want %d", len(back), len(reply))
	}
	if err := r.wait(t); err != nil {
		t.Fatal(err)
	}
}

func TestRelayHalfCloseDest(t *testing.T) {
	r := startRelay(t, time.Minute)
	r.peerD.Write([]byte("banner"))
	r.peerD.(*net.TCPConn).CloseWrite()
	got, err := io.ReadAll(r.peerC)
	if err != nil || string(got) != "banner" {
		t.Fatalf("client read %q, %v", got, err)
	}
	reply := bytes.Repeat([]byte("r"), 100000)
	r.peerC.Write(reply)
	r.peerC.Close()
	back, _ := io.ReadAll(r.peerD)
	if !bytes.Equal(back, reply) {
		t.Fatalf("dest read %d bytes, want %d", len(back), len(reply))
	}
	if err := r.wait(t); err != nil {
		t.Fatal(err)
	}
}

func TestRelayIdle(t *testing.T) {
	r := startRelay(t, 100*time.Millisecond)
	start := time.Now()
	if err := r.wait(t); !errors.Is(err, ErrIdle) {
		t.Fatalf("Relay = %v, want ErrIdle", err)
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("idle took %v", d)
	}
	// Both conns were closed: a write on either fails.
	if _, err := r.client.Write([]byte("x")); err == nil {
		t.Fatal("client conn still open")
	}
	if _, err := r.dest.Write([]byte("x")); err == nil {
		t.Fatal("dest conn still open")
	}
}

func TestRelayIdleResetByTraffic(t *testing.T) {
	r := startRelay(t, 100*time.Millisecond)
	go io.Copy(io.Discard, r.peerD)
	start := time.Now()
	for i := 0; i < 8; i++ {
		if _, err := r.peerC.Write([]byte("x")); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-r.done:
			t.Fatalf("Relay returned early (%v) after %v", err, time.Since(start))
		case <-time.After(50 * time.Millisecond):
		}
	}
	if err := r.wait(t); !errors.Is(err, ErrIdle) {
		t.Fatalf("Relay = %v, want ErrIdle once traffic stops", err)
	}
}

func TestRelayTLSHalfClose(t *testing.T) {
	cert, err := selfSigned()
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	srvCh := make(chan *tls.Conn, 1)
	go func() {
		c, _ := ln.Accept()
		s := tls.Server(c, &tls.Config{Certificates: []tls.Certificate{cert}})
		s.Handshake()
		srvCh <- s
	}()
	peer, err := tls.Dial("tcp", ln.Addr().String(), &tls.Config{InsecureSkipVerify: true})
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()
	client := <-srvCh
	dest, peerD := tcpPair(t)
	c := &Counters{}
	done := make(chan error, 1)
	go func() { done <- Relay(client, dest, time.Minute, c) }()

	// The destination finishes sending: the TLS side must get a close_notify
	// (EOF) while still being able to send.
	peerD.Write([]byte("banner"))
	peerD.(*net.TCPConn).CloseWrite()
	got, err := io.ReadAll(peer)
	if err != nil || string(got) != "banner" {
		t.Fatalf("tls client read %q, %v", got, err)
	}
	peer.Write([]byte("late"))
	peer.CloseWrite()
	back, _ := io.ReadAll(peerD)
	if string(back) != "late" {
		t.Fatalf("dest read %q", back)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Relay did not return")
	}
}

// selfSigned is a throwaway certificate for the TLS half-close test.
func selfSigned() (tls.Certificate, error) {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, err
	}
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "test"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &k.PublicKey, k)
	if err != nil {
		return tls.Certificate{}, err
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: k}, nil
}

func TestRelayNilCounters(t *testing.T) {
	a, b := tcpPair(t)
	c, d := tcpPair(t)
	done := make(chan error, 1)
	go func() { done <- Relay(b, c, time.Minute, nil) }()
	a.Write([]byte("x"))
	a.Close()
	d.Close()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Relay did not return")
	}
}

// A destination streaming to a client that reads slowly but steadily, for
// longer than idle, is not idle: the write blocks on the reader, and the bytes
// read from the destination count as activity.
func TestRelaySlowReaderNotIdle(t *testing.T) {
	r := startRelay(t, 100*time.Millisecond)
	r.peerC.(*net.TCPConn).SetReadBuffer(4096)
	r.client.(*net.TCPConn).SetWriteBuffer(4096)
	r.dest.(*net.TCPConn).SetReadBuffer(4096)
	r.peerD.(*net.TCPConn).SetWriteBuffer(4096)
	go func() {
		chunk := make([]byte, 16<<10)
		for i := 0; i < 400; i++ {
			if _, err := r.peerD.Write(chunk); err != nil {
				return
			}
		}
	}()
	start := time.Now()
	buf := make([]byte, 16<<10)
	for time.Since(start) < 500*time.Millisecond {
		if _, err := io.ReadFull(r.peerC, buf); err != nil {
			t.Fatalf("cut after %v: %v", time.Since(start), err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	select {
	case err := <-r.done:
		t.Fatalf("Relay returned %v after %v", err, time.Since(start))
	default:
	}
}
