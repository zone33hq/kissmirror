package npm

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/cache"
)

// TestWriteEndpointsAreReadOnly is npm spec §4: publish, unpublish, login,
// dist-tag writes and every other write answer 405 with one line, never a
// silent 404, and reach no upstream. The line is the error field of a JSON
// body, the one field npm prints after the status (review 1 I2).
func TestWriteEndpointsAreReadOnly(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "npmjs", services: true})
	for _, c := range []struct{ method, path string }{
		{http.MethodPut, "/npm/lodash"},
		{http.MethodPut, "/npm/@myco%2flib"},
		{http.MethodDelete, "/npm/lodash/-rev/3-abc"},
		{http.MethodPut, "/npm/-/user/org.couchdb.user:bob"},
		{http.MethodPut, "/npm/-/package/lodash/dist-tags/beta"},
		{http.MethodDelete, "/npm/-/package/lodash/dist-tags/beta"},
		{http.MethodPost, "/npm/-/npm/v1/tokens"},
		{http.MethodPost, "/npm/-/v1/search"},
		{http.MethodPost, "/npm/lodash"},
		{http.MethodPatch, "/npm/lodash"},
	} {
		resp, body := g.do(c.method, c.path, `{"x":1}`)
		var refusal struct{ Error string }
		if resp.StatusCode != http.StatusMethodNotAllowed || resp.Header.Get("Allow") != "GET, HEAD" ||
			resp.Header.Get("Content-Type") != "application/json" || json.Unmarshal([]byte(body), &refusal) != nil ||
			refusal.Error != "this mirror is read-only; publishing is not available" {
			t.Errorf("%s %s: %d, Allow %q, Content-Type %q: %s", c.method, c.path, resp.StatusCode, resp.Header.Get("Allow"), resp.Header.Get("Content-Type"), body)
		}
		if a := g.recordedOnce(c.path); a.out.Result != "" || a.out.Status != http.StatusMethodNotAllowed {
			t.Errorf("%s %s recorded %+v: a refused method has no result", c.method, c.path, a.out)
		}
		g.mu.Lock()
		g.answers = nil
		g.mu.Unlock()
	}
	if n := g.ups["npmjs"].count(""); n != 0 {
		t.Errorf("the upstream was asked %d times", n)
	}
}

func TestOtherMethodsAreNotAllowed(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "npmjs", services: true})
	resp, _ := g.do(http.MethodOptions, "/npm/lodash", "")
	if resp.StatusCode != http.StatusMethodNotAllowed || resp.Header.Get("Allow") != "GET, HEAD" {
		t.Errorf("OPTIONS: %d, Allow %q", resp.StatusCode, resp.Header.Get("Allow"))
	}
	// The audit endpoints are POST only.
	for _, p := range []string{"/npm/-/npm/v1/security/advisories/bulk", "/npm/-/npm/v1/security/audits/quick", "/npm/-/npm/v1/security/audits"} {
		resp, _ := g.get(p)
		if resp.StatusCode != http.StatusMethodNotAllowed || resp.Header.Get("Allow") != "POST" {
			t.Errorf("GET %s: %d, Allow %q", p, resp.StatusCode, resp.Header.Get("Allow"))
		}
	}
	// And the search is GET only.
	resp, _ = g.do(http.MethodHead, "/npm/-/v1/search?text=x", "")
	if resp.StatusCode != http.StatusMethodNotAllowed || resp.Header.Get("Allow") != "GET" {
		t.Errorf("HEAD search: %d, Allow %q", resp.StatusCode, resp.Header.Get("Allow"))
	}
	if n := g.ups["npmjs"].count(""); n != 0 {
		t.Errorf("the upstream was asked %d times", n)
	}
}

func TestPathsThatAreNotTheRegistryAPI(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "npmjs", services: true})
	for _, p := range []string{
		"/npm/", "/npm/-/all", "/npm/-/v1/other", "/npm/-/package/lodash", "/npm/-/package/lodash/dist-tags/latest",
		"/npm/lodash/", "/npm/lodash/1.0.0/extra", "/npm/lodash/-", "/npm/-/npm/v1/security",
	} {
		resp, body := g.get(p)
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s: %d %s", p, resp.StatusCode, body)
		}
	}
	if n := g.ups["npmjs"].count(""); n != 0 {
		t.Errorf("the upstream was asked %d times: %+v", n, g.ups["npmjs"].requests(""))
	}
}

