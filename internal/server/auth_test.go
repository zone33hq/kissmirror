package server

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/audit"
	"github.com/zone33hq/kissmirror/internal/auth"
	"github.com/zone33hq/kissmirror/internal/authz"
	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/guides"
	"github.com/zone33hq/kissmirror/internal/limiter"
)

// root is the admin socket's caller, which these tests use to set identities
// up the way `kissmirror user|sa|group|token` would.
var rootCaller = authz.Caller{Principal: auth.Root, Via: audit.ViaCLI}

// setUpAuth gives the rig an authz service over a real store and audit log,
// the built-in groups created, and a limiter whose waits are recorded.
func (g *rig) setUpAuth(t *testing.T) {
	t.Helper()
	g.authDir = t.TempDir()
	g.cfg.Auth = config.AuthSettings{TokenDefaultDays: 90, TokenMaxDays: 365, PasswordMinLength: 12, AuditKeepDays: 400}
	st, err := auth.OpenFileStore(filepath.Join(g.authDir, "auth"), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	if g.audit, err = audit.Open(filepath.Join(g.authDir, "audit"), audit.Options{}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { g.audit.Close() })
	g.az = authz.New(authz.Options{Store: st, Audit: g.audit, Config: g.cfg, PasswordIterations: 1})
	if err := g.az.Bootstrap(ctx); err != nil {
		t.Fatal(err)
	}
	g.lim = limiter.New(time.Now, 10*time.Second)
	g.lim.SetSleep(func(_ context.Context, d time.Duration) error {
		g.mu.Lock()
		g.holds = append(g.holds, d)
		g.mu.Unlock()
		return nil
	})
}

// must fails the test on an error of the set-up.
func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// closeAnonymous takes the anonymous group's `*: read` away: the instance of
// acceptance criterion 2.
func (g *rig) closeAnonymous() {
	g.t.Helper()
	must(g.t, g.az.RevokeGrant(ctx, rootCaller, auth.AnonymousGroup, auth.AllRepos))
}

// grant gives a new group levels on repos, and returns a token of a new
// service account in it.
func (g *rig) tokenWith(name string, readOnly bool, grants map[string]auth.Level, admin bool) string {
	g.t.Helper()
	must(g.t, g.az.CreateGroup(ctx, rootCaller, name+"-group", ""))
	for repo, lvl := range grants {
		must(g.t, g.az.Grant(ctx, rootCaller, name+"-group", repo, lvl))
	}
	if admin {
		must(g.t, g.az.SetGroupAdmin(ctx, rootCaller, name+"-group", true))
	}
	must(g.t, g.az.CreateServiceAccount(ctx, rootCaller, name, "", "", []string{name + "-group"}))
	secret, _, err := g.az.CreateToken(ctx, rootCaller, name, authz.TokenSpec{Name: "test", ReadOnly: readOnly})
	must(g.t, err)
	return secret
}

func basic(secret string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte("token:"+secret))
}

// auditActions is every audit record's action and result, oldest first.
func (g *rig) auditRecords() []audit.Record {
	g.t.Helper()
	recs, _, err := g.audit.Read(ctx, audit.Query{})
	must(g.t, err)
	slices.Reverse(recs)
	return recs
}

func (g *rig) hasAudit(action, result string) bool {
	return slices.ContainsFunc(g.auditRecords(), func(r audit.Record) bool { return r.Action == action && r.Result == result })
}

// An upgraded instance changes nothing for its clients (acceptance criterion
// 1): anonymous reads every repo, and the request log names the actor.
func TestAuthAnonymousReadsAnOpenInstance(t *testing.T) {
	g := newRig(t, func(o *rigOptions) { o.Auth = true })
	g.serveFile("/a.txt", "hello")
	if resp, body := g.get("/tools/a.txt"); resp.StatusCode != http.StatusOK || body != "hello" {
		t.Fatalf("status %d, body %q", resp.StatusCode, body)
	}
	eventually(t, "the request line", func() bool { _, ok := g.logs.find("request"); return ok })
	line, _ := g.logs.find("request")
	if line["actor"] != "anonymous" || line["token"] != nil {
		t.Errorf("request line: %v", line)
	}
}

