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

// npm's dist-tag removal is a DELETE that needs write on a hosted npm repo
// (Plan R ruling R12), however the client encodes the scope's "/"; every
// other DELETE of the repo needs delete.
func TestHostedNPMDistTagRemovalNeedsWrite(t *testing.T) {
	g := newRig(t, func(o *rigOptions) {
		o.Auth = true
		o.Configure = func(c *config.Config) { c.Repos[0].Type, c.Repos[0].Format = config.TypeHosted, config.FormatNPM }
	})
	g.setStub(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("reached " + r.Method)) })
	writer := g.tokenWith("writer", false, map[string]auth.Level{"stubs": auth.Write}, false)
	for path, want := range map[string]int{
		"/stubs/-/package/demo/dist-tags/beta":        http.StatusOK,
		"/stubs/-/package/@corp%2flib/dist-tags/beta": http.StatusOK,
		"/stubs/-/package/@corp%2Flib/dist-tags/beta": http.StatusOK,
		"/stubs/-/package/@corp/lib/dist-tags/beta":   http.StatusOK,
		"/stubs/demo/-rev/1-abc":                      http.StatusForbidden,
		"/stubs/demo/-/demo-1.0.0.tgz/-rev/1-abc":     http.StatusForbidden,
		"/stubs/-/package/demo/dist-tags":             http.StatusForbidden,
	} {
		resp, body, err := g.try(http.MethodDelete, path, "Authorization", "Bearer "+writer)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != want {
			t.Errorf("DELETE %s: %d %q, want %d", path, resp.StatusCode, body, want)
		}
	}
}

// npm install's bulk audit and npm search are POSTs that read (Plan R
// ruling R31): on a hosted npm repo a token with read reaches the format,
// which answers them 404, and any other POST there still needs write.
func TestHostedNPMAuditAndSearchRead(t *testing.T) {
	g := newRig(t, func(o *rigOptions) {
		o.Auth = true
		o.Configure = func(c *config.Config) { c.Repos[0].Type, c.Repos[0].Format = config.TypeHosted, config.FormatNPM }
	})
	g.setStub(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("reached " + r.Method)) })
	reader := g.tokenWith("reader", false, map[string]auth.Level{"stubs": auth.Read}, false)
	for path, want := range map[string]int{
		"/stubs/-/npm/v1/security/advisories/bulk": http.StatusOK,
		"/stubs/-/npm/v1/security/audits/quick":    http.StatusOK,
		"/stubs/-/v1/search":                       http.StatusOK,
		"/stubs/demo":                              http.StatusForbidden,
		"/stubs/-/npm/v1/security":                 http.StatusForbidden,
	} {
		resp, body, err := g.try(http.MethodPost, path, "Authorization", "Bearer "+reader)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != want {
			t.Errorf("POST %s: %d %q, want %d", path, resp.StatusCode, body, want)
		}
	}
	if resp, _, err := g.try(http.MethodPost, "/stubs/-/npm/v1/security/advisories/bulk"); err != nil || resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("anonymous: %v %v", resp, err)
	}
}

// A refusal of a caller's right on an npm repo is npm's JSON error, which
// npm, pnpm and Yarn print, where they print nothing of a text body: the
// 403 of a token that reaches other repos says which (hosted spec §7.2).
// Another repo's refusal stays text.
func TestNPMRefusalsSayWhyInJSON(t *testing.T) {
	g := newRig(t, func(o *rigOptions) {
		o.Auth = true
		o.Configure = func(c *config.Config) { c.Repos[0].Type, c.Repos[0].Format = config.TypeHosted, config.FormatNPM }
	})
	g.setStub(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("reached " + r.Method)) })
	writer := g.tokenWith("writer", false, map[string]auth.Level{"stubs": auth.Write}, false)
	resp, body, err := g.try(http.MethodDelete, "/stubs/demo/-rev/1-abc", "Authorization", "Bearer "+writer)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusForbidden || resp.Header.Get("Content-Type") != "application/json" ||
		body != `{"error":"writer may not delete from repo stubs (delete needed)"}` {
		t.Errorf("an npm repo's 403: %d %q %q", resp.StatusCode, resp.Header.Get("Content-Type"), body)
	}
}

// A refusal on an hf repo says why where huggingface_hub reads it, in
// X-Error-Message (AI spec §5.4, survey U19): the 401 of a request without
// credentials, the 401 of a token that is not valid, the 403 of a token
// without the right. The status is unchanged.
func TestHFRefusalsSayWhy(t *testing.T) {
	g := newRig(t, func(o *rigOptions) {
		o.Auth = true
		o.Configure = func(c *config.Config) { c.Repos[0].Format = config.FormatHF }
	})
	g.closeAnonymous()
	g.setStub(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("reached " + r.Method)) })
	other := g.tokenWith("other", false, map[string]auth.Level{"tools": auth.Read}, false)
	for _, c := range []struct {
		header []string
		status int
		msg    string
	}{
		{nil, http.StatusUnauthorized, "authentication required: set HF_TOKEN to a KissMirror token that may read repo stubs"},
		{[]string{"Authorization", "Bearer km_notatoken"}, http.StatusUnauthorized, "the token sent is not valid for this KissMirror instance: HF_TOKEN must be a KissMirror token"},
		{[]string{"Authorization", "Bearer " + other}, http.StatusForbidden, "other may not read repo stubs"},
	} {
		resp, _, err := g.try(http.MethodGet, "/stubs/org/m/resolve/main/config.json", c.header...)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != c.status || resp.Header.Get("X-Error-Message") != c.msg {
			t.Errorf("%v: %d %q", c.header, resp.StatusCode, resp.Header.Get("X-Error-Message"))
		}
	}
}
