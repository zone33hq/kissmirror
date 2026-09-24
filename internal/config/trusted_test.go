package config

import (
	"strings"
	"testing"
)

// The default is to trust nobody: the public listener is anonymous, so a
// forwarding header from an untrusted peer decides nothing (spec §11.5).
func TestTrustedProxiesDefaultToNobody(t *testing.T) {
	cfg, err := Load(Options{Data: "/d"})
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.TrustedProxies) != 0 {
		t.Fatalf("trusted_proxies: %v", cfg.TrustedProxies)
	}
	for _, remote := range []string{"127.0.0.1", "10.0.0.1:5000", "::1"} {
		if cfg.TrustsProxy(remote) {
			t.Errorf("%q is trusted by default", remote)
		}
	}
}

func TestTrustsProxy(t *testing.T) {
	cfg, err := loadString(t, "data: /d\ntrusted_proxies: [10.0.0.0/8, \"192.168.1.7\", \"2001:db8::/32\", \"::1\"]\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		remote string
		want   bool
	}{
		{"10.1.2.3", true},
		{"10.1.2.3:4567", true},   // the port is not part of the address
		{"::ffff:10.1.2.3", true}, // a v4 address on a dual-stack listener
		{"11.0.0.1", false},
		{"192.168.1.7", true}, // a bare address is that host alone
		{"192.168.1.8", false},
		{"2001:db8::1", true},
		{"[2001:db8::1]:443", true},
		{"2001:db9::1", false},
		{"::1", true},
		{"a-unix-socket", false}, // not an address: trusted by nothing
		{"", false},
	} {
		if got := cfg.TrustsProxy(tc.remote); got != tc.want {
			t.Errorf("TrustsProxy(%q) = %v, want %v", tc.remote, got, tc.want)
		}
	}
}

// A link-local peer carries the interface it is on — "fe80::1%eth0" — and
// netip.Prefix.Contains is false for any address with a zone. The zone says
// which interface, not which address, so it goes before the match; without
// that a link-local proxy could never be trusted, however it was written.
func TestTrustsProxyIgnoresTheIPv6Zone(t *testing.T) {
	cfg, err := loadString(t, "data: /d\ntrusted_proxies: [\"fe80::/10\", \"fe80::1\"]\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, remote := range []string{"fe80::1%eth0", "[fe80::1%eth0]:8080", "fe80::2%en0", "fe80::1"} {
		if !cfg.TrustsProxy(remote) {
			t.Errorf("TrustsProxy(%q) = false", remote)
		}
	}
	if cfg.TrustsProxy("2001:db8::1%eth0") {
		t.Error("an address outside the prefix is trusted because of its zone")
	}
}

// A network written with host bits set means the network, not nothing.
func TestTrustedProxyPrefixIsMasked(t *testing.T) {
	cfg := &Config{}
	if err := cfg.SetTrustedProxies([]string{"10.0.0.7/8"}); err != nil {
		t.Fatal(err)
	}
	if !cfg.TrustsProxy("10.9.9.9") {
		t.Error("10.0.0.7/8 does not cover 10.9.9.9")
	}
}

// A malformed entry stops the process at load: it would otherwise silently
// change who is believed.
func TestTrustedProxiesAreValidated(t *testing.T) {
	_, err := loadString(t, "data: /d\ntrusted_proxies: [\"not an address\"]\n", nil)
	if err == nil || !strings.Contains(err.Error(), "trusted_proxies") {
		t.Fatalf("err %v", err)
	}
}

// Show writes the list, so that a reload of its output trusts the same
// networks.
func TestShowKeepsTrustedProxies(t *testing.T) {
	cfg, err := loadString(t, "data: /d\ntrusted_proxies: [10.0.0.0/8]\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	out := show(t, cfg)
	if !strings.Contains(out, "trusted_proxies:") || !strings.Contains(out, "10.0.0.0/8") {
		t.Fatalf("Show dropped trusted_proxies:\n%s", out)
	}
	again, err := loadString(t, out, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !again.TrustsProxy("10.1.1.1") {
		t.Error("the reloaded configuration trusts nobody")
	}
}
