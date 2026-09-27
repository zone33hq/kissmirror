package server

import (
	"net/http"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/audit"
	"github.com/jonhicks/kissmirror/internal/auth"
	"github.com/jonhicks/kissmirror/internal/authz"
	"github.com/jonhicks/kissmirror/internal/config"
)

// hostedRig is a rig whose stubs repo is a hosted one, its stub answering
// with the method it was given: what reaches the format is what the front
// door admitted.
func hostedRig(t *testing.T) *rig {
	t.Helper()
	g := newRig(t, func(o *rigOptions) {
		o.Auth = true
		o.Configure = func(c *config.Config) { c.Repos[0].Type = config.TypeHosted }
	})
	g.setStub(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("reached " + r.Method)) })
	return g
}

// The level of each method on a hosted repo (Plan P ruling R7, hosted spec
// §7.1): read for GET and HEAD, write for PUT, POST and PATCH, delete for
// DELETE. A token without the level is a 403 naming it, audited as
// auth.refused with that level; anonymous never writes: a 401 with the
// challenge, so that a client with a token sends it.
func TestHostedRepoMethodLevels(t *testing.T) {
	g := hostedRig(t)
	reader := g.tokenWith("reader", false, map[string]auth.Level{"stubs": auth.Read}, false)
	writer := g.tokenWith("writer", false, map[string]auth.Level{"stubs": auth.Write}, false)
	deleter := g.tokenWith("deleter", false, map[string]auth.Level{"stubs": auth.Delete}, false)
	readOnly := g.tokenWith("ro", true, map[string]auth.Level{"stubs": auth.Delete}, false)

	cases := []struct {
		who, secret, method string
		want                int
		body                string
	}{
		{"reader", reader, http.MethodGet, http.StatusOK, "reached GET"},
		{"reader", reader, http.MethodPut, http.StatusForbidden, "reader may not write to repo stubs (write needed)"},
		{"reader", reader, http.MethodPost, http.StatusForbidden, "reader may not write to repo stubs (write needed)"},
		{"reader", reader, http.MethodDelete, http.StatusForbidden, "reader may not delete from repo stubs (delete needed)"},
		{"writer", writer, http.MethodPut, http.StatusOK, "reached PUT"},
		{"writer", writer, http.MethodPost, http.StatusOK, "reached POST"},
		{"writer", writer, http.MethodPatch, http.StatusOK, "reached PATCH"},
		{"writer", writer, http.MethodDelete, http.StatusForbidden, "writer may not delete from repo stubs (delete needed)"},
		{"deleter", deleter, http.MethodDelete, http.StatusOK, "reached DELETE"},
		{"deleter", deleter, http.MethodPut, http.StatusOK, "reached PUT"},
		{"a read-only token", readOnly, http.MethodPut, http.StatusForbidden, "ro may not write to repo stubs (write needed)"},
		{"a read-only token", readOnly, http.MethodGet, http.StatusOK, "reached GET"},
	}
	for _, c := range cases {
		resp, body, err := g.try(c.method, "/stubs/dir/f.txt", "Authorization", "Bearer "+c.secret)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != c.want || strings.TrimSpace(body) != c.body {
			t.Errorf("%s %s: %d %q, want %d %q", c.who, c.method, resp.StatusCode, body, c.want, c.body)
		}
	}
	var levels []string
	for _, r := range g.auditRecords() {
		if r.Action == audit.ActionAuthRefused && r.Target == "repo:stubs" {
			levels = append(levels, r.Detail["level"].(string))
		}
	}
	for _, want := range []string{"write", "delete"} {
		if !strings.Contains(strings.Join(levels, ","), want) {
			t.Errorf("no auth.refused at level %s: %v", want, levels)
		}
	}

	// Anonymous reads every proxy repo, but neither reads nor writes the
	// hosted one: its '*' never reaches it (auth spec §4.2).
	for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete} {
		resp, _, err := g.try(method, "/stubs/dir/f.txt")
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != http.StatusUnauthorized || resp.Header.Get("WWW-Authenticate") != `Basic realm="KissMirror"` {
			t.Errorf("anonymous %s: %d", method, resp.StatusCode)
		}
	}
	// Named in anonymous's grants, it is readable, and still not writable.
	must(t, g.az.Grant(ctx, rootCaller, auth.AnonymousGroup, "stubs", auth.Read))
	if resp, body := g.get("/stubs/dir/f.txt"); resp.StatusCode != http.StatusOK || body != "reached GET" {
		t.Errorf("anonymous GET of a named hosted repo: %d %q", resp.StatusCode, body)
	}
	if resp, _, _ := g.try(http.MethodPut, "/stubs/dir/f.txt"); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("anonymous PUT: %d", resp.StatusCode)
	}
}