// With anonymous closed (§6.2): no credentials is a 401 with the Basic
// challenge, a valid token with the level is served, a token without it is
// a 403 naming the repo and the level, and an invalid one is a 401 audited
// as auth.failed.
func TestAuthDecisionOnARepo(t *testing.T) {
	g := newRig(t, func(o *rigOptions) { o.Auth = true })
	g.serveFile("/a.txt", "hello")
	g.closeAnonymous()
	reader := g.tokenWith("ci", false, map[string]auth.Level{"tools": auth.Read}, false)
	other := g.tokenWith("other", false, map[string]auth.Level{"stubs": auth.Read}, false)

	resp, body := g.get("/tools/a.txt")
	if resp.StatusCode != http.StatusUnauthorized || resp.Header.Get("WWW-Authenticate") != `Basic realm="KissMirror"` ||
		strings.TrimSpace(body) != "authentication required" {
		t.Fatalf("anonymous: status %d, challenge %q, body %q", resp.StatusCode, resp.Header.Get("WWW-Authenticate"), body)
	}

	for _, h := range []string{basic(reader), "Bearer " + reader, "bearer " + reader} {
		if resp, body := g.get("/tools/a.txt", "Authorization", h); resp.StatusCode != http.StatusOK || body != "hello" {
			t.Fatalf("%.10s…: status %d, body %q", h, resp.StatusCode, body)
		}
	}
	eventually(t, "the token's request line", func() bool {
		line, _ := g.logs.find("request")
		return line["actor"] == "ci"
	})
	line, _ := g.logs.find("request")
	if line["token"] != auth.TokenID(reader) || line["repo"] != "tools" {
		t.Errorf("request line: %v", line)
	}

	resp, body = g.get("/tools/a.txt", "Authorization", basic(other))
	if resp.StatusCode != http.StatusForbidden || strings.TrimSpace(body) != "other may not read repo tools" {
		t.Fatalf("no level: status %d, body %q", resp.StatusCode, body)
	}
	if resp.Header.Get("WWW-Authenticate") != "" {
		t.Errorf("a 403 carries a challenge: %q", resp.Header.Get("WWW-Authenticate"))
	}

	unknown := "km_ci_" + strings.Repeat("A", 43)
	for _, h := range []string{
		basic(unknown),
		"Bearer " + unknown,
		"Basic " + base64.StdEncoding.EncodeToString([]byte("alice:a-password-of-a-user")),
		"Basic !!!",
		"Digest whatever",
	} {
		resp, _ := g.get("/tools/a.txt", "Authorization", h)
		if resp.StatusCode != http.StatusUnauthorized || resp.Header.Get("WWW-Authenticate") == "" {
			t.Errorf("%q: status %d, challenge %q", h, resp.StatusCode, resp.Header.Get("WWW-Authenticate"))
		}
	}
	g.audit.Close() // flushes the aggregated minute
	if !g.hasAudit(audit.ActionAuthRefused, audit.ResultRefused) || !g.hasAudit(audit.ActionAuthFailed, audit.ResultFailed) {
		t.Errorf("audit: %+v", g.auditRecords())
	}
}

// A request refused for want of a right never reaches the format, so the
// front door logs it itself, with the actor.
func TestAuthRefusalIsLogged(t *testing.T) {
	g := newRig(t, func(o *rigOptions) { o.Auth = true })
	g.closeAnonymous()
	g.get("/tools/a.txt")
	eventually(t, "the refusal's request line", func() bool { _, ok := g.logs.find("request"); return ok })
	line, _ := g.logs.find("request")
	if line["status"] != int64(http.StatusUnauthorized) || line["actor"] != "anonymous" {
		t.Errorf("request line: %v", line)
	}
}

// A read-only token of an admin still reads (acceptance criterion 4 is about
// purge, which is the admin API's); a revoked or expired one is a 401.
func TestAuthRevokedTokenFailsAtOnce(t *testing.T) {
	g := newRig(t, func(o *rigOptions) { o.Auth = true })
	g.serveFile("/a.txt", "hello")
	g.closeAnonymous()
	secret := g.tokenWith("ci", true, map[string]auth.Level{auth.AllRepos: auth.Read}, true)
	if resp, _ := g.get("/tools/a.txt", "Authorization", basic(secret)); resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d", resp.StatusCode)
	}
	must(t, g.az.RevokeToken(ctx, rootCaller, auth.TokenID(secret)))
	if resp, _ := g.get("/tools/a.txt", "Authorization", basic(secret)); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("revoked: status %d", resp.StatusCode)
	}
}

// Credentials never travel on (§6.4): the format sees neither the
// Authorization header nor a cookie, so no fill can forward them.
func TestAuthCredentialsNeverReachTheUpstream(t *testing.T) {
	g := newRig(t, func(o *rigOptions) { o.Auth = true })
	g.serveFile("/a.txt", "hello")
	secret := g.tokenWith("ci", false, map[string]auth.Level{"tools": auth.Read}, false)
	var seen http.Header
	g.setStub(func(w http.ResponseWriter, r *http.Request) { seen = r.Header.Clone() })

	g.get("/tools/a.txt", "Authorization", basic(secret), "Cookie", "kissmirror_admin=x")
	g.get("/stubs/x", "Authorization", "Bearer "+secret, "Cookie", "kissmirror_admin=x", "Proxy-Authorization", "Basic eDp5")
	for _, h := range append(g.upHeaders, seen) {
		for _, name := range []string{"Authorization", "Cookie", "Proxy-Authorization"} {
			if v := h.Get(name); v != "" {
				t.Errorf("%s reached the format or the upstream: %q", name, v)
			}
		}
		for name, vs := range h {
			for _, v := range vs {
				if strings.Contains(v, secret) || strings.Contains(v, strings.TrimPrefix(basic(secret), "Basic ")) {
					t.Errorf("the token reached the upstream in %s", name)
				}
			}
		}
	}
	if len(g.upHeaders) == 0 || seen == nil {
		t.Fatal("nothing reached the upstream or the format")
	}
}