// TestAnInvalidNameIsA400 is npm spec §4.1: the rules are applied before
// any upstream is asked.
func TestAnInvalidNameIsA400(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "npmjs"})
	for _, p := range []string{
		"/npm/.hidden", "/npm/_private", "/npm/@scope", "/npm/a%20b", "/npm/node_modules",
		"/npm/@scope/.x", "/npm/a%25b", "/npm/.hidden/1.0.0", "/npm/.hidden/-/x-1.tgz",
		"/npm/-/package/.hidden/dist-tags", "/npm/" + strings.Repeat("a", 215),
	} {
		resp, body := g.get(p)
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("GET %s: %d %s", p, resp.StatusCode, body)
		}
		if resp.Header.Get(cache.CacheHeader) != "" {
			t.Errorf("GET %s carries a cache result: a 400 is about the request", p)
		}
	}
	if n := g.ups["npmjs"].count(""); n != 0 {
		t.Errorf("the upstream was asked %d times", n)
	}
}

func TestAnInvalidFileIsA400(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "npmjs"})
	for _, p := range []string{
		"/npm/x/-/x-1.0.0.tar.gz", "/npm/x/-/.x.tgz", "/npm/x/-/..%2Fx.tgz", "/npm/x/-/a%2Fb.tgz",
		"/npm/x/-/x%00.tgz", "/npm/x/-/.tgz", "/npm/@s/x/-/x-1%0A.tgz",
	} {
		resp, body := g.get(p)
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("GET %s: %d %s", p, resp.StatusCode, body)
		}
	}
	if n := g.ups["npmjs"].count(""); n != 0 {
		t.Errorf("the upstream was asked %d times", n)
	}
}

// TestPingAndWhoami are answered by the mirror itself (npm spec §4.5).
func TestPingAndWhoami(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "npmjs", services: true})
	for _, p := range []string{"/npm/-/ping", "/npm/-/ping?write=true"} {
		resp, body := g.get(p)
		if resp.StatusCode != http.StatusOK || strings.TrimSpace(body) != "{}" || resp.Header.Get("Content-Type") != "application/json" {
			t.Errorf("GET %s: %d %q %q", p, resp.StatusCode, resp.Header.Get("Content-Type"), body)
		}
	}
	resp, _ := g.do(http.MethodHead, "/npm/-/ping", "")
	if resp.StatusCode != http.StatusOK {
		t.Errorf("HEAD ping: %d", resp.StatusCode)
	}
	resp, body := g.get("/npm/-/whoami", "Authorization", "Bearer a-token")
	var who struct{ Error string }
	if resp.StatusCode != http.StatusUnauthorized || json.Unmarshal([]byte(body), &who) != nil || who.Error != "this mirror is anonymous" {
		t.Errorf("whoami: %d %s", resp.StatusCode, body)
	}
	if a := g.recordedOnce("/npm/-/whoami"); a.out.Status != http.StatusUnauthorized || a.out.Result != "" {
		t.Errorf("whoami recorded %+v", a.out)
	}
	if n := g.ups["npmjs"].count(""); n != 0 {
		t.Errorf("the upstream was asked %d times", n)
	}
}

// TestARequestWithoutAHostIsRefused is review 1 M4: an HTTP/1.0 client may
// send no Host, and a document then has no base for its tarball URLs. It
// gets a 400 that says so, before any upstream is asked, rather than URLs
// that start with "http:///".
func TestARequestWithoutAHostIsRefused(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "npmjs"})
	g.ups["npmjs"].publish("lodash", published{version: "4.17.21"})
	for _, path := range []string{"/npm/lodash", "/npm/lodash/4.17.21", "/npm/-/package/lodash/dist-tags"} {
		conn, err := net.Dial("tcp", strings.TrimPrefix(g.front.URL, "http://"))
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(conn, "GET %s HTTP/1.0\r\n\r\n", path)
		resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		conn.Close()
		if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "npm: the request names no host") {
			t.Errorf("%s without a Host: %d %s", path, resp.StatusCode, body)
		}
	}
	if n := g.ups["npmjs"].count(""); n != 0 {
		t.Errorf("the upstream was asked %d times", n)
	}
}
