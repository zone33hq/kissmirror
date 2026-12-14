package upstream

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
)

func TestIsLocal(t *testing.T) {
	for addr, want := range map[string]bool{
		"127.0.0.1":        true,
		"127.8.9.10":       true,
		"::1":              true,
		"::ffff:127.0.0.1": true,
		"0.0.0.0":          true,
		"::":               true,
		"169.254.169.254":  true,
		"fe80::1":          true,
		"10.0.0.1":         false,
		"192.168.1.10":     false,
		"fd00::1":          false,
		"151.101.0.223":    false,
	} {
		if got := isLocal(netip.MustParseAddr(addr)); got != want {
			t.Errorf("isLocal(%s) = %v, want %v", addr, got, want)
		}
	}
}

// An upstream on another machine that redirects to this one must not reach
// what listens on loopback, the admin API first of all (core spec §7.1).
func TestARedirectTargetIsRefusedALocalAddress(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())

	dial := dialFunc(map[string]bool{"files.example": true}, false)
	for _, host := range []string{"localhost", "127.0.0.1"} {
		_, err := dial(context.Background(), "tcp", net.JoinHostPort(host, port))
		var le *LocalAddressError
		if !errors.As(err, &le) {
			t.Fatalf("dialling %s: got %v, want a LocalAddressError", host, err)
		}
	}

	// A host the configuration names may be local: a proxy on localhost.
	conn, err := dialFunc(map[string]bool{"localhost": true}, false)(context.Background(), "tcp", net.JoinHostPort("localhost", port))
	if err != nil {
		t.Fatalf("a configured local host must be reached: %v", err)
	}
	conn.Close()

	// An upstream configured on this machine keeps its local redirects.
	conn, err = dialFunc(nil, true)(context.Background(), "tcp", net.JoinHostPort("127.0.0.1", port))
	if err != nil {
		t.Fatalf("an upstream on this machine must keep its local redirects: %v", err)
	}
	conn.Close()
}

func TestLocalHost(t *testing.T) {
	for host, want := range map[string]bool{"localhost": true, "LOCALHOST": true, "127.0.0.1": true, "::1": true, "pypi.org": false, "10.0.0.5": false} {
		if got := localHost(host); got != want {
			t.Errorf("localHost(%q) = %v, want %v", host, got, want)
		}
	}
}