// A proxy repo is unchanged: every method needs read, and the format
// answers the methods it does not serve.
func TestProxyRepoMethodsNeedRead(t *testing.T) {
	g := hostedRig(t)
	g.closeAnonymous()
	reader := g.tokenWith("reader", false, map[string]auth.Level{"tools": auth.Read}, false)
	for _, method := range []string{http.MethodPut, http.MethodDelete, http.MethodPost} {
		resp, _, err := g.try(method, "/tools/a.txt", "Authorization", "Bearer "+reader)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != http.StatusMethodNotAllowed {
			t.Errorf("%s with read: %d, want the format's 405", method, resp.StatusCode)
		}
	}
}

// A scoped token (hosted spec §7.2) reaches only its repos, whatever its
// owner may do, with a 403 that says its scope; and it has no admin right,
// so /_metrics refuses it even for an admin owner.
func TestScopedTokenOnTheFrontDoor(t *testing.T) {
	g := hostedRig(t)
	g.closeAnonymous()
	must(t, g.az.CreateServiceAccount(ctx, rootCaller, "ci", "", "", []string{auth.AdminsGroup}))
	secret, _, err := g.az.CreateToken(ctx, rootCaller, "ci", authz.TokenSpec{Repos: []string{"stubs"}})
	must(t, err)
	g.serveFile("/a.txt", "hello")
	if resp, body, _ := g.try(http.MethodDelete, "/stubs/x", "Authorization", "Bearer "+secret); resp.StatusCode != http.StatusOK {
		t.Errorf("inside the scope: %d %q", resp.StatusCode, body)
	}
	resp, body := g.get("/tools/a.txt", "Authorization", "Bearer "+secret)
	if resp.StatusCode != http.StatusForbidden || strings.TrimSpace(body) != "ci may not read repo tools; the token reaches only stubs" {
		t.Errorf("outside the scope: %d %q", resp.StatusCode, body)
	}
	if !g.hasAudit(audit.ActionAuthRefused, audit.ResultRefused) {
		t.Error("the refusal was not audited")
	}
	if resp, _ := g.get("/_metrics", "Authorization", "Bearer "+secret); resp.StatusCode != http.StatusForbidden {
		t.Errorf("metrics with a scoped admin token: %d", resp.StatusCode)
	}
}

// /_metrics is open while anonymous reads every repo; once a hosted repo is
// configured, anonymous's '*' is no longer every repo (Plan P ruling R6),
// and a token with its own '*: read' is what Prometheus sends.
func TestMetricsCloseWithAHostedRepo(t *testing.T) {
	g := hostedRig(t)
	if resp, _ := g.get("/_metrics"); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("anonymous metrics with a hosted repo: %d", resp.StatusCode)
	}
	prom := g.tokenWith("prom", false, map[string]auth.Level{auth.AllRepos: auth.Read}, false)
	if resp, _ := g.get("/_metrics", "Authorization", "Bearer "+prom); resp.StatusCode != http.StatusOK {
		t.Errorf("a '*: read' token: %d", resp.StatusCode)
	}
}
