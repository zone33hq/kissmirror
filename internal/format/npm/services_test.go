package npm

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"net/http"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/cache"
)

const (
	bulkPath  = "/-/npm/v1/security/advisories/bulk"
	bulkBody  = `{"lodash":["4.17.20"]}`
	bulkReply = `{"lodash":[{"id":1,"severity":"high"}]}`
)

func auditUpstream(u *fakeRegistry, path string) {
	u.handle(path, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Upstream-Only", "not relayed")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(bulkReply))
	})
}

// TestTheAuditIsForwardedWithItsBody is npm spec §4.5: to the first
// upstream with services, as received, with the answer relayed, nothing
// stored, counted as a pass-through.
func TestTheAuditIsForwardedWithItsBody(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "internal", names: []string{"@myco/*"}}, upstreamSpec{name: "npmjs", services: true})
	for _, p := range []string{bulkPath, "/-/npm/v1/security/audits/quick", "/-/npm/v1/security/audits"} {
		auditUpstream(g.ups["npmjs"], p)
		resp, body := g.do(http.MethodPost, "/npm"+p, bulkBody, "Content-Type", "application/json")
		if resp.StatusCode != http.StatusOK || body != bulkReply || resp.Header.Get("Content-Type") != "application/json" {
			t.Errorf("%s: %d %q %s", p, resp.StatusCode, resp.Header.Get("Content-Type"), body)
		}
		if resp.Header.Get("X-Upstream-Only") != "" {
			t.Errorf("%s: an upstream header was relayed", p)
		}
		reqs := g.ups["npmjs"].requests(p)
		if len(reqs) != 1 || reqs[0].method != http.MethodPost || reqs[0].body != bulkBody || reqs[0].contentType != "application/json" {
			t.Errorf("%s: the upstream saw %+v", p, reqs)
		}
		if a := g.recordedOnce("/npm" + p); a.out.Result != cache.Passthrough || a.out.Upstream != "npmjs" {
			t.Errorf("%s: recorded %+v", p, a.out)
		}
	}
	if n := len(g.ups["internal"].requests("")); n != 0 {
		t.Errorf("the upstream without services was asked %d times", n)
	}
	if keys := g.heldKeys(); len(keys) != 0 {
		t.Errorf("an audit was stored: %v", keys)
	}
}

// TestAGzippedAuditReachesTheUpstreamDecoded: npm sends the bulk advisory
// request gzipped, with Content-Encoding: gzip. The relay passes only the
// request's Content-Type on, so the body is decoded here, within the same
// 8 MiB, rather than sent as bytes the upstream cannot read.
func TestAGzippedAuditReachesTheUpstreamDecoded(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "npmjs", services: true})
	auditUpstream(g.ups["npmjs"], bulkPath)
	var zb bytes.Buffer
	zw := gzip.NewWriter(&zb)
	zw.Write([]byte(bulkBody))
	zw.Close()
	resp, body := g.do(http.MethodPost, "/npm"+bulkPath, zb.String(), "Content-Type", "application/json", "Content-Encoding", "gzip")
	if resp.StatusCode != http.StatusOK || body != bulkReply {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	if reqs := g.ups["npmjs"].requests(bulkPath); len(reqs) != 1 || reqs[0].body != bulkBody || reqs[0].contentEncoding != "" {
		t.Errorf("the upstream saw %+v", reqs)
	}
	// A body that says gzip and is not is the client's error.
	resp, _ = g.do(http.MethodPost, "/npm"+bulkPath, "plain", "Content-Encoding", "gzip")
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("a broken gzip body: %d", resp.StatusCode)
	}
	resp, _ = g.do(http.MethodPost, "/npm"+bulkPath, "x", "Content-Encoding", "br")
	if resp.StatusCode != http.StatusUnsupportedMediaType {
		t.Errorf("an encoding the mirror cannot read: %d", resp.StatusCode)
	}
}