// After five failed credentials from one address, every further failure
// waits (§6.2); a valid token is never slowed.
func TestAuthFailuresAreLimited(t *testing.T) {
	g := newRig(t, func(o *rigOptions) { o.Auth = true })
	g.serveFile("/a.txt", "hello")
	secret := g.tokenWith("ci", false, map[string]auth.Level{"tools": auth.Read}, false)
	bad := "Bearer km_ci_" + strings.Repeat("B", 43)
	for range 7 {
		g.get("/tools/a.txt", "Authorization", bad)
	}
	g.get("/tools/a.txt", "Authorization", basic(secret))
	g.mu.Lock()
	holds := len(g.holds)
	g.mu.Unlock()
	if holds != 2 {
		t.Errorf("%d failures waited, want the 6th and the 7th", holds)
	}
}

// An attempt the limiter refuses outright, with too many already waiting
// from its address, is answered 429 and counted, never audited (fix wave
// I3): a client hammering with bad tokens costs the audit file nothing more
// once it is queued out.
func TestAuthLimitedAttemptsAreCountedNotAudited(t *testing.T) {
	g := newRig(t, func(o *rigOptions) { o.Auth = true })
	g.serveFile("/a.txt", "hello")
	bad := "Bearer km_ci_" + strings.Repeat("B", 43)
	// Five free failures, five that wait one slot more each, then two
	// refused: the recorded sleeps take no time, so the queue never drains.
	statuses := map[int]int{}
	for range 12 {
		resp, _ := g.get("/tools/a.txt", "Authorization", bad)
		statuses[resp.StatusCode]++
	}
	if statuses[http.StatusUnauthorized] != 10 || statuses[http.StatusTooManyRequests] != 2 {
		t.Fatalf("statuses %v", statuses)
	}
	eventually(t, "the request lines", func() bool { return g.requestLines() == 12 })
	_, body := g.get("/_metrics")
	for _, want := range []string{`kissmirror_auth_requests_total{result="invalid"} 10`, `kissmirror_auth_requests_total{result="limited"} 2`} {
		if !strings.Contains(body, want) {
			t.Errorf("the metrics lack %s", want)
		}
	}
	must(t, g.audit.Close())
	n := 0
	for _, r := range g.auditRecords() {
		if r.Action == audit.ActionAuthFailed {
			n += r.Count
		}
	}
	if n != 10 {
		t.Errorf("%d failures audited, want the ten the limiter let through", n)
	}
}

// The /v2/ probe (§6.3): a valid token is 200, an invalid one 401, and with
// no credentials 200 only while anonymous can read an oci repo of the
// listener.
func TestAuthV2Probe(t *testing.T) {
	g := newRig(t, func(o *rigOptions) {
		o.Auth = true
		o.Configure = func(c *config.Config) {
			c.Repos = append(c.Repos, &config.Repo{Name: "docker", Format: config.FormatOCI},
				&config.Repo{Name: "quay", Format: config.FormatOCI})
			c.OCI.DefaultRepo = "docker"
		}
	})
	secret := g.tokenWith("ci", false, map[string]auth.Level{"tools": auth.Read}, false)
	if resp, _ := g.get("/v2/"); resp.StatusCode != http.StatusOK {
		t.Errorf("open instance: probe %d", resp.StatusCode)
	}
	g.closeAnonymous()
	must(t, g.az.Grant(ctx, rootCaller, auth.AnonymousGroup, "quay", auth.Read))
	if resp, _ := g.get("/v2/"); resp.StatusCode != http.StatusOK {
		t.Errorf("anonymous reads quay: probe %d", resp.StatusCode)
	}
	must(t, g.az.RevokeGrant(ctx, rootCaller, auth.AnonymousGroup, "quay"))
	must(t, g.az.Grant(ctx, rootCaller, auth.AnonymousGroup, "tools", auth.Read))
	resp, body := g.get("/v2/")
	if resp.StatusCode != http.StatusUnauthorized || resp.Header.Get("WWW-Authenticate") != `Basic realm="KissMirror"` {
		t.Fatalf("closed: probe %d, challenge %q", resp.StatusCode, resp.Header.Get("WWW-Authenticate"))
	}
	assertOCIError(t, resp, body, "UNAUTHORIZED")
	if resp, _ := g.get("/v2", "Authorization", basic(secret)); resp.StatusCode != http.StatusOK {
		t.Errorf("token: probe %d", resp.StatusCode)
	}
	if resp, _ := g.get("/v2/", "Authorization", "Bearer km_ci_"+strings.Repeat("C", 43)); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("invalid token: probe %d", resp.StatusCode)
	}

	// Past the probe, the repo decides, with the registry's error bodies.
	resp, body = g.get("/v2/quay/library/alpine/manifests/3", "Authorization", basic(secret))
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("rule 1 without the level: %d", resp.StatusCode)
	}
	assertOCIError(t, resp, body, "DENIED")
	resp, body = g.get("/v2/library/alpine/manifests/3")
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("rule 2, anonymous: %d", resp.StatusCode)
	}
	assertOCIError(t, resp, body, "UNAUTHORIZED")
	must(t, g.az.Grant(ctx, rootCaller, "ci-group", "docker", auth.Read))
	if resp, body := g.get("/v2/library/alpine/manifests/3", "Authorization", basic(secret)); resp.StatusCode != http.StatusOK ||
		!strings.Contains(body, "repo=docker") {
		t.Fatalf("rule 2 with the level: %d %q", resp.StatusCode, body)
	}
}

