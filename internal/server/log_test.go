package server

import (
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf8"
)

// One line per client request, with no query string and the client the
// reverse proxy named (spec §11.5).
func TestRequestLogLine(t *testing.T) {
	g := newRig(t)
	g.serveFile("/dist/tool.tar.gz", "the bytes")
	g.get("/tools/dist/tool.tar.gz?token=secret&v=2", "X-Forwarded-For", "203.0.113.7")

	var attrs map[string]any
	eventually(t, "the request to be logged", func() bool {
		var ok bool
		attrs, ok = g.logs.find("request")
		return ok
	})
	if attrs["repo"] != "tools" {
		t.Errorf("repo %v", attrs["repo"])
	}
	if attrs["path"] != "/tools/dist/tool.tar.gz" {
		t.Errorf("path %v: the query string must never be logged", attrs["path"])
	}
	if attrs["status"] != int64(200) || attrs["result"] != "miss" || attrs["bytes"] != int64(9) {
		t.Errorf("status %v, result %v, bytes %v", attrs["status"], attrs["result"], attrs["bytes"])
	}
	if attrs["upstream"] != "up" || attrs["method"] != http.MethodGet {
		t.Errorf("upstream %v, method %v", attrs["upstream"], attrs["method"])
	}
	if attrs["client"] != "203.0.113.7" {
		t.Errorf("client %v, want the address the trusted proxy named", attrs["client"])
	}
	// The header is trusted from anyone, so the line must still say who
	// really connected: a spoofed X-Forwarded-For cannot erase that.
	if remote, ok := attrs["remote"].(string); !ok || remote == "" || remote == "203.0.113.7" {
		t.Errorf("remote %v, want the connection's own address beside the header's", attrs["remote"])
	}
	if _, ok := attrs["duration_ms"]; !ok {
		t.Error("no duration")
	}
	// Nothing that could hold a credential is in the line.
	for k, v := range attrs {
		if s, ok := v.(string); ok && strings.Contains(s, "secret") {
			t.Errorf("%s = %q leaks the query string", k, s)
		}
	}
}

// Without a forwarding header there is nothing to compare the client against,
// and the line carries no "remote": it would only repeat "client".
func TestRequestLogOmitsRemoteWithoutAForwardedHeader(t *testing.T) {
	g := newRig(t)
	g.serveFile("/a.txt", "x")
	g.get("/tools/a.txt")
	var attrs map[string]any
	eventually(t, "the request to be logged", func() bool {
		var ok bool
		attrs, ok = g.logs.find("request")
		return ok
	})
	if _, ok := attrs["remote"]; ok {
		t.Errorf("remote %v: it repeats client %v", attrs["remote"], attrs["client"])
	}
}

// A request with no result (a refused method, a client that left) is logged
// as such, never as an empty string.
func TestRequestLogOfARefusedMethod(t *testing.T) {
	g := newRig(t)
	if _, _, err := g.try(http.MethodPut, "/tools/a.txt"); err != nil {
		t.Fatal(err)
	}
	var attrs map[string]any
	eventually(t, "the request to be logged", func() bool {
		var ok bool
		attrs, ok = g.logs.find("request")
		return ok
	})
	if attrs["result"] != "none" || attrs["status"] != int64(405) {
		t.Errorf("result %v, status %v", attrs["result"], attrs["status"])
	}
}

// ClientAddr walks X-Forwarded-For from the right and takes the first element
// no trusted proxy accounts for. A proxy appends the peer it saw, so the
// leftmost element is whatever the client itself sent: taking that would let
// the thing being logged dictate what the log says about it.
func TestClientAddr(t *testing.T) {
	// Two sets: the estate's proxies (10.0.0.0/8, which the peer belongs to),
	// and one that names the peer alone.
	estate := func(remote string) bool { return prefixed(remote, "10.") }
	peerOnly := func(remote string) bool { return prefixed(remote, "10.1.2.3") }
	for _, tc := range []struct {
		name    string
		trusted func(string) bool
		remote  string
		xff     string
		want    string
	}{
		{"no header", estate, "10.1.2.3:4567", "", "10.1.2.3"},
		{"one hop", estate, "10.1.2.3:4567", "203.0.113.7", "203.0.113.7"},
		{"the proxy appended itself", estate, "10.1.2.3:4567", " 203.0.113.7 , 10.0.0.1", "203.0.113.7"},
		{"the inner hop is not trusted here", peerOnly, "10.1.2.3:4567", " 203.0.113.7 , 10.0.0.1", "10.0.0.1"},
		{"the client prepended a name", estate, "10.1.2.3:4567", "evil, 203.0.113.7", "203.0.113.7"},
		{"no address at all", estate, "10.1.2.3:4567", "not-an-ip", "10.1.2.3"},
		{"every element is a trusted proxy", estate, "10.1.2.3:4567", "10.0.0.2, 10.0.0.1", "10.1.2.3"},
		{"an empty element", estate, "10.1.2.3:4567", ",10.0.0.1", "10.1.2.3"},
		{"an interface zone is not the client", peerOnly, "10.1.2.3:4567", "fe80::1%eth0", "fe80::1"},
		{"an untrusted peer decides nothing", estate, "203.0.113.9:1234", "198.51.100.1", "203.0.113.9"},
		{"a peer that is no address", estate, "a-unix-socket", "", "a-unix-socket"},
	} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.RemoteAddr = tc.remote
		if tc.xff != "" {
			r.Header.Set("X-Forwarded-For", tc.xff)
		}
		if got := ClientAddr(r, tc.trusted); got != tc.want {
			t.Errorf("%s (remote %q, xff %q): %q, want %q", tc.name, tc.remote, tc.xff, got, tc.want)
		}
	}
	// Nobody named, nobody believed.
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.RemoteAddr = "10.1.2.3:4567"
	r.Header.Set("X-Forwarded-For", "203.0.113.7")
	if got := ClientAddr(r, nil); got != "10.1.2.3" {
		t.Errorf("without trusted_proxies: %q, want the peer", got)
	}
}

