package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// One line per client request, with no query string and the client the
// reverse proxy named (spec §11.5).
func TestRequestLogLine(t *testing.T) {
	g := newRig(t)
	g.serveFile("/dist/tool.tar.gz", "the bytes")
	g.get("/tools/dist/tool.tar.gz?token=secret&v=2", "X-Forwarded-For", "203.0.113.7, 10.0.0.1")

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
		t.Errorf("client %v, want the first X-Forwarded-For value", attrs["client"])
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

func TestClientAddr(t *testing.T) {
	for _, tc := range []struct{ remote, xff, want string }{
		{"10.1.2.3:4567", "", "10.1.2.3"},
		{"10.1.2.3:4567", "203.0.113.7", "203.0.113.7"},
		{"10.1.2.3:4567", " 203.0.113.7 , 10.0.0.1", "203.0.113.7"},
		{"10.1.2.3:4567", ",10.0.0.1", "10.1.2.3"},
		{"a-unix-socket", "", "a-unix-socket"},
	} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.RemoteAddr = tc.remote
		if tc.xff != "" {
			r.Header.Set("X-Forwarded-For", tc.xff)
		}
		if got := ClientAddr(r); got != tc.want {
			t.Errorf("remote %q xff %q: %q, want %q", tc.remote, tc.xff, got, tc.want)
		}
	}
}
