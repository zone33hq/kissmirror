// Package tunnel holds the fixtures of the tunnel rows of the client matrix
// (tunnel spec §10, §14): a TLS origin the tunnels reach, the test CAs it and
// the TLS tunnel listener are issued by, and the DNS server KissMirror
// resolves tunnel hosts with (tunnel.resolver, spec ruling 12). The clients
// never resolve these names: a CONNECT carries the name, and only KissMirror
// looks it up.
package tunnel

import (
	"encoding/binary"
	"io"
	"net"
	"net/netip"
	"strings"
	"testing"
)

// DNS answers A and AAAA queries from a name table, over UDP and over TCP on
// the same loopback port, which is what Go's resolver asks (TCP after a
// truncated answer). It has the shape of internal/tunnel's dnsFixture: a
// known name without records of the asked type gets an empty answer, an
// unknown one NXDOMAIN.
type DNS struct {
	addr string
}

// Addr is the server's address, IP and port, as tunnel.resolver takes it.
func (d *DNS) Addr() string { return d.addr }

// StartDNS runs the server for the duration of the test.
func StartDNS(t testing.TB, zone map[string][]netip.Addr) *DNS {
	t.Helper()
	// The UDP port is taken first and the TCP one asked for the same number;
	// another process may hold that TCP port, so a few ports are tried.
	for range 10 {
		pc, err := net.ListenPacket("udp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		ln, err := net.Listen("tcp", pc.LocalAddr().String())
		if err != nil {
			pc.Close()
			continue
		}
		t.Cleanup(func() { pc.Close(); ln.Close() })
		go serveUDP(pc, zone)
		go serveTCP(ln, zone)
		return &DNS{addr: pc.LocalAddr().String()}
	}
	t.Fatal("no loopback port was free for both UDP and TCP")
	return nil
}

func serveUDP(pc net.PacketConn, zone map[string][]netip.Addr) {
	buf := make([]byte, 512)
	for {
		n, from, err := pc.ReadFrom(buf)
		if err != nil {
			return
		}
		if resp := dnsAnswer(buf[:n], zone); resp != nil {
			pc.WriteTo(resp, from)
		}
	}
}

// serveTCP answers each message of a connection, every one framed by its
// two-byte length (RFC 1035 §4.2.2).
func serveTCP(ln net.Listener, zone map[string][]netip.Addr) {
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		go func() {
			defer c.Close()
			for {
				var size [2]byte
				if _, err := io.ReadFull(c, size[:]); err != nil {
					return
				}
				q := make([]byte, binary.BigEndian.Uint16(size[:]))
				if _, err := io.ReadFull(c, q); err != nil {
					return
				}
				resp := dnsAnswer(q, zone)
				if resp == nil {
					return
				}
				if _, err := c.Write(append(binary.BigEndian.AppendUint16(nil, uint16(len(resp))), resp...)); err != nil {
					return
				}
			}
		}()
	}
}

func dnsAnswer(q []byte, zone map[string][]netip.Addr) []byte {
	if len(q) < 12 {
		return nil
	}
	// One question: labels, a zero byte, type, class.
	var labels []string
	i := 12
	for i < len(q) && q[i] != 0 {
		l := int(q[i])
		if i+1+l > len(q) {
			return nil
		}
		labels = append(labels, string(q[i+1:i+1+l]))
		i += 1 + l
	}
	if i+5 > len(q) {
		return nil
	}
	qtype := binary.BigEndian.Uint16(q[i+1:])
	question := q[12 : i+5]
	addrs, known := zone[strings.ToLower(strings.Join(labels, "."))]

	var answers []byte
	count := 0
	for _, a := range addrs {
		if (qtype == 1 && a.Is4()) || (qtype == 28 && a.Is6()) {
			raw := a.AsSlice()
			// Name pointer to the question, type, class IN, TTL 60, length, data.
			answers = append(answers, 0xc0, 0x0c, 0, byte(qtype), 0, 1, 0, 0, 0, 60, 0, byte(len(raw)))
			answers = append(answers, raw...)
			count++
		}
	}
	rcode := byte(0)
	if !known {
		rcode = 3
	}
	resp := []byte{q[0], q[1], 0x81, 0x80 | rcode, 0, 1, byte(count >> 8), byte(count), 0, 0, 0, 0}
	resp = append(resp, question...)
	return append(resp, answers...)
}
