package adminui

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/zone33hq/kissmirror/internal/audit"
	"github.com/zone33hq/kissmirror/internal/auth"
)

// allPages are the GET pages of the UI and the right each needs (auth spec
// §7.2; the step-3 pages per §4.2's table).
var allPages = []struct {
	path  string
	right string // "any", "read" (at least one repo), "admin"
}{
	{"/_admin/objects", "read"},
	{"/_admin/search", "read"},
	{"/_admin/blobs", "admin"},
	{"/_admin/events", "read"},
	{"/_admin/cleanup", "admin"},
	{"/_admin/config", "admin"},
	{"/_admin/guides", "read"},
	{"/_admin/users", "admin"},
	{"/_admin/service-accounts", "admin"},
	{"/_admin/groups", "admin"},
	{"/_admin/tokens", "admin"},
	{"/_admin/access", "admin"},
	{"/_admin/audit", "admin"},
	{"/_admin/account", "any"},
}

// Every page checks its right, and a page the principal cannot use is not
// linked (§7.2). Root and a member of admins use everything; a user who reads
// one repo uses the pages about content; a user who reads nothing has only
// their account.
func TestEveryPagePerRight(t *testing.T) {
	g := newRig(t)
	g.closeAnonymous()
	g.group("readers", false, map[string]auth.Level{"pypi": auth.Read})
	admin := g.user("ada", auth.AdminsGroup)
	reader := g.user("rita", "readers")
	nobody := g.user("nemo")
	root, _ := g.signIn()
	for _, who := range []struct {
		name   string
		cookie *http.Cookie
		may    map[string]bool
	}{
		{"root", root, map[string]bool{"any": true, "read": true, "admin": true}},
		{"a member of admins", func() *http.Cookie { c, _ := g.signInAs("ada", admin); return c }(), map[string]bool{"any": true, "read": true, "admin": true}},
		{"a reader of one repo", func() *http.Cookie { c, _ := g.signInAs("rita", reader); return c }(), map[string]bool{"any": true, "read": true}},
		{"a user who reads nothing", func() *http.Cookie { c, _ := g.signInAs("nemo", nobody); return c }(), map[string]bool{"any": true}},
	} {
		t.Run(who.name, func(t *testing.T) {
			nav := wantPage(t, g.get(pathAccount, who.cookie), http.StatusOK)
			for _, p := range allPages {
				w := g.get(p.path, who.cookie)
				linked := strings.Contains(nav, `href="`+p.path+`"`)
				if who.may[p.right] {
					wantPage(t, w, http.StatusOK)
					if !linked {
						t.Errorf("%s is usable but not linked", p.path)
					}
					continue
				}
				body := wantPage(t, w, http.StatusForbidden)
				if linked {
					t.Errorf("%s is linked but refused", p.path)
				}
				// A refusal of a page is not a forged request: the top bar
				// stays, so as not to strand the user.
				if !strings.Contains(body, `action="/_admin/logout"`) {
					t.Errorf("the refusal of %s has no top bar", p.path)
				}
			}
		})
	}
	// Signed out, every page leads to the login.
	for _, p := range allPages {
		if w := g.get(p.path, nil); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/_admin/login" {
			t.Errorf("GET %s signed out: status %d, location %q", p.path, w.Code, w.Header().Get("Location"))
		}
	}
}

// The objects page offers the actions the caller's level allows on the repo:
// read shows the rows, write adds invalidate, delete adds purge (§4.2).
func TestObjectsActionsFollowTheLevel(t *testing.T) {
	g := newRig(t)
	g.closeAnonymous()
	for _, tc := range []struct {
		level             auth.Level
		invalidate, purge bool
	}{
		{auth.Read, false, false},
		{auth.Write, true, false},
		{auth.Delete, true, true},
	} {
		group, name := "g-"+tc.level.String(), "u-"+tc.level.String()
		g.group(group, false, map[string]auth.Level{"pypi": tc.level})
		pw := g.user(name, group)
		s, _ := g.signInAs(name, pw)
		body := wantPage(t, g.get("/_admin/objects?repo=pypi", s), http.StatusOK)
		if !strings.Contains(body, "files/numpy-2.1.0.tar.gz") {
			t.Errorf("%s: the rows are missing", tc.level)
		}
		if got := strings.Contains(body, "Invalidate selected"); got != tc.invalidate {
			t.Errorf("%s: invalidate offered %v", tc.level, got)
		}
		if got := strings.Contains(body, "Purge selected"); got != tc.purge {
			t.Errorf("%s: purge offered %v", tc.level, got)
		}
		if got := strings.Contains(body, `name="sel"`); got != (tc.invalidate || tc.purge) {
			t.Errorf("%s: checkboxes %v with no action to take", tc.level, got)
		}
		// The repo picker lists what the user can read, and only that.
		body = wantPage(t, g.get("/_admin/objects", s), http.StatusOK)
		if !strings.Contains(body, `href="/_admin/objects?repo=pypi"`) || strings.Contains(body, `href="/_admin/objects?repo=tools"`) {
			t.Errorf("%s: the repo picker:\n%s", tc.level, body)
		}
		// Another repo is refused by authz, and the service never asked.
		asked := len(g.svc.queries)
		wantPage(t, g.get("/_admin/objects?repo=tools", s), http.StatusForbidden)
		if len(g.svc.queries) != asked {
			t.Errorf("%s: a refused listing reached the service", tc.level)
		}
	}
}

