package adminui

import (
	"net/http"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/auth"
	"github.com/jonhicks/kissmirror/internal/dashboard"
)

// The pages a user who is no admin can reach — objects, search, events,
// guides — never show a repo that user cannot read, nor what only an admin
// may see (auth spec §6.5), whatever the dashboard's document holds: the
// Status closure serve passes is the whole document, unfiltered, and the
// document lists repos the configuration no longer has, and token events.
func TestNonAdminPagesShowOnlyReadableRepos(t *testing.T) {
	status := func() dashboard.StatusDoc {
		doc := testStatus()
		doc.Repos = append(doc.Repos,
			// A repo removed from the configuration whose objects are still
			// held: the objects picker offers it to those who read it.
			dashboard.RepoDoc{Name: "vault-legacy", Format: "raw", Upstreams: []dashboard.UpstreamDoc{{Name: "old"}}})
		doc.Events = append(doc.Events,
			dashboard.EventDoc{Time: testTime, Level: "warn", Repo: "tools", Upstream: "up", Message: "tools upstream refused"},
			dashboard.EventDoc{Time: testTime, Level: "warn", Repo: "vault-legacy", Message: "vault-legacy is full"},
			dashboard.EventDoc{Time: testTime, Level: "warn", Message: "token 0a1b2c3d4e5f of bob expires in 3 days", AdminOnly: true})
		return doc
	}
	g := newRig(t, func(d *Deps) { d.Status = status })
	g.closeAnonymous()
	g.group("readers", false, map[string]auth.Level{"pypi": auth.Read})
	s, _ := g.signInAs("rita", g.user("rita", "readers"))

	for _, page := range []string{
		"/_admin/objects", "/_admin/objects?repo=pypi", "/_admin/search?q=tool", "/_admin/search?q=numpy",
		"/_admin/events", "/_admin/guides",
	} {
		body := wantPage(t, g.get(page, s), http.StatusOK)
		for _, hidden := range []string{"tools", "bin/tool-1.0", "vault-legacy", "docker.io", "0a1b2c3d4e5f", "expires in"} {
			if strings.Contains(body, hidden) {
				t.Errorf("%s shows %q to a reader of pypi alone", page, hidden)
			}
		}
	}
	// What rita reads is there: the rows, its events, its guides.
	for page, want := range map[string]string{
		"/_admin/objects":        `href="/_admin/objects?repo=pypi"`,
		"/_admin/search?q=numpy": "files/numpy-2.1.0.tar.gz",
		"/_admin/events":         "the breaker opened",
		"/_admin/guides":         "/_guides/pypi/pip",
	} {
		if body := g.get(page, s).Body.String(); !strings.Contains(body, want) {
			t.Errorf("%s does not show %q", page, want)
		}
	}
	// An admin sees the token event; the instance-wide one is everybody's.
	root, _ := g.signIn()
	body := wantPage(t, g.get("/_admin/events", root), http.StatusOK)
	for _, want := range []string{"0a1b2c3d4e5f", "vault-legacy is full", "the index was rebuilt from the store"} {
		if !strings.Contains(body, want) {
			t.Errorf("root's events page does not show %q", want)
		}
	}
	if body := g.get("/_admin/events", s).Body.String(); !strings.Contains(body, "the index was rebuilt from the store") {
		t.Error("rita's events page lacks the instance-wide event")
	}
}