func assertOCIError(t *testing.T, resp *http.Response, body, code string) {
	t.Helper()
	if resp.Header.Get("Docker-Distribution-API-Version") != "registry/2.0" ||
		!strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json") {
		t.Errorf("headers: %v", resp.Header)
	}
	var doc struct {
		Errors []struct{ Code, Message string } `json:"errors"`
	}
	if err := json.Unmarshal([]byte(body), &doc); err != nil || len(doc.Errors) != 1 || doc.Errors[0].Code != code || doc.Errors[0].Message == "" {
		t.Errorf("body %q, want one %s error", body, code)
	}
}

// A repo's own listener asks the same questions of its one repo.
func TestAuthRepoListener(t *testing.T) {
	g := newRig(t, func(o *rigOptions) {
		o.Auth = true
		o.Configure = func(c *config.Config) {
			c.Repos = append(c.Repos, &config.Repo{Name: "nexus", Format: config.FormatOCI, Listen: "127.0.0.1:0"})
		}
	})
	g.closeAnonymous()
	secret := g.tokenWith("ci", false, map[string]auth.Level{"nexus": auth.Read}, false)
	base := "http://" + g.srv.RepoAddr("nexus")
	get := func(path string, header ...string) *http.Response {
		req, _ := http.NewRequest(http.MethodGet, base+path, nil)
		for i := 0; i+1 < len(header); i += 2 {
			req.Header.Set(header[i], header[i+1])
		}
		resp, err := g.client.Do(req)
		must(t, err)
		resp.Body.Close()
		return resp
	}
	if resp := get("/v2/"); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("probe: %d", resp.StatusCode)
	}
	if resp := get("/v2/library/alpine/manifests/3"); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("anonymous: %d", resp.StatusCode)
	}
	if resp := get("/v2/library/alpine/manifests/3", "Authorization", basic(secret)); resp.StatusCode != http.StatusOK {
		t.Errorf("token: %d", resp.StatusCode)
	}
}

// /_metrics (§6.5): open while anonymous reads everything; otherwise a
// token whose owner is an admin or reads `*`. /_health never asks.
func TestAuthInstanceEndpoints(t *testing.T) {
	status := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("{}")) })
	g := newRig(t, func(o *rigOptions) { o.Auth, o.Status, o.Dashboard = true, status, status })
	bad := "Bearer km_x_" + strings.Repeat("D", 43)
	if resp, _ := g.get("/_metrics"); resp.StatusCode != http.StatusOK {
		t.Errorf("open metrics: %d", resp.StatusCode)
	}
	if resp, _ := g.get("/_health", "Authorization", bad); resp.StatusCode != http.StatusOK {
		t.Errorf("health with a bad token: %d", resp.StatusCode)
	}
	g.closeAnonymous()
	all := g.tokenWith("prom", false, map[string]auth.Level{auth.AllRepos: auth.Read}, false)
	admin := g.tokenWith("ops", false, nil, true)
	one := g.tokenWith("ci", false, map[string]auth.Level{"tools": auth.Read}, false)
	for _, c := range []struct {
		header string
		want   int
	}{
		{"", http.StatusUnauthorized},
		{bad, http.StatusUnauthorized},
		{"Bearer " + all, http.StatusOK},
		{"Bearer " + admin, http.StatusOK},
		{"Bearer " + one, http.StatusForbidden},
	} {
		var h []string
		if c.header != "" {
			h = []string{"Authorization", c.header}
		}
		resp, body := g.get("/_metrics", h...)
		if resp.StatusCode != c.want {
			t.Errorf("metrics with %.12q: %d, want %d", c.header, resp.StatusCode, c.want)
		}
		if c.want == http.StatusOK && !strings.Contains(body, "kissmirror_auth_requests_total") {
			t.Errorf("no kissmirror_auth_requests_total in\n%s", body)
		}
	}
	// Invalid credentials on the status document are a 401, not an
	// anonymous read.
	for _, p := range []string{"/_status", "/"} {
		if resp, _ := g.get(p, "Authorization", bad); resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s with a bad token: %d", p, resp.StatusCode)
		}
		if resp, _ := g.get(p, "Authorization", "Bearer "+one); resp.StatusCode != http.StatusOK {
			t.Errorf("%s with a token: %d", p, resp.StatusCode)
		}
	}
}

// With a tunnel repo configured, '*: read' no longer opens /_metrics (tunnel
// spec §18.5): the tunnel series name tunnel repos, which only a grant by
// name reaches, so "reads every repo" also asks read on each of them by name.
// The admin right still opens it.
func TestMetricsWithTunnelRepos(t *testing.T) {
	g := newRig(t, func(o *rigOptions) {
		o.Auth = true
		o.Configure = func(c *config.Config) {
			for _, name := range []string{"payments", "storage"} {
				r := &config.Repo{Name: name, Format: config.FormatTunnel}
				must(t, r.SetTunnel([]string{name + ".example.com"}, nil))
				c.Repos = append(c.Repos, r)
			}
		}
	})
	star := g.tokenWith("prom", false, map[string]auth.Level{auth.AllRepos: auth.Read}, false)
	admin := g.tokenWith("ops", false, nil, true)
	one := g.tokenWith("pay", false, map[string]auth.Level{auth.AllRepos: auth.Read, "payments": auth.Read}, false)
	every := g.tokenWith("tun", false, map[string]auth.Level{auth.AllRepos: auth.Read, "payments": auth.Read, "storage": auth.Read}, false)
	for _, c := range []struct {
		who, secret string
		want        int
	}{
		{"anonymous, whose '*' reaches no tunnel repo", "", http.StatusUnauthorized},
		{"'*: read'", star, http.StatusForbidden},
		{"an admin", admin, http.StatusOK},
		{"'*: read' and one tunnel repo of two", one, http.StatusForbidden},
		{"'*: read' and every tunnel repo by name", every, http.StatusOK},
	} {
		var h []string
		if c.secret != "" {
			h = []string{"Authorization", "Bearer " + c.secret}
		}
		resp, body := g.get("/_metrics", h...)
		if resp.StatusCode != c.want {
			t.Errorf("%s: %d, want %d", c.who, resp.StatusCode, c.want)
		}
		if c.want == http.StatusForbidden && !strings.Contains(body, "read on * and on every tunnel repo by name") {
			t.Errorf("%s: %q does not say what is needed", c.who, body)
		}
	}
}

