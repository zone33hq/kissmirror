package tunnel

import (
	"net/netip"
	"testing"
)

func TestClassify(t *testing.T) {
	for _, tc := range []struct {
		addr    string
		class   string
		private bool
	}{
		{"127.0.0.1", "loopback", false},
		{"127.255.0.1", "loopback", false},
		{"::1", "loopback", false},
		{"169.254.169.254", "link-local", false},
		{"fe80::1", "link-local", false},
		{"0.0.0.0", "unspecified", false},
		{"::", "unspecified", false},
		{"224.0.0.1", "multicast", false},
		{"ff02::1", "multicast", false},
		{"255.255.255.255", "broadcast", false},
		{"10.1.2.3", "private", true},
		{"172.16.0.1", "private", true},
		{"192.168.1.1", "private", true},
		{"100.64.0.1", "shared", true},
		{"fd00::1", "unique local", true},
		{"::ffff:127.0.0.1", "loopback", false},
		{"::ffff:10.0.0.1", "private", true},
		{"1.1.1.1", "", false},
		{"2606:4700::1111", "", false},
		// Addresses that carry an IPv4 address are judged by it (spec
		// §18.6): NAT64's well-known and local prefixes, the last 32 bits,
		// and 6to4, bits 16 to 47.
		{"64:ff9b::a9fe:a9fe", "link-local", false},
		{"64:ff9b::7f00:1", "loopback", false},
		{"64:ff9b::a00:1", "private", true},
		{"64:ff9b::101:101", "", false},
		{"64:ff9b:1::a9fe:a9fe", "link-local", false},
		{"64:ff9b:1:ab::a00:1", "private", true},
		{"2002:7f00:1::1", "loopback", false},
		{"2002:a9fe:a9fe:1::1", "link-local", false},
		{"2002:c0a8:101::1", "private", true},
		{"2002:101:101::1", "", false},
		// IPv4-compatible is refused; :: and ::1 keep their own classes.
		{"::7f00:1", "ipv4-compatible", false},
		{"::101:101", "ipv4-compatible", false},
		{"::2", "ipv4-compatible", false},
		{"fec0::1", "site-local", true},
		{"feff::1", "site-local", true},
	} {
		class, private := Classify(netip.MustParseAddr(tc.addr))
		if class != tc.class || private != tc.private {
			t.Errorf("Classify(%s) = %q, %v; want %q, %v", tc.addr, class, private, tc.class, tc.private)
		}
	}
}

func TestAddressErrorText(t *testing.T) {
	e := &AddressError{Host: "a.test", Addr: netip.MustParseAddr("127.0.0.1"), Class: "loopback"}
	if got, want := e.Error(), "a.test resolves to 127.0.0.1, a loopback address"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

// A zero Addr is not a public address: nothing may be dialled for it.
func TestClassifyInvalid(t *testing.T) {
	class, private := Classify(netip.Addr{})
	if class != "invalid" || private {
		t.Fatalf("Classify(zero) = %q, %v", class, private)
	}
}
