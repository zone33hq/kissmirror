package tunnel

import (
	"encoding/binary"
	"net"
	"net/netip"
	"strings"
	"testing"
)

// dnsFixture answers A and AAAA queries over UDP from a name table, the
// smallest DNS server a Go resolver will talk to. A known name without
// records of the asked type gets an empty answer, an unknown one NXDOMAIN.
// Plan W's e2e fixture copies this shape.
func dnsFixture(t *testing.T, zone map[string][]netip.Addr) string {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pc.Close() })
	go func() {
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
	}()
	return pc.LocalAddr().String()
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
	addrs, known := zone[strings.Join(labels, ".")]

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
