package server

import (
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/guides"
)

// X-Forwarded-For is believed only from a peer the operator named. The tests
// connect from loopback, so the two cases are "loopback is trusted" and "it
// is not".
func TestRequestLogHonoursTrustedProxies(t *testing.T) {
	g := newRig(t)
	g.serveFile("/a.txt", "x")
	g.get("/tools/a.txt", "X-Forwarded-For", "203.0.113.7")
	var attrs map[string]any
	eventually(t, "the request to be logged", func() bool {
		var ok bool
		attrs, ok = g.logs.find("request")
		return ok
	})
	if attrs["client"] != "203.0.113.7" {
		t.Errorf("client %v, want the header's value from a trusted proxy", attrs["client"])
	}
	if remote, _ := attrs["remote"].(string); remote == "" || remote == "203.0.113.7" {
		t.Errorf("remote %v: the connection's own address is logged beside the header's", attrs["remote"])
	}
}

// Without trusted_proxies nobody is a proxy: a client cannot decide what the
// log says about it, and a log that the thing it records can dictate is not
// evidence.
func TestRequestLogIgnoresAnUntrustedForwardedFor(t *testing.T) {
	g := newRig(t, func(o *rigOptions) { o.TrustedProxies = []string{"198.51.100.0/24"} })
	g.serveFile("/a.txt", "x")
	g.get("/tools/a.txt", "X-Forwarded-For", "203.0.113.7")
	var attrs map[string]any
	eventually(t, "the request to be logged", func() bool {
		var ok bool
		attrs, ok = g.logs.find("request")
		return ok
	})
	client, _ := attrs["client"].(string)
	if client == "203.0.113.7" {
		t.Fatalf("an untrusted client named itself: %v", attrs)
	}
	if !strings.HasPrefix(client, "127.0.0.1") && !strings.HasPrefix(client, "::1") {
		t.Errorf("client %q, want the connection's own address", client)
	}
	// With nothing to compare against there is no second address to log.
	if _, ok := attrs["remote"]; ok {
		t.Errorf("remote %v: it would only repeat client", attrs["remote"])
	}
}

// The guides print URLs a whole organisation copies, so the same rule decides
// their host (spec §11.7).
func TestGuidesHonourTrustedProxies(t *testing.T) {
	g := newRig(t)
	_, body := g.get(guides.Path+"tools/curl", "X-Forwarded-Host", "mirror.corp", "X-Forwarded-Proto", "https")
	if !strings.Contains(body, "https://mirror.corp") {
		t.Errorf("a trusted proxy's host did not reach the guide:\n%s", body)
	}

	g2 := newRig(t, func(o *rigOptions) { o.TrustedProxies = []string{"198.51.100.0/24"} })
	_, body = g2.get(guides.Path+"tools/curl", "X-Forwarded-Host", "evil.example")
	if strings.Contains(body, "evil.example") {
		t.Errorf("an untrusted peer decided what the guide tells users to configure:\n%s", body)
	}
}
