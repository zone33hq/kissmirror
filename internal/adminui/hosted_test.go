package adminui

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/audit"
	"github.com/jonhicks/kissmirror/internal/auth"
	"github.com/jonhicks/kissmirror/internal/config"
)

// hostedTools makes the rig's tools repo a hosted one.
func hostedTools(d *Deps) { d.Config.Repos[1].Type = config.TypeHosted }

// A token's repos (hosted spec §7.2) on the pages: the creation form takes
// them, the creation page says the scope with the repos that are not
// configured and gives the guides of the scope's repos only; the account,
// Tokens and Access pages say the scope too.
func TestTokenScopeOnThePages(t *testing.T) {
	g := newRig(t)
	g.closeAnonymous()
	g.group("readers", false, map[string]auth.Level{"pypi": auth.Read, "tools": auth.Read})
	pw := g.user("alice", "readers")
	s, token := g.signInAs("alice", pw)
	body := wantPage(t, g.get(pathAccount, s), http.StatusOK)
	if !strings.Contains(body, `name="repos"`) {
		t.Fatal("the token form has no repos field")
	}
	w := g.post(pathAccount, s, form(token, "do", "token-create", "name", "ci", "days", "30", "repos", "tools, gone tools"))
	body = wantPage(t, w, http.StatusOK)
	secret := secretRE.FindString(body)
	tok, ok := g.az.Snapshot().Token(auth.TokenID(secret))
	if !ok || !slices.Equal(tok.Repos, []string{"gone", "tools"}) {
		t.Fatalf("token %+v", tok)
	}
	for _, want := range []string{"repos: gone,tools (not configured: gone)", "/tools/\npassword = " + secret} {
		if !strings.Contains(body, want) {
			t.Errorf("the creation page has no %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "/pypi/") {
		t.Error("the creation page has snippets for a repo outside the token's scope")
	}
	if r, _ := g.lastRecord(audit.ActionTokenCreate); r.Detail["repos"] == nil {
		t.Errorf("token.create has no repos: %+v", r.Detail)
	}
	if body := wantPage(t, g.get(pathAccount, s), http.StatusOK); !strings.Contains(body, "repos: gone,tools") {
		t.Error("the account page does not say the scope")
	}

	// A scope that is not repo names, or too long a field, is the form
	// again with the reason; nothing is made.
	n := len(g.az.Snapshot().Tokens())
	body = wantPage(t, g.post(pathAccount, s, form(token, "do", "token-create", "days", "30", "repos", "Tools")), http.StatusBadRequest)
	if !strings.Contains(body, "is not a repo name") {
		t.Errorf("an invalid scope:\n%s", body)
	}
	wantPage(t, g.post(pathAccount, s, form(token, "do", "token-create", "days", "30", "repos", strings.Repeat("a,", 3000))), http.StatusBadRequest)
	if len(g.az.Snapshot().Tokens()) != n {
		t.Error("a refused form made a token")
	}

	root, _ := g.signIn()
	if body := wantPage(t, g.get(pathTokens, root), http.StatusOK); !strings.Contains(body, "repos: gone,tools (not configured: gone)") {
		t.Error("the Tokens page does not say the scope")
	}
	body = wantPage(t, g.get(pathAccess+"?target="+tok.ID, root), http.StatusOK)
	for _, want := range []string{"repos: gone,tools", "in the token's repos, reaching nothing"} {
		if !strings.Contains(body, want) {
			t.Errorf("the Access page has no %q:\n%s", want, body)
		}
	}
}

// A hosted repo (Plan P ruling R9, R6): its objects offer no purge and no
// invalidate, a confirmation asked by hand is refused with the reason, and
// the rights pages mark it hosted.
func TestHostedRepoOnTheObjectPages(t *testing.T) {
	g := newRig(t, hostedTools)
	s, token := g.signIn()
	body := wantPage(t, g.get("/_admin/objects?repo=tools", s), http.StatusOK)
	if !strings.Contains(body, "bin/tool-1.0") {
		t.Fatalf("the hosted repo's objects are not listed:\n%s", body)
	}
	for _, offer := range []string{"Purge selected", "Invalidate selected", "Purge everything matching"} {
		if strings.Contains(body, offer) {
			t.Errorf("a hosted repo offers %q", offer)
		}
	}
	for _, do := range []string{"purge-selected", "invalidate-selected"} {
		sel := url.Values{"csrf": {token}, "do": {do}, "from": {"objects"}, "repo": {"tools"},
			"sel": {url.Values{"repo": {"tools"}, "upstream": {"up"}, "key": {"bin/tool-1.0"}, "size": {"1000"}}.Encode()}}
		body = wantPage(t, g.post("/_admin/confirm", s, sel), http.StatusForbidden)
		if !strings.Contains(body, "Repo tools is hosted") {
			t.Errorf("%s of a hosted repo:\n%s", do, body)
		}
	}
	if len(g.svc.purges)+len(g.svc.invalidates) != 0 {
		t.Fatal("the service was asked")
	}
	// A proxy repo keeps its actions.
	if body := wantPage(t, g.get("/_admin/objects?repo=pypi", s), http.StatusOK); !strings.Contains(body, "Purge selected") {
		t.Error("a proxy repo lost its purge")
	}
}

// The visit's rights are hosted-aware (Plan P ruling R6): a user whose only
// '*' is anonymous's does not read the hosted repo, so the objects page
// refuses it and the account page says none.
func TestHostedRepoIsNotReadThroughAnonymous(t *testing.T) {
	g := newRig(t, hostedTools)
	pw := g.user("alice")
	s, _ := g.signInAs("alice", pw)
	w := g.get("/_admin/objects?repo=tools", s)
	if w.Code == http.StatusOK && strings.Contains(w.Body.String(), "bin/tool-1.0") {
		t.Fatal("alice lists a hosted repo through anonymous's '*'")
	}
	body := wantPage(t, g.get(pathAccount, s), http.StatusOK)
	if !strings.Contains(body, `tools <span class="badge">raw</span> <span class="badge">hosted</span></td><td>none</td>`) {
		t.Errorf("the account page's row for tools:\n%s", body)
	}
}

// The guides page links the Hosted guide once a repo is hosted, and not
// before (Plan P ruling R27).
func TestGuidesPageLinksTheHostedGuide(t *testing.T) {
	g := newRig(t)
	s, _ := g.signIn()
	if body := wantPage(t, g.get("/_admin/guides", s), http.StatusOK); strings.Contains(body, `href="/_guides/hosted"`) {
		t.Error("the guides page links the Hosted guide while no repo is hosted")
	}
	g = newRig(t, hostedTools)
	s, _ = g.signIn()
	if body := wantPage(t, g.get("/_admin/guides", s), http.StatusOK); !strings.Contains(body, `href="/_guides/hosted"`) {
		t.Errorf("the guides page does not link the Hosted guide:\n%s", body)
	}
}