func TestAnAuditOverTheCapIsRefused(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "npmjs", services: true})
	auditUpstream(g.ups["npmjs"], bulkPath)
	big := strings.Repeat("x", maxServiceBody+1)
	resp, _ := g.do(http.MethodPost, "/npm"+bulkPath, big, "Content-Type", "application/json")
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Errorf("a body over 8 MiB: %d", resp.StatusCode)
	}
	// So is a small gzip body that decodes to more than the cap.
	var zb bytes.Buffer
	zw := gzip.NewWriter(&zb)
	zw.Write([]byte(big))
	zw.Close()
	resp, _ = g.do(http.MethodPost, "/npm"+bulkPath, zb.String(), "Content-Encoding", "gzip")
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Errorf("a gzip body over 8 MiB decoded: %d", resp.StatusCode)
	}
	if n := len(g.ups["npmjs"].requests("")); n != 0 {
		t.Errorf("the upstream was asked %d times", n)
	}
}

// TestWithoutAServicesUpstreamTheServicesAreNotFound: npm install ignores
// the 404, npm audit reports the endpoint as unavailable (npm spec §4.5).
func TestWithoutAServicesUpstreamTheServicesAreNotFound(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "nexus"})
	resp, _ := g.do(http.MethodPost, "/npm"+bulkPath, bulkBody)
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("audit: %d", resp.StatusCode)
	}
	resp, _ = g.get("/npm/-/v1/search?text=lodash")
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("search: %d", resp.StatusCode)
	}
	if n := len(g.ups["nexus"].requests("")); n != 0 {
		t.Errorf("the upstream was asked %d times", n)
	}
}

