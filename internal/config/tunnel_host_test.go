package config

import (
	"strings"
	"testing"
)

func TestParseTunnelHost(t *testing.T) {
	ok := []struct {
		in   string
		want TunnelHost
	}{
		{"api.stripe.com", TunnelHost{"api.stripe.com", false, 443}},
		{"API.Stripe.com.", TunnelHost{"api.stripe.com", false, 443}},
		{"smtp.tem.scaleway.com:465", TunnelHost{"smtp.tem.scaleway.com", false, 465}},
		{"*.s3.fr-par.scw.cloud", TunnelHost{"s3.fr-par.scw.cloud", true, 443}},
		{"xn--bcher-kva.example", TunnelHost{"xn--bcher-kva.example", false, 443}},
	}
	for _, c := range ok {
		got, err := ParseTunnelHost(c.in)
		if err != nil || got != c.want {
			t.Errorf("ParseTunnelHost(%q) = %+v, %v; want %+v", c.in, got, err, c.want)
		}
	}
	bad := []string{
		"*", "a.*.b", "*a.b", "**.b", "10.0.0.1", "[::1]", "::1", "https://a.b",
		"a.b/path", "a_b.c", "-a.b", "a..b", "bücher.example", "a.b:0", "a.b:65536",
		"a.b:x", strings.Repeat("a", 250) + ".com", strings.Repeat("a", 64) + ".com", "",
	}
	for _, in := range bad {
		_, err := ParseTunnelHost(in)
		if err == nil {
			t.Errorf("ParseTunnelHost(%q) accepted", in)
			continue
		}
		if !strings.Contains(err.Error(), "tunnel host") {
			t.Errorf("ParseTunnelHost(%q) error %q does not name the entry", in, err)
		}
	}
	if _, err := ParseTunnelHost("bücher.example"); err == nil || !strings.Contains(err.Error(), "xn--") {
		t.Errorf("non-ASCII error should ask for the xn-- form, got %v", err)
	}
	if got := len(strings.Repeat("a", 250) + ".com"); got != 254 {
		t.Fatalf("fixture is %d bytes, want 254", got)
	}
}

func TestTunnelHostMatches(t *testing.T) {
	exact, _ := ParseTunnelHost("api.stripe.com")
	wild, _ := ParseTunnelHost("*.s3.fr-par.scw.cloud")
	cases := []struct {
		h    TunnelHost
		host string
		port int
		want bool
	}{
		{exact, "api.stripe.com", 443, true},
		{exact, "API.STRIPE.COM.", 443, true},
		{exact, "api.stripe.com", 444, false},
		{exact, "x.api.stripe.com", 443, false},
		{wild, "b.s3.fr-par.scw.cloud", 443, true},
		{wild, "a.b.s3.fr-par.scw.cloud", 443, true},
		{wild, "s3.fr-par.scw.cloud", 443, false},
		{wild, "evils3.fr-par.scw.cloud", 443, false},
	}
	for _, c := range cases {
		if got := c.h.Matches(c.host, c.port); got != c.want {
			t.Errorf("%s Matches(%q,%d) = %v, want %v", c.h, c.host, c.port, got, c.want)
		}
	}
	if exact.String() != "api.stripe.com:443" || wild.String() != "*.s3.fr-par.scw.cloud:443" {
		t.Errorf("String: %s, %s", exact, wild)
	}
}

func FuzzTunnelHost(f *testing.F) {
	for _, s := range []string{"api.stripe.com", "*.a.b:8443", "A.B.", "[::1]", "a.b:0", "*", "bücher.de", ""} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		h, err := ParseTunnelHost(s)
		if err != nil {
			return
		}
		again, err := ParseTunnelHost(h.String())
		if err != nil || again != h {
			t.Fatalf("%q -> %+v, String %q -> %+v, %v", s, h, h.String(), again, err)
		}
		name := h.Name
		if h.Wildcard {
			name = "x." + name
		}
		if !h.Matches(name, h.Port) {
			t.Fatalf("%+v does not match its own name %q", h, name)
		}
	})
}

func TestValidTunnelName(t *testing.T) {
	long := strings.Repeat("a", 64) + ".test"
	for s, ok := range map[string]bool{
		"api.stripe.com": true, "API.Stripe.com.": true, "a": true, "xn--bcher-kva.example": true,
		"": false, ".": false, "x\r\ny.example.com": false, "a b.example.com": false,
		"1.2.3.4": false, "::1": false, "[::1]": false, "-a.test": false, "a..test": false,
		"*.example.com": false, "bücher.example": false, long: false,
		strings.Repeat("a.", 127) + "a": false,
	} {
		if got := ValidTunnelName(s); got != ok {
			t.Errorf("ValidTunnelName(%q) = %v, want %v", s, got, ok)
		}
	}
}