// kissmirror_auth_requests_total counts every request once, by what its
// credentials were worth (§6.7).
func TestAuthRequestsMetric(t *testing.T) {
	g := newRig(t, func(o *rigOptions) { o.Auth = true })
	g.serveFile("/a.txt", "hello")
	secret := g.tokenWith("ci", false, map[string]auth.Level{"tools": auth.Read}, false)
	g.get("/tools/a.txt")
	g.get("/tools/a.txt", "Authorization", basic(secret))
	g.get("/tools/a.txt", "Authorization", "Bearer nope")
	must(t, g.az.RevokeGrant(ctx, rootCaller, auth.AnonymousGroup, auth.AllRepos))
	g.get("/tools/a.txt")
	_, body := g.get("/_metrics", "Authorization", "Bearer "+g.tokenWith("prom", false, map[string]auth.Level{auth.AllRepos: auth.Read}, false))
	for _, want := range []string{
		`kissmirror_auth_requests_total{result="anonymous"} 1`,
		`kissmirror_auth_requests_total{result="token"} 1`,
		`kissmirror_auth_requests_total{result="invalid"} 1`,
		`kissmirror_auth_requests_total{result="refused"} 1`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("no %s in\n%s", want, body)
		}
	}
}

// /_mcp is mounted on the main listener with the caller in the context
// (§9.1). An invalid token is handed over as anonymous, unanswered and
// unaudited here: MCP answers its own 401 and records auth.failed with via
// mcp, which only it can say. What only the front door can do is the
// limiter, which counts it as for a repo. A repo listener answers 404, as
// for /_admin/.
func TestAuthMCPEndpoint(t *testing.T) {
	var got authz.Caller
	mcp := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, _ = authz.CallerFrom(r.Context())
		if got.Principal.TokenID == "" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Write([]byte("mcp"))
	})
	g := newRig(t, func(o *rigOptions) {
		o.Auth, o.MCP = true, mcp
		o.Configure = func(c *config.Config) {
			c.Repos = append(c.Repos, &config.Repo{Name: "nexus", Format: config.FormatOCI, Listen: "127.0.0.1:0"})
		}
	})
	secret := g.tokenWith("agent-ops", true, map[string]auth.Level{auth.AllRepos: auth.Read}, false)
	resp, body := g.get("/_mcp", "Authorization", "Bearer "+secret)
	if resp.StatusCode != http.StatusOK || body != "mcp" || got.Principal.Name != "agent-ops" || got.Via != audit.ViaMCP {
		t.Fatalf("status %d, body %q, caller %+v", resp.StatusCode, body, got)
	}
	bad := "Bearer km_agent-ops_" + strings.Repeat("E", 43)
	for range 6 {
		got = authz.Caller{}
		resp, _ = g.get("/_mcp", "Authorization", bad)
		if resp.StatusCode != http.StatusUnauthorized || !reflect.DeepEqual(got.Principal, auth.Anonymous) || got.Via != audit.ViaMCP {
			t.Fatalf("invalid: status %d, caller %+v", resp.StatusCode, got)
		}
	}
	g.mu.Lock()
	holds := len(g.holds)
	g.mu.Unlock()
	if holds != 1 {
		t.Errorf("%d failures waited, want the 6th", holds)
	}
	g.audit.Close()
	if g.hasAudit(audit.ActionAuthFailed, audit.ResultFailed) {
		t.Error("the front door audited MCP's failure; MCP records it, with via mcp")
	}
	r, err := g.client.Get("http://" + g.srv.RepoAddr("nexus") + "/_mcp")
	must(t, err)
	r.Body.Close()
	if r.StatusCode != http.StatusNotFound {
		t.Errorf("repo listener: %d", r.StatusCode)
	}
}

// The caller the front door stored is what the admin UI and the dashboard
// read; /_admin/ ignores a bad Authorization header (the UI uses its cookie).
func TestAuthCallerReachesTheInstanceEndpoints(t *testing.T) {
	var got authz.Caller
	var ok bool
	ui := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { got, ok = authz.CallerFrom(r.Context()) })
	g := newRig(t, func(o *rigOptions) { o.Auth, o.AdminUI = true, ui })
	if resp, _ := g.get("/_admin/", "Authorization", "Bearer nope", "X-Forwarded-For", "10.1.0.7"); resp.StatusCode != http.StatusOK {
		t.Fatalf("admin UI: %d", resp.StatusCode)
	}
	if !ok || !reflect.DeepEqual(got.Principal, auth.Anonymous) || got.Via != audit.ViaUI || got.IP != "10.1.0.7" {
		t.Errorf("caller %+v (%v)", got, ok)
	}
}