func TestTheSearchIsForwardedWithItsQuery(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "npmjs", services: true})
	g.ups["npmjs"].handle("/-/v1/search", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"objects":[],"total":0}`))
	})
	resp, body := g.get("/npm/-/v1/search?text=lodash&size=20", "Accept", "application/json")
	if resp.StatusCode != http.StatusOK || body != `{"objects":[],"total":0}` || resp.Header.Get(cache.CacheHeader) != "passthrough" {
		t.Errorf("%d %s %s", resp.StatusCode, resp.Header.Get(cache.CacheHeader), body)
	}
	if reqs := g.ups["npmjs"].requests("/-/v1/search"); len(reqs) != 1 || reqs[0].query != "text=lodash&size=20" {
		t.Errorf("the upstream saw %+v", reqs)
	}
	g.get("/npm/-/v1/search?text=lodash&size=20")
	if n := g.ups["npmjs"].count("/-/v1/search"); n != 2 {
		t.Errorf("a search was answered from a cache: %d upstream requests", n)
	}
}

// TestTheClientsAuthorizationNeverReachesAnUpstream is npm spec §4.6: a
// client configured with a token for the mirror sends it; the mirror reads
// anonymously, and an upstream gets its own credentials only.
func TestTheClientsAuthorizationNeverReachesAnUpstream(t *testing.T) {
	g := newRig(t,
		upstreamSpec{name: "internal", names: []string{"@myco/*"}, auth: tokenAuth(t, "upstream-token")},
		upstreamSpec{name: "npmjs", services: true})
	g.ups["internal"].publish("@myco/lib", published{version: "1.0.0"})
	g.ups["npmjs"].publish("lodash", published{version: "4.17.21"})
	auditUpstream(g.ups["npmjs"], bulkPath)
	g.ups["npmjs"].handle("/-/v1/search", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("{}")) })

	client := []string{"Authorization", "Bearer client-secret"}
	g.get("/npm/lodash", append(client, abbrevHeader...)...)
	g.get("/npm/lodash/-/lodash-4.17.21.tgz", client...)
	g.get("/npm/@myco%2flib", client...)
	g.get("/npm/@myco/lib/-/lib-1.0.0.tgz", client...)
	g.get("/npm/-/v1/search?text=x", client...)
	g.do(http.MethodPost, "/npm"+bulkPath, bulkBody, client...)
	g.settle()

	for name, u := range g.ups {
		reqs := u.requests("")
		if len(reqs) == 0 {
			t.Errorf("%s was never asked: the test proves nothing", name)
		}
		for _, s := range reqs {
			if strings.Contains(s.auth, "client-secret") {
				t.Errorf("%s received the client's Authorization on %s %s", name, s.method, s.path)
			}
			if name == "internal" && s.auth != "Bearer upstream-token" {
				t.Errorf("internal was asked %s without its own token (%q)", s.path, s.auth)
			}
			if name == "npmjs" && s.auth != "" {
				t.Errorf("npmjs was sent %q on %s", s.auth, s.path)
			}
		}
	}
}

// sameJSON reports whether two JSON texts say the same thing.
func sameJSON(t *testing.T, a, b string) bool {
	t.Helper()
	var x, y any
	if err := json.Unmarshal([]byte(a), &x); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, a)
	}
	if err := json.Unmarshal([]byte(b), &y); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, b)
	}
	return reflect.DeepEqual(x, y)
}

func gzipped(s string) string {
	var zb bytes.Buffer
	zw := gzip.NewWriter(&zb)
	zw.Write([]byte(s))
	zw.Close()
	return zb.String()
}

// TestTheBulkAuditLeavesThePinnedNamesInside is review 1 I1: npm sends the
// whole lockfile's package list to the bulk advisory endpoint on every
// install, and a name pinned to another upstream must not reach the
// services upstream that way. The pinned names are taken out; the rest goes
// as it came.
func TestTheBulkAuditLeavesThePinnedNamesInside(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "internal", names: []string{"@myco/*"}}, upstreamSpec{name: "npmjs", services: true})
	auditUpstream(g.ups["npmjs"], bulkPath)
	body := `{"@myco/secret-service":["3.1.0"],"lodash":["4.17.20","4.17.21"],"@types/node":["20.1.0"],"@myco/ui":["1.0.0"]}`
	want := `{"lodash":["4.17.20","4.17.21"],"@types/node":["20.1.0"]}`
	for i, c := range []struct {
		body string
		head []string
	}{
		{body, []string{"Content-Type", "application/json"}},
		{gzipped(body), []string{"Content-Type", "application/json", "Content-Encoding", "gzip"}},
	} {
		resp, got := g.do(http.MethodPost, "/npm"+bulkPath, c.body, c.head...)
		if resp.StatusCode != http.StatusOK || got != bulkReply {
			t.Fatalf("case %d: %d %s", i, resp.StatusCode, got)
		}
		reqs := g.ups["npmjs"].requests(bulkPath)
		sent := reqs[len(reqs)-1].body
		if strings.Contains(sent, "@myco") || !sameJSON(t, sent, want) {
			t.Errorf("case %d: the services upstream received %s", i, sent)
		}
		// What is left is the client's text, value for value.
		if !strings.Contains(sent, `"lodash":["4.17.20","4.17.21"]`) {
			t.Errorf("case %d: a value was rewritten: %s", i, sent)
		}
	}
	// A list of pinned names only is still an audit: an empty one.
	g.do(http.MethodPost, "/npm"+bulkPath, `{"@myco/a":["1.0.0"]}`)
	reqs := g.ups["npmjs"].requests(bulkPath)
	if sent := reqs[len(reqs)-1].body; !sameJSON(t, sent, `{}`) {
		t.Errorf("only pinned names: the upstream received %s", sent)
	}
	// Without a pinned name, the body goes as it came, byte for byte.
	spaced := "{ \"lodash\" : [\"4.17.20\"] }"
	g.do(http.MethodPost, "/npm"+bulkPath, spaced)
	reqs = g.ups["npmjs"].requests(bulkPath)
	if sent := reqs[len(reqs)-1].body; sent != spaced {
		t.Errorf("a body with nothing to take out became %q", sent)
	}
	// And what is not JSON is not a package list: it goes untouched, for the
	// upstream to refuse.
	g.do(http.MethodPost, "/npm"+bulkPath, `{"@myco/a":`)
	reqs = g.ups["npmjs"].requests(bulkPath)
	if sent := reqs[len(reqs)-1].body; sent != `{"@myco/a":` {
		t.Errorf("a body that is not JSON became %q", sent)
	}
	if n := len(g.ups["internal"].requests("")); n != 0 {
		t.Errorf("the pinned upstream was asked %d times", n)
	}
}

// legacyAudit is the body of npm 6's and Yarn 1's audit: the lockfile's
// tree, with the pinned scope at the top, deeper down, and as a dependency
// of a pinned package.
const legacyAudit = `{
  "name": "app", "version": "1.0.0",
  "install": ["@myco/ui", "lodash"], "remove": [],
  "metadata": {"npm_version": "6.14.18", "node_version": "v14.21.3", "platform": "linux"},
  "requires": {"@myco/ui": "^1.0.0", "express": "^4.21.2", "lodash": "4.17.20"},
  "dependencies": {
    "@myco/ui": {"version": "1.0.0", "integrity": "sha512-a", "requires": {"@myco/tokens": "^2.0.0", "react": "^18.0.0"},
      "dependencies": {"@myco/tokens": {"version": "2.1.0"}}},
    "express": {"version": "4.21.2", "requires": {"accepts": "~1.3.8", "@myco/logger": "^1.0.0"},
      "dependencies": {"@myco/logger": {"version": "1.2.0", "dev": true}, "accepts": {"version": "1.3.8", "requires": {"mime-types": "~2.1.34"}}}},
    "lodash": {"version": "4.17.20", "integrity": "sha512-b"},
    "react": {"version": "18.3.1"}
  }
}`

const legacyStripped = `{
  "name": "app", "version": "1.0.0",
  "install": ["lodash"], "remove": [],
  "metadata": {"npm_version": "6.14.18", "node_version": "v14.21.3", "platform": "linux"},
  "requires": {"express": "^4.21.2", "lodash": "4.17.20"},
  "dependencies": {
    "express": {"version": "4.21.2", "requires": {"accepts": "~1.3.8"},
      "dependencies": {"accepts": {"version": "1.3.8", "requires": {"mime-types": "~2.1.34"}}}},
    "lodash": {"version": "4.17.20", "integrity": "sha512-b"},
    "react": {"version": "18.3.1"}
  }
}`

// TestTheLegacyAuditLeavesThePinnedNamesInside is review 1 I1 for npm 6 and
// Yarn 1: the pinned names come out of requires and dependencies at every
// level, and out of the list of what the command installs.
func TestTheLegacyAuditLeavesThePinnedNamesInside(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "internal", names: []string{"@myco/*"}}, upstreamSpec{name: "npmjs", services: true})
	for _, p := range []string{"/-/npm/v1/security/audits", "/-/npm/v1/security/audits/quick"} {
		auditUpstream(g.ups["npmjs"], p)
		for i, c := range []struct {
			body string
			head []string
		}{
			{legacyAudit, []string{"Content-Type", "application/json"}},
			{gzipped(legacyAudit), []string{"Content-Type", "application/json", "Content-Encoding", "gzip"}},
		} {
			resp, got := g.do(http.MethodPost, "/npm"+p, c.body, c.head...)
			if resp.StatusCode != http.StatusOK || got != bulkReply {
				t.Fatalf("%s case %d: %d %s", p, i, resp.StatusCode, got)
			}
			reqs := g.ups["npmjs"].requests(p)
			sent := reqs[len(reqs)-1].body
			if strings.Contains(sent, "@myco") || !sameJSON(t, sent, legacyStripped) {
				t.Errorf("%s case %d: the services upstream received\n%s", p, i, sent)
			}
		}
		g.do(http.MethodPost, "/npm"+p, "not json at all")
		reqs := g.ups["npmjs"].requests(p)
		if sent := reqs[len(reqs)-1].body; sent != "not json at all" {
			t.Errorf("%s: a body that is not JSON became %q", p, sent)
		}
	}
}

// legacyPath is the legacy audit endpoint of npm 6 and Yarn 1.
const legacyPath = "/-/npm/v1/security/audits"

// nested is body wrapped in {"dependencies":{"a": ... }} n times: a legacy
// audit body whose tree goes 2n objects deeper than body's.
func nested(n int, body string) string {
	return strings.Repeat(`{"dependencies":{"a":`, n) + body + strings.Repeat(`}}`, n)
}

// TestADeepLegacyAuditIsRefusedAtOnce is re-review 1 N1: the stripper
// used to rescan and recopy every dependency's subtree once per level, so
// that 7.5 KB of gzip from an anonymous client, nesting dependencies 9980
// levels around a 7 MiB string, held a core for 25 s and churned 70 GB. No
// lockfile nests anywhere near 64 levels: such a body is refused, before
// anything is copied, and the upstream never hears of it.
func TestADeepLegacyAuditIsRefusedAtOnce(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "internal", names: []string{"@myco/*"}}, upstreamSpec{name: "npmjs", services: true})
	auditUpstream(g.ups["npmjs"], legacyPath)
	plain := nested(4990, `{"version":"`+strings.Repeat("x", 7<<20)+`"}`)
	if len(plain) > maxServiceBody || !json.Valid([]byte(plain)) {
		t.Fatalf("the body is not what the test means: %d bytes", len(plain))
	}
	z := gzipped(plain)
	start := time.Now()
	resp, body := g.do(http.MethodPost, "/npm"+legacyPath, z, "Content-Type", "application/json", "Content-Encoding", "gzip")
	took := time.Since(start)
	t.Logf("plain %d bytes, gzipped %d bytes: %d in %v", len(plain), len(z), resp.StatusCode, took)
	if resp.StatusCode != http.StatusBadRequest || body != `{"error":"npm: the audit body nests too deep"}` || resp.Header.Get("Content-Type") != "application/json" {
		t.Errorf("%d %q %s", resp.StatusCode, resp.Header.Get("Content-Type"), body)
	}
	if took > 5*time.Second {
		t.Errorf("the refusal took %v", took)
	}
	if n := len(g.ups["npmjs"].requests("")); n != 0 {
		t.Errorf("the services upstream was asked %d times", n)
	}
	// And the stripper itself, behind the cap, reads such a body in one
	// pass: in time linear in its size, whatever its depth.
	h := &repoHandler{f: g.fmt, repo: g.repo}
	pinned := strings.Replace(plain, `"a"`, `"@myco/a"`, 1)
	start = time.Now()
	out := h.withoutPinned(g.upstream("npmjs"), legacyPath[1:], []byte(pinned))
	took = time.Since(start)
	t.Logf("stripped directly in %v", took)
	if string(out) != `{"dependencies":{}}` {
		t.Errorf("stripped directly: %.80s", out)
	}
	if took > 5*time.Second {
		t.Errorf("stripping directly took %v", took)
	}
}

// TestTheAuditDepthCapIs64 draws the line of re-review 1 N1 where it is:
// 64 levels of objects and arrays go, 65 do not; the bulk body, flat by
// its nature, is never refused for a value nested deep inside it.
func TestTheAuditDepthCapIs64(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "internal", names: []string{"@myco/*"}}, upstreamSpec{name: "npmjs", services: true})
	auditUpstream(g.ups["npmjs"], legacyPath)
	auditUpstream(g.ups["npmjs"], legacyPath+"/quick")
	auditUpstream(g.ups["npmjs"], bulkPath)
	deep := func(n int) string { return strings.Repeat(`{"x":`, n-1) + `{}` + strings.Repeat(`}`, n-1) }
	arrays := func(n int) string { return `{"x":` + strings.Repeat(`[`, n-1) + strings.Repeat(`]`, n-1) + `}` }
	for _, c := range []struct {
		path, body string
		want       int
	}{
		{legacyPath, deep(64), http.StatusOK},
		{legacyPath, deep(65), http.StatusBadRequest},
		{legacyPath, arrays(64), http.StatusOK},
		{legacyPath, arrays(65), http.StatusBadRequest},
		{legacyPath + "/quick", deep(65), http.StatusBadRequest},
		// Not JSON: it goes as it came, whatever it looks like.
		{legacyPath, strings.Repeat("{", 100), http.StatusOK},
		{bulkPath, `{"@myco/a":["1"],"lodash":` + strings.Repeat(`[`, 5000) + strings.Repeat(`]`, 5000) + `}`, http.StatusOK},
	} {
		resp, body := g.do(http.MethodPost, "/npm"+c.path, c.body, "Content-Type", "application/json")
		if resp.StatusCode != c.want {
			t.Errorf("%s %.40s...: %d %s", c.path, c.body, resp.StatusCode, body)
		}
	}
	reqs := g.ups["npmjs"].requests(bulkPath)
	if len(reqs) != 1 || reqs[0].body != `{"lodash":`+strings.Repeat(`[`, 5000)+strings.Repeat(`]`, 5000)+`}` {
		t.Errorf("the bulk body with a nested value reached the upstream as %.80q", reqs)
	}
}

// TestALegacyAuditIsStrippedInOnePass is re-review 1 N1 at a depth a body
// may have: 30 levels of dependencies, 61 objects, each level with a
// pinned name to take out of its requires and of its dependencies, around
// a 1 MiB string. The stripper reads the body once and writes it once:
// what it allocates is a few times the body, where copying every subtree
// at every level cost about sixty.
func TestALegacyAuditIsStrippedInOnePass(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "internal", names: []string{"@myco/*"}}, upstreamSpec{name: "npmjs", services: true})
	auditUpstream(g.ups["npmjs"], legacyPath)
	const levels = 30
	blob := `{"version":"1.0.0","blob":"` + strings.Repeat("x", 1<<20) + `"}`
	in, want := blob, blob
	for range levels {
		in = `{"version":"1.0.0","requires":{"@myco/p":"1","lodash":"2"},"dependencies":{"@myco/p":{"version":"1"},"a":` + in + `}}`
		want = `{"version":"1.0.0","requires":{"lodash":"2"},"dependencies":{"a":` + want + `}}`
	}
	body := []byte(in)
	h := &repoHandler{f: g.fmt, repo: g.repo}
	up := g.upstream("npmjs")
	h.withoutPinned(up, "-/npm/v1/security/audits", body) // warm the name cache

	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	out := h.withoutPinned(up, "-/npm/v1/security/audits", body)
	runtime.ReadMemStats(&after)
	allocated := after.TotalAlloc - before.TotalAlloc
	t.Logf("body %d bytes: %d bytes allocated", len(body), allocated)
	if string(out) != want {
		t.Errorf("the stripped body is not what was expected: %d bytes, want %d", len(out), len(want))
	}
	if bound := 3 * uint64(len(body)); allocated > bound {
		t.Errorf("stripping a %d-byte body allocated %d bytes, over %d", len(body), allocated, bound)
	}
	// Through the handler, the same body is under the cap and goes stripped.
	resp, got := g.do(http.MethodPost, "/npm"+legacyPath, gzipped(in), "Content-Type", "application/json", "Content-Encoding", "gzip")
	if resp.StatusCode != http.StatusOK || got != bulkReply {
		t.Fatalf("%d %s", resp.StatusCode, got)
	}
	if reqs := g.ups["npmjs"].requests(legacyPath); len(reqs) != 1 || reqs[0].body != want {
		t.Errorf("the services upstream did not receive the stripped body")
	}
}