// prefixed is the tests' stand-in for a prefix list: the address with or
// without its port begins with this.
func prefixed(remote, with string) bool {
	if host, _, err := net.SplitHostPort(remote); err == nil {
		remote = host
	}
	return strings.HasPrefix(remote, with)
}

// A client decides how long its own request line is — net/http accepts one up
// to MaxHeaderBytes — so the path a log line carries is bounded.
func TestRequestLogBoundsThePath(t *testing.T) {
	g := newRig(t)
	g.get("/tools/" + strings.Repeat("a", 3000))
	var attrs map[string]any
	eventually(t, "the request to be logged", func() bool {
		var ok bool
		attrs, ok = g.logs.find("request")
		return ok
	})
	path, _ := attrs["path"].(string)
	if len(path) > maxLoggedPath+8 {
		t.Errorf("the log line carries %d bytes of path", len(path))
	}
	if !strings.HasPrefix(path, "/tools/aaa") || !strings.HasSuffix(path, "…") {
		t.Errorf("path %q, want the head of the request's path and a cut marker", path)
	}
}

func TestBoundPath(t *testing.T) {
	if got := boundPath("/short"); got != "/short" {
		t.Errorf("a short path was changed: %q", got)
	}
	exact := "/" + strings.Repeat("a", maxLoggedPath-1)
	if got := boundPath(exact); got != exact {
		t.Errorf("a path of exactly the bound was cut to %d bytes", len(got))
	}
	// The cut falls inside a two-byte rune here, and must not leave half of
	// one in the log.
	got := boundPath("/" + strings.Repeat("é", 2000))
	if !strings.HasSuffix(got, "…") || len(got) > maxLoggedPath+len("…") {
		t.Errorf("%q (%d bytes)", got[max(0, len(got)-16):], len(got))
	}
	if !utf8.ValidString(got) {
		t.Errorf("the cut left an invalid rune: %q", got[max(0, len(got)-16):])
	}
}

// `log.requests: errors` keeps the line for what an operator would look for
// — a status of 400 or more, a stale answer, a cut transfer — and drops the
// clean hits and misses that make up a busy mirror's traffic (spec §11.5).
// Metrics and /_status are untouched: only "which one" depends on the
// setting, never "how many".
func TestLogRequestsErrorsKeepsOnlyTheInterestingLines(t *testing.T) {
	g := newRig(t, func(o *rigOptions) { o.LogRequests = "errors" })
	g.serveFile("/a.txt", "x")
	g.get("/tools/a.txt") // a miss
	g.get("/tools/a.txt") // a hit
	if lines := g.logs.all("request"); len(lines) != 0 {
		t.Fatalf("%d request lines for a miss and a hit under errors: %v", len(lines), lines)
	}
	g.get("/tools/missing.txt")                                         // 404 from the upstream: notfound
	if _, _, err := g.try(http.MethodPut, "/tools/a.txt"); err != nil { // 405
		t.Fatal(err)
	}
	var lines []map[string]any
	eventually(t, "the two refusals to be logged", func() bool {
		lines = g.logs.all("request")
		return len(lines) >= 2
	})
	if len(lines) != 2 || lines[0]["status"] != int64(404) || lines[1]["status"] != int64(405) {
		t.Errorf("lines under errors: %v", lines)
	}
}

// `log.requests: none` writes no request line at all, whatever happened; the
// engine's hook still runs, so the metrics and the tallies are counted.
func TestLogRequestsNoneLogsNothing(t *testing.T) {
	g := newRig(t, func(o *rigOptions) { o.LogRequests = "none" })
	g.serveFile("/a.txt", "x")
	g.get("/tools/a.txt")
	g.get("/tools/missing.txt")
	if _, _, err := g.try(http.MethodPut, "/tools/a.txt"); err != nil {
		t.Fatal(err)
	}
	if lines := g.logs.all("request"); len(lines) != 0 {
		t.Errorf("%d request lines under none: %v", len(lines), lines)
	}
}

// The selection itself, over every result the engine can report.
func TestRequestLineWanted(t *testing.T) {
	cases := []struct {
		mode    string
		status  int
		result  string
		aborted bool
		want    bool
	}{
		{"all", 200, "hit", false, true},
		{"", 200, "hit", false, true}, // unset: the default
		{"errors", 200, "hit", false, false},
		{"errors", 200, "miss", false, false},
		{"errors", 200, "passthrough", false, false},
		{"errors", 200, "stale", false, true},
		{"errors", 200, "hit", true, true},
		{"errors", 403, "denied", false, true},
		{"errors", 404, "notfound", false, true},
		{"errors", 405, "none", false, true},
		{"errors", 502, "error", false, true},
		{"none", 502, "error", true, false},
	}
	for _, c := range cases {
		if got := requestLineWanted(c.mode, c.status, c.result, c.aborted); got != c.want {
			t.Errorf("%s %d %s aborted=%v: %v, want %v", c.mode, c.status, c.result, c.aborted, got, c.want)
		}
	}
}