// /_guides/ shows a viewer the guides of the repos it can read (auth spec
// §6.5, like / and /_status): the viewer is the admin UI's session when
// there is one, the request's token otherwise, anonymous last. A closed
// repo's guide is refused as the repo would refuse it: a challenge without
// credentials, a 403 to a token or a session without the level. The Tokens
// guide stays public.
func TestAuthGuidesShowReadableRepos(t *testing.T) {
	session := func(r *http.Request) (authz.Caller, bool) {
		if name := r.Header.Get("X-Test-Session"); name != "" {
			return authz.Caller{Principal: auth.Principal{Name: name, Kind: auth.KindUser}, Via: audit.ViaUI}, true
		}
		return authz.Caller{}, false
	}
	g := newRig(t, func(o *rigOptions) {
		o.Auth, o.Session = true, session
		o.Configure = func(c *config.Config) {
			c.Repos = append(c.Repos, &config.Repo{Name: "files", Format: config.FormatRaw,
				Upstreams: []*config.Upstream{{Name: "up", URL: "http://127.0.0.1:1/"}}})
		}
	})
	if _, body := g.get(guides.Path); !strings.Contains(body, "/_guides/tools/curl") || !strings.Contains(body, "/_guides/files/curl") {
		t.Fatalf("the open instance's index:\n%s", body)
	}
	g.closeAnonymous()
	reader := g.tokenWith("ci", false, map[string]auth.Level{"tools": auth.Read}, false)
	must(t, g.az.CreateGroup(ctx, rootCaller, "file-readers", ""))
	must(t, g.az.Grant(ctx, rootCaller, "file-readers", "files", auth.Read))
	must(t, g.az.CreateUser(ctx, rootCaller, "alice", "a long enough password", []string{"file-readers"}))

	for _, c := range []struct {
		who         string
		header      []string
		shown, shut string
		shutStatus  int
	}{
		{"anonymous", nil, "", "tools", http.StatusUnauthorized},
		{"a token reading tools", []string{"Authorization", "Bearer " + reader}, "tools", "files", http.StatusForbidden},
		{"a session reading files", []string{"X-Test-Session", "alice"}, "files", "tools", http.StatusForbidden},
		// The session wins over the header, as on the dashboard.
		{"a session and a token", []string{"X-Test-Session", "alice", "Authorization", "Bearer " + reader}, "files", "tools", http.StatusForbidden},
	} {
		_, body := g.get(guides.Path, c.header...)
		if c.shown != "" && !strings.Contains(body, "/_guides/"+c.shown+"/curl") {
			t.Errorf("%s: the index does not list %s", c.who, c.shown)
		}
		if strings.Contains(body, "/_guides/"+c.shut+"/") {
			t.Errorf("%s: the index lists %s", c.who, c.shut)
		}
		if c.shown != "" {
			if resp, _ := g.get(guides.Path+c.shown+"/curl", c.header...); resp.StatusCode != http.StatusOK {
				t.Errorf("%s: the guide of %s: %d", c.who, c.shown, resp.StatusCode)
			}
		}
		resp, _ := g.get(guides.Path+c.shut+"/curl", c.header...)
		if resp.StatusCode != c.shutStatus {
			t.Errorf("%s: the guide of %s: %d, want %d", c.who, c.shut, resp.StatusCode, c.shutStatus)
		}
		if c.shutStatus == http.StatusUnauthorized && resp.Header.Get("WWW-Authenticate") != `Basic realm="KissMirror"` {
			t.Errorf("%s: the refusal has no challenge", c.who)
		}
		if resp, _ := g.get(guides.TokensPath, c.header...); resp.StatusCode != http.StatusOK {
			t.Errorf("%s: the Tokens guide: %d", c.who, resp.StatusCode)
		}
	}
}