// An action beyond the caller's level is refused at the confirmation, before
// anything is counted, and at the perform step by authz, before anything
// runs; the refusal is audited (§8.1 result refused).
func TestActionsBeyondTheLevelAreRefused(t *testing.T) {
	g := newRig(t)
	g.closeAnonymous()
	g.group("writers", false, map[string]auth.Level{"pypi": auth.Write})
	pw := g.user("wes", "writers")
	s, token := g.signInAs("wes", pw)
	form := url.Values{"csrf": {token}, "do": {"purge-matching"}, "from": {"objects"}, "repo": {"pypi"}}
	body := wantPage(t, g.post(pathConfirm, s, form), http.StatusForbidden)
	if !strings.Contains(body, "delete") {
		t.Errorf("the refusal does not name the level needed:\n%s", body)
	}
	form.Set("step", "perform")
	wantPage(t, g.post(pathConfirm, s, form), http.StatusForbidden)
	if len(g.svc.purges) != 0 || len(g.svc.queries) != 0 {
		t.Errorf("a refused purge reached the service: purges %v, queries %v", g.svc.purges, g.svc.queries)
	}
	if r, ok := g.lastRecord(audit.ActionPurge); !ok || r.Result != "refused" || r.Actor != "wes" || r.Via != "ui" {
		t.Errorf("the refused purge's record: %+v", r)
	}
	// Invalidate is within write.
	form = url.Values{"csrf": {token}, "do": {"invalidate-matching"}, "from": {"objects"}, "repo": {"pypi"}, "step": {"perform"}}
	wantPage(t, g.post(pathConfirm, s, form), http.StatusOK)
}

// The step-1 operations go through authz from the UI: audited with via ui,
// the actor and the address (§8.2).
func TestPurgeFromTheUIIsAudited(t *testing.T) {
	g := newRig(t)
	s, token := g.signIn()
	w := g.post(pathConfirm, s, url.Values{"csrf": {token}, "do": {"purge-matching"}, "from": {"objects"}, "repo": {"tools"}, "step": {"perform"}})
	wantPage(t, w, http.StatusOK)
	r, ok := g.lastRecord(audit.ActionPurge)
	if !ok || r.Actor != "root" || r.Via != "ui" || r.IP != "192.0.2.7" || r.Target != "repo:tools" || r.Result != "ok" {
		t.Errorf("purge record %+v", r)
	}
}

// A purge that cannot be audited does not run (§8.4): the page is a 503 that
// names the audit log.
func TestPurgeRefusedWhenTheAuditLogIsDown(t *testing.T) {
	g := newRig(t)
	s, token := g.signIn()
	must(t, g.audit.Close())
	w := g.post(pathConfirm, s, url.Values{"csrf": {token}, "do": {"purge-matching"}, "from": {"objects"}, "repo": {"tools"}, "step": {"perform"}})
	body := wantPage(t, w, http.StatusServiceUnavailable)
	if !strings.Contains(body, "audit log") {
		t.Errorf("the 503 does not name the audit log:\n%s", body)
	}
	if len(g.svc.purges) != 0 {
		t.Error("the purge ran without its record")
	}
	// The cleanup too.
	wantPage(t, g.post(pathCleanup, s, url.Values{"csrf": {token}}), http.StatusServiceUnavailable)
	if len(g.svc.cleanups) != 0 {
		t.Error("the cleanup ran without its record")
	}
}

// A search answers from the repos the caller can read; the events and the
// guides show only those repos (§6.5's rule, applied to the UI's pages).
func TestContentPagesShowOnlyReadableRepos(t *testing.T) {
	g := newRig(t)
	g.closeAnonymous()
	g.group("readers", false, map[string]auth.Level{"tools": auth.Read})
	pw := g.user("rita", "readers")
	s, _ := g.signInAs("rita", pw)
	body := wantPage(t, g.get("/_admin/search?q=o", s), http.StatusOK)
	if !strings.Contains(body, "bin/tool-1.0") || strings.Contains(body, "numpy") {
		t.Errorf("the search shows a repo rita cannot read:\n%s", body)
	}
	body = wantPage(t, g.get("/_admin/events", s), http.StatusOK)
	if strings.Contains(body, "pypi.org") || strings.Contains(body, "docker.io") || strings.Contains(body, "the breaker opened") {
		t.Errorf("the events page shows repos rita cannot read:\n%s", body)
	}
	if !strings.Contains(body, "the index was rebuilt") {
		t.Errorf("an instance event is missing:\n%s", body)
	}
	body = wantPage(t, g.get("/_admin/guides", s), http.StatusOK)
	if !strings.Contains(body, `href="/_guides/tools/curl"`) || strings.Contains(body, "/_guides/pypi/") {
		t.Errorf("the guides page shows repos rita cannot read:\n%s", body)
	}
}