// A blob a closed repo brought into the shared tree is not served by digest
// through a repo its reader can read (auth spec §16, amendment C1): the
// open repo links the bytes only once its own registry has confirmed the
// digest with a HEAD, and answers 404 while it has not. The registry is
// never asked for the bytes a second time.
func TestAuthABlobOfAClosedRepoIsNotReadThroughAnother(t *testing.T) {
	g := newRig(t, func(o *rigOptions) {
		o.Auth, o.RealOCI = true, true
		o.Configure = func(c *config.Config) {
			base := c.Repo("tools").Upstreams[0].URL
			for _, name := range []string{"private", "public"} {
				c.Repos = append(c.Repos, &config.Repo{Name: name, Format: config.FormatOCI, Upstreams: []*config.Upstream{{
					Name: name + "-registry", URL: base + name + "/", MaxDownloads: 4,
				}}})
			}
		}
	})
	g.closeAnonymous()
	private := g.tokenWith("builder", false, map[string]auth.Level{"private": auth.Read}, false)
	reader := g.tokenWith("reader", false, map[string]auth.Level{"public": auth.Read}, false)
	layer := strings.Repeat("a layer of the private image ", 2000)
	sum := sha256.Sum256([]byte(layer))
	digest := hex.EncodeToString(sum[:])
	g.serveFile("/private/v2/corp/secret/blobs/sha256:"+digest, layer)
	if resp, body := g.get("/v2/private/corp/secret/blobs/sha256:"+digest, "Authorization", basic(private)); resp.StatusCode != http.StatusOK || body != layer {
		t.Fatalf("the private repo's own pull: %d, %d bytes", resp.StatusCode, len(body))
	}
	eventually(t, "the private blob's commit", func() bool { ok, _ := g.st.HasBlob(ctx, digest); return ok })

	open := "/v2/public/corp/app/blobs/sha256:" + digest
	upPath := "/public/v2/corp/app/blobs/sha256:" + digest
	if resp, body := g.get(open, "Authorization", basic(reader)); resp.StatusCode != http.StatusNotFound || body == layer {
		t.Fatalf("the public repo, whose registry has no such blob: %d, %d bytes", resp.StatusCode, len(body))
	}
	g.serveFile(upPath, layer)
	if resp, body := g.get(open, "Authorization", basic(reader)); resp.StatusCode != http.StatusOK || body != layer {
		t.Fatalf("the public repo, whose registry has it: %d, %d bytes", resp.StatusCode, len(body))
	}
	g.mu.Lock()
	heads, gets := g.methods["HEAD "+upPath], g.methods["GET "+upPath]
	g.mu.Unlock()
	if heads != 2 || gets != 0 {
		t.Errorf("the public registry saw %d HEAD and %d GET, want two HEAD and no download", heads, gets)
	}
}

// A request of the admin UI names the person signed in, not anonymous (fix
// wave M1): the UI knows the session, the front door wrote the line, and
// authz.NoteSession is how the one tells the other. Nothing changes for the
// request's rights: the note is for the line.
func TestAuthRequestLineNamesTheSession(t *testing.T) {
	ui := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authz.NoteSession(r.Context(), authz.Caller{Principal: auth.Principal{Name: "alice", Kind: auth.KindUser}, Via: audit.ViaUI})
		io.WriteString(w, "ui")
	})
	g := newRig(t, func(o *rigOptions) { o.Auth, o.AdminUI = true, ui })
	g.get("/_admin/account")
	eventually(t, "the request line", func() bool { _, ok := g.logs.find("request"); return ok })
	if line, _ := g.logs.find("request"); line["actor"] != "alice" || line["token"] != nil {
		t.Errorf("request line: %v", line)
	}
	// Outside a request of this server, the note goes nowhere.
	authz.NoteSession(context.Background(), authz.Caller{Principal: auth.Root})
}

// An Authorization header that is there but empty, or there twice, is an
// invalid credential, never an anonymous request (§6.1, fix wave M4): a
// proxy that blanks the header, or a client that sends one of its own beside
// a proxy's, must not be read as nobody. Neither reaches a format.
func TestAuthEmptyOrRepeatedAuthorizationIsInvalid(t *testing.T) {
	g := newRig(t, func(o *rigOptions) { o.Auth = true })
	g.serveFile("/a.txt", "hello")
	secret := g.tokenWith("ci", false, map[string]auth.Level{"tools": auth.Read}, false)
	var seen []http.Header
	g.setStub(func(w http.ResponseWriter, r *http.Request) { seen = append(seen, r.Header.Clone()) })
	for name, values := range map[string][]string{
		"empty":    {""},
		"repeated": {basic(secret), basic(secret)},
		"mixed":    {"", basic(secret)},
	} {
		for _, path := range []string{"/tools/a.txt", "/stubs/x"} {
			req, _ := http.NewRequest(http.MethodGet, g.url(path), nil)
			req.Header["Authorization"] = values
			resp, err := g.client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusUnauthorized {
				t.Errorf("%s on %s: %d, want 401", name, path, resp.StatusCode)
			}
		}
	}
	if len(seen) != 0 {
		t.Errorf("%d requests reached the format", len(seen))
	}
	// And withoutCredentials removes a header that is there, empty or not.
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header["Authorization"] = []string{""}
	r.Header["Cookie"] = []string{""}
	if got := withoutCredentials(r); len(got.Header.Values("Authorization")) != 0 || len(got.Header.Values("Cookie")) != 0 {
		t.Errorf("an empty header survived: %v", got.Header)
	}
}

// A client that still sends the credential it sent to Nexus, a password or
// another tool's token, is served as anonymous while anonymous reads what it
// asks for (auth spec §6.1 as amended, final review; §2: nothing breaks on
// upgrade): counted invalid and named on the request line, but neither
// audited nor held by the limiter, since it is no attempt at a token. Where
// anonymous lacks the level it keeps its 401, and a token-shaped credential
// that fails keeps its 401 everywhere.
func TestAuthNonTokenCredentialsOnAnOpenInstance(t *testing.T) {
	nexus := "Basic " + base64.StdEncoding.EncodeToString([]byte("alice:nexus-password"))
	npm := "Bearer npm_0123456789abcdef"
	newOpenRig := func(t *testing.T) *rig {
		status := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("{}")) })
		g := newRig(t, func(o *rigOptions) {
			o.Auth, o.Status, o.Dashboard = true, status, status
			o.Configure = func(c *config.Config) {
				c.Repos = append(c.Repos, &config.Repo{Name: "docker", Format: config.FormatOCI})
				c.OCI.DefaultRepo = "docker"
			}
		})
		g.serveFile("/a.txt", "hello")
		g.setStub(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "stub") })
		return g
	}
	holds := func(g *rig) int {
		g.mu.Lock()
		defer g.mu.Unlock()
		return len(g.holds)
	}
	// failures closes the log, which flushes the aggregated minute, and
	// counts the auth.failed attempts it holds.
	failures := func(g *rig) int {
		must(g.t, g.audit.Close())
		n := 0
		for _, r := range g.auditRecords() {
			if r.Action == audit.ActionAuthFailed {
				n += r.Count
			}
		}
		return n
	}

	t.Run("open", func(t *testing.T) {
		g := newOpenRig(t)
		lines := 0
		for _, h := range []string{nexus, npm} {
			for _, path := range []string{"/tools/a.txt", "/v2/", "/_metrics", "/_status", "/"} {
				resp, _ := g.get(path, "Authorization", h)
				lines++
				if resp.StatusCode != http.StatusOK {
					t.Errorf("%.12s… on %s: %d, want 200 as anonymous", h, path, resp.StatusCode)
				}
			}
		}
		eventually(t, "the request lines", func() bool { return g.requestLines() == lines })
		line, _ := g.logs.find("request")
		if line["actor"] != "anonymous" || line["token"] != nil {
			t.Errorf("request line: %v", line)
		}
		if _, body := g.get("/_metrics"); !strings.Contains(body, fmt.Sprintf(`kissmirror_auth_requests_total{result="invalid"} %d`, lines)) {
			t.Errorf("the metrics do not count the %d as invalid:\n%s", lines, body)
		}
		// Five failures are free before the limiter holds: seven more show
		// that these are not counted.
		for range 7 {
			g.get("/tools/a.txt", "Authorization", nexus)
		}
		if n := holds(g); n != 0 {
			t.Errorf("%d holds after the old passwords", n)
		}
		// A token-shaped credential that fails is a 401 on the open repo.
		unknown := "Bearer km_ci_" + strings.Repeat("A", 43)
		if resp, _ := g.get("/tools/a.txt", "Authorization", unknown); resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("unknown token on an open repo: %d", resp.StatusCode)
		}
		if n := failures(g); n != 1 {
			t.Errorf("%d audited failures, want the unknown token's alone", n)
		}
	})

	t.Run("closed", func(t *testing.T) {
		g := newOpenRig(t)
		must(t, g.az.RevokeGrant(ctx, rootCaller, auth.AnonymousGroup, auth.AllRepos))
		must(t, g.az.Grant(ctx, rootCaller, auth.AnonymousGroup, "stubs", auth.Read))
		for _, h := range []string{nexus, npm} {
			for _, path := range []string{"/tools/a.txt", "/v2/", "/_metrics"} {
				if resp, _ := g.get(path, "Authorization", h); resp.StatusCode != http.StatusUnauthorized {
					t.Errorf("%.12s… on %s where anonymous cannot read: %d, want 401", h, path, resp.StatusCode)
				}
			}
		}
		// The repo anonymous still reads serves it.
		if resp, body := g.get("/stubs/x", "Authorization", nexus); resp.StatusCode != http.StatusOK || body != "stub" {
			t.Errorf("old password on a repo anonymous reads: %d %q", resp.StatusCode, body)
		}
		if n := failures(g); n != 6 {
			t.Errorf("%d audited failures, want the six 401s", n)
		}
		if n := holds(g); n != 1 {
			t.Errorf("%d holds, want the sixth failure's", n)
		}
	})
}

// A path alias is decided as the repo it routes to (auth spec §6.2, final
// review, Review Focus 2): an alias of a closed repo asks for a token, and a
// reader's token reads through it.
func TestAuthAnAliasIsDecidedAsItsRepo(t *testing.T) {
	g := newRig(t, func(o *rigOptions) {
		o.Auth = true
		o.Configure = func(c *config.Config) { c.Repo("tools").Aliases = []string{"/repository/tools-all"} }
	})
	g.serveFile("/a.txt", "hello")
	g.closeAnonymous()
	reader := g.tokenWith("ci", false, map[string]auth.Level{"tools": auth.Read}, false)
	other := g.tokenWith("other", false, map[string]auth.Level{"stubs": auth.Read}, false)
	resp, _ := g.get("/repository/tools-all/a.txt")
	if resp.StatusCode != http.StatusUnauthorized || resp.Header.Get("WWW-Authenticate") != `Basic realm="KissMirror"` {
		t.Fatalf("anonymous through the alias: %d %q", resp.StatusCode, resp.Header.Get("WWW-Authenticate"))
	}
	if resp, body := g.get("/repository/tools-all/a.txt", "Authorization", basic(reader)); resp.StatusCode != http.StatusOK || body != "hello" {
		t.Fatalf("a reader through the alias: %d %q", resp.StatusCode, body)
	}
	if resp, body := g.get("/repository/tools-all/a.txt", "Authorization", basic(other)); resp.StatusCode != http.StatusForbidden ||
		strings.TrimSpace(body) != "other may not read repo tools" {
		t.Fatalf("another repo's reader through the alias: %d %q", resp.StatusCode, body)
	}
}
