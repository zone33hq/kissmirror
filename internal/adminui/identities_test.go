package adminui

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/audit"
	"github.com/jonhicks/kissmirror/internal/auth"
	"github.com/jonhicks/kissmirror/internal/authz"
)

// form is a POST form with the session's token.
func form(token string, kv ...string) url.Values {
	f := url.Values{"csrf": {token}}
	for i := 0; i+1 < len(kv); i += 2 {
		f.Add(kv[i], kv[i+1])
	}
	return f
}

// wantRedirect checks a 303 to a location.
func wantRedirect(t *testing.T, w interface {
	Result() *http.Response
}, location string) {
	t.Helper()
	res := w.Result()
	if res.StatusCode != http.StatusSeeOther || res.Header.Get("Location") != location {
		t.Fatalf("status %d, location %q; want 303 to %q", res.StatusCode, res.Header.Get("Location"), location)
	}
}

// The Users page lists the users and creates one with a one-time password,
// which must be changed at the first sign-in (auth spec §7.2).
func TestCreateAUser(t *testing.T) {
	g := newRig(t)
	g.group("readers", false, map[string]auth.Level{"pypi": auth.Read})
	s, token := g.signIn()
	body := wantPage(t, g.get(pathUsers, s), http.StatusOK)
	if !strings.Contains(body, `value="readers"`) || strings.Contains(body, `name="group" value="anonymous"`) {
		t.Errorf("the create form's groups:\n%s", body)
	}
	w := g.post(pathUsers, s, form(token, "do", "create", "name", "bob", "password", "bobs-one-time-password", "group", "readers"))
	wantRedirect(t, w, pathUsers+"/bob?done=created")
	u, ok := g.az.Snapshot().User("bob")
	if !ok || !u.MustChange || !slices.Equal(u.Groups, []string{"readers"}) {
		t.Fatalf("bob: %+v", u)
	}
	r, _ := g.lastRecord(audit.ActionUserCreate)
	if r.Actor != "root" || r.Via != "ui" || r.Target != "user:bob" || r.Result != "ok" {
		t.Errorf("user.create record %+v", r)
	}
	body = wantPage(t, g.get(pathUsers+"/bob?done=created", s), http.StatusOK)
	if !strings.Contains(body, "Created.") || !strings.Contains(body, "must change") {
		t.Errorf("bob's page after creation:\n%s", body)
	}
	body = wantPage(t, g.get(pathUsers, s), http.StatusOK)
	if !strings.Contains(body, `href="/_admin/users/bob"`) {
		t.Errorf("the list does not link bob:\n%s", body)
	}
	// Bob's first sign-in leads to the password page.
	w = g.post("/_admin/login", nil, url.Values{"name": {"bob"}, "password": {"bobs-one-time-password"}})
	wantRedirect(t, w, pathAccount)
}

// A form authz refuses as invalid comes back with the sentence and the form
// (auth spec §7.2's errors), and nothing is created.
func TestCreateAUserInvalid(t *testing.T) {
	g := newRig(t)
	s, token := g.signIn()
	for _, tc := range []struct{ name, password, want string }{
		{"Bob!", "a-long-enough-password", "is not a valid name"},
		{"root", "a-long-enough-password", "is not a valid name"},
		{"bob", "short", "12 to 256 characters"},
	} {
		body := wantPage(t, g.post(pathUsers, s, form(token, "do", "create", "name", tc.name, "password", tc.password)), http.StatusBadRequest)
		if !strings.Contains(body, tc.want) || !strings.Contains(body, `name="password"`) {
			t.Errorf("%s: the page does not say %q with the form:\n%s", tc.name, tc.want, body)
		}
	}
	if len(g.az.Snapshot().Users()) != 0 {
		t.Error("an invalid form created a user")
	}
}

// One user's page: disable, enable, reset the password, set the groups,
// delete after a confirmation (§7.2).
func TestUserPageActions(t *testing.T) {
	g := newRig(t)
	g.group("readers", false, map[string]auth.Level{"pypi": auth.Read})
	g.user("bob")
	// Another admin, so that bob, made one below, is not the last (§4.2).
	g.user("ada", auth.AdminsGroup)
	s, token := g.signIn()
	page := pathUsers + "/bob"
	body := wantPage(t, g.get(page, s), http.StatusOK)
	for _, want := range []string{"bob", `value="disable"`, `value="reset"`, `value="groups"`, `value="delete"`, `value="token-create"`} {
		if !strings.Contains(body, want) {
			t.Errorf("bob's page has no %s", want)
		}
	}
	snap := func() auth.User { u, _ := g.az.Snapshot().User("bob"); return u }
	wantRedirect(t, g.post(page, s, form(token, "do", "disable")), page+"?done=disabled")
	if !snap().Disabled {
		t.Error("bob is not disabled")
	}
	if body := wantPage(t, g.get(pathUsers, s), http.StatusOK); !strings.Contains(body, "disabled") {
		t.Error("the list does not say bob is disabled")
	}
	wantRedirect(t, g.post(page, s, form(token, "do", "enable")), page+"?done=enabled")
	if snap().Disabled {
		t.Error("bob is still disabled")
	}
	wantRedirect(t, g.post(page, s, form(token, "do", "reset", "password", "bobs-new-one-time")), page+"?done=reset")
	if !snap().MustChange {
		t.Error("a reset does not make bob change his password")
	}
	if r, _ := g.lastRecord(audit.ActionPasswordReset); r.Target != "user:bob" || r.Actor != "root" {
		t.Errorf("password.reset record %+v", r)
	}
	wantRedirect(t, g.post(page, s, form(token, "do", "groups", "group", "readers", "group", auth.AdminsGroup)), page+"?done=saved")
	if got := snap().Groups; !slices.Contains(got, "readers") || !slices.Contains(got, auth.AdminsGroup) {
		t.Errorf("bob's groups %v", got)
	}
	// Delete asks first, and changes nothing until confirmed.
	body = wantPage(t, g.post(page, s, form(token, "do", "delete")), http.StatusOK)
	if !strings.Contains(body, "Confirm") || !strings.Contains(body, `name="step" value="perform"`) {
		t.Fatalf("the delete confirmation:\n%s", body)
	}
	if _, ok := g.az.Snapshot().User("bob"); !ok {
		t.Fatal("bob was deleted before the confirmation")
	}
	wantRedirect(t, g.post(page, s, form(token, "do", "delete", "step", "perform")), pathUsers+"?done=deleted")
	if _, ok := g.az.Snapshot().User("bob"); ok {
		t.Fatal("bob was not deleted")
	}
	wantPage(t, g.get(page, s), http.StatusNotFound)
	wantPage(t, g.post(page, s, form(token, "do", "disable")), http.StatusNotFound)
}

// The guards of §4.2 come back as a 403 with authz's sentence: an admin
// cannot disable or delete themself, nor take the admin right from
// themself.
func TestSelfGuards(t *testing.T) {
	g := newRig(t)
	pw := g.user("ada", auth.AdminsGroup)
	g.user("ben", auth.AdminsGroup)
	s, token := g.signInAs("ada", pw)
	page := pathUsers + "/ada"
	body := wantPage(t, g.post(page, s, form(token, "do", "disable")), http.StatusForbidden)
	if !strings.Contains(body, "You cannot disable or delete your own account") {
		t.Errorf("self-disable:\n%s", body)
	}
	body = wantPage(t, g.post(page, s, form(token, "do", "groups")), http.StatusForbidden)
	if !strings.Contains(body, "admin right from yourself") {
		t.Errorf("self-demotion:\n%s", body)
	}
	wantPage(t, g.post(page, s, form(token, "do", "delete", "step", "perform")), http.StatusForbidden)
	if u, _ := g.az.Snapshot().User("ada"); u.Disabled || !slices.Contains(u.Groups, auth.AdminsGroup) {
		t.Errorf("a guard let a change through: %+v", u)
	}
	if r, _ := g.lastRecord(audit.ActionUserDelete); r.Result != "refused" {
		t.Errorf("the refusal is not audited: %+v", r)
	}
}

// A change whose record cannot be written is undone and refused with a 503
// naming the audit log (auth spec §8.4).
func TestIdentityChangeRefusedWhenTheAuditLogIsDown(t *testing.T) {
	g := newRig(t)
	s, token := g.signIn()
	must(t, g.audit.Close())
	body := wantPage(t, g.post(pathUsers, s, form(token, "do", "create", "name", "bob", "password", "bobs-one-time-password")), http.StatusServiceUnavailable)
	if !strings.Contains(body, "audit log") {
		t.Errorf("the 503 does not name the audit log:\n%s", body)
	}
	if _, ok := g.az.Snapshot().User("bob"); ok {
		t.Error("the change stayed without its record")
	}
}

// The service accounts: create with a description, an owner and groups; edit
// them; disable; tokens; delete (§7.2).
func TestServiceAccountPages(t *testing.T) {
	g := newRig(t)
	g.group("readers", false, map[string]auth.Level{"pypi": auth.Read})
	g.user("alice")
	s, token := g.signIn()
	body := wantPage(t, g.get(pathServiceAccounts, s), http.StatusOK)
	if !strings.Contains(body, `<option value="alice">`) {
		t.Errorf("the owner choice does not offer alice:\n%s", body)
	}
	w := g.post(pathServiceAccounts, s, form(token, "do", "create", "name", "ci-build", "description", "GitLab runners", "owner", "alice", "group", "readers"))
	page := pathServiceAccounts + "/ci-build"
	wantRedirect(t, w, page+"?done=created")
	sa := func() auth.ServiceAccount { a, _ := g.az.Snapshot().ServiceAccount("ci-build"); return a }
	if a := sa(); a.Description != "GitLab runners" || a.Owner != "alice" || !slices.Equal(a.Groups, []string{"readers"}) {
		t.Fatalf("ci-build %+v", a)
	}
	body = wantPage(t, g.get(pathServiceAccounts, s), http.StatusOK)
	for _, want := range []string{`href="/_admin/service-accounts/ci-build"`, "GitLab runners", "alice"} {
		if !strings.Contains(body, want) {
			t.Errorf("the list has no %s", want)
		}
	}
	wantRedirect(t, g.post(page, s, form(token, "do", "update", "description", "all runners", "owner", "")), page+"?done=saved")
	if a := sa(); a.Description != "all runners" || a.Owner != "" {
		t.Errorf("after the update %+v", a)
	}
	wantRedirect(t, g.post(page, s, form(token, "do", "groups")), page+"?done=saved")
	if a := sa(); len(a.Groups) != 0 {
		t.Errorf("groups %v", a.Groups)
	}
	wantRedirect(t, g.post(page, s, form(token, "do", "disable")), page+"?done=disabled")
	if !sa().Disabled {
		t.Error("not disabled")
	}
	wantRedirect(t, g.post(page, s, form(token, "do", "enable")), page+"?done=enabled")
	body = wantPage(t, g.post(page, s, form(token, "do", "token-create", "name", "runner 1", "days", "30")), http.StatusOK)
	if !strings.Contains(body, "km_ci-build_") {
		t.Fatalf("no secret on the creation page:\n%s", body)
	}
	body = wantPage(t, g.get(page, s), http.StatusOK)
	if !strings.Contains(body, "runner 1") || !strings.Contains(body, `value="token-revoke"`) {
		t.Errorf("the token is not listed with a revoke button:\n%s", body)
	}
	wantPage(t, g.post(page, s, form(token, "do", "delete")), http.StatusOK)
	wantRedirect(t, g.post(page, s, form(token, "do", "delete", "step", "perform")), pathServiceAccounts+"?done=deleted")
	if _, ok := g.az.Snapshot().ServiceAccount("ci-build"); ok {
		t.Error("not deleted")
	}
	if r, _ := g.lastRecord(audit.ActionSADelete); r.Result != "ok" || r.Via != "ui" {
		t.Errorf("sa.delete record %+v", r)
	}
}

// The groups: grants as a table of repos against levels, '*' and the
// configured repos, dormant grants flagged; the admin flag; the members;
// delete for all but the built-in ones (§4.2, §7.2).
func TestGroupPages(t *testing.T) {
	g := newRig(t)
	g.user("alice")
	s, token := g.signIn()
	wantRedirect(t, g.post(pathGroups, s, form(token, "do", "create", "name", "devs", "description", "the developers")), pathGroups+"/devs?done=created")
	page := pathGroups + "/devs"
	// A grant on a repo the configuration no longer lists is kept, and shown
	// as an unknown repo.
	must(t, g.az.Grant(context.Background(), rootCaller, "devs", "gone", auth.Read))
	body := wantPage(t, g.get(page, s), http.StatusOK)
	for _, want := range []string{`name="grant:*"`, `name="grant:pypi"`, `name="grant:tools"`, `name="grant:gone"`, "unknown repo", `name="do" value="delete"`, `name="member" value="alice"`, "the developers"} {
		if !strings.Contains(body, want) {
			t.Errorf("the group page has no %s", want)
		}
	}
	w := g.post(page, s, form(token, "do", "grants", "grant:*", "none", "grant:pypi", "write", "grant:tools", "read", "grant:gone", "none"))
	wantRedirect(t, w, page+"?done=saved")
	grp, _ := g.az.Snapshot().Group("devs")
	if len(grp.Grants) != 2 || grp.Grants["pypi"] != auth.Write || grp.Grants["tools"] != auth.Read {
		t.Errorf("grants %v", grp.Grants)
	}
	wantRedirect(t, g.post(page, s, form(token, "do", "admin", "admin", "on")), page+"?done=saved")
	if grp, _ := g.az.Snapshot().Group("devs"); !grp.Admin {
		t.Error("the admin flag was not set")
	}
	wantRedirect(t, g.post(page, s, form(token, "do", "admin")), page+"?done=saved")
	if grp, _ := g.az.Snapshot().Group("devs"); grp.Admin {
		t.Error("the admin flag was not cleared")
	}
	wantRedirect(t, g.post(page, s, form(token, "do", "members", "member", "alice")), page+"?done=saved")
	if u, _ := g.az.Snapshot().User("alice"); !slices.Contains(u.Groups, "devs") {
		t.Errorf("alice's groups %v", u.Groups)
	}
	body = wantPage(t, g.get(pathGroups, s), http.StatusOK)
	if !strings.Contains(body, `href="/_admin/groups/devs"`) || !strings.Contains(body, `href="/_admin/groups/anonymous"`) {
		t.Errorf("the groups list:\n%s", body)
	}
	wantRedirect(t, g.post(page, s, form(token, "do", "delete", "step", "perform")), pathGroups+"?done=deleted")
	if u, _ := g.az.Snapshot().User("alice"); slices.Contains(u.Groups, "devs") {
		t.Error("the deleted group is still alice's")
	}
}

// The anonymous group is editable within its limits: read grants only, no
// admin flag, no members, never deleted (§4.2).
func TestAnonymousGroupPage(t *testing.T) {
	g := newRig(t)
	s, token := g.signIn()
	page := pathGroups + "/" + auth.AnonymousGroup
	body := wantPage(t, g.get(page, s), http.StatusOK)
	if strings.Contains(body, `<option value="write"`) || strings.Contains(body, `value="admin"`) ||
		strings.Contains(body, `value="members"`) || strings.Contains(body, `name="do" value="delete"`) {
		t.Errorf("the anonymous group's page offers more than its limits:\n%s", body)
	}
	// A forged level is refused by the store's rule, with its sentence.
	body = wantPage(t, g.post(page, s, form(token, "do", "grants", "grant:pypi", "write")), http.StatusBadRequest)
	if !strings.Contains(body, "read") {
		t.Errorf("the refusal:\n%s", body)
	}
	// Closing it is one form.
	wantRedirect(t, g.post(page, s, form(token, "do", "grants", "grant:*", "none", "grant:pypi", "read")), page+"?done=saved")
	grp, _ := g.az.Snapshot().Group(auth.AnonymousGroup)
	if len(grp.Grants) != 1 || grp.Grants["pypi"] != auth.Read {
		t.Errorf("anonymous grants %v", grp.Grants)
	}
	wantPage(t, g.post(page, s, form(token, "do", "delete", "step", "perform")), http.StatusBadRequest)
	body = wantPage(t, g.get(pathGroups+"/"+auth.AdminsGroup, s), http.StatusOK)
	if strings.Contains(body, `name="do" value="delete"`) {
		t.Error("the admins group offers a delete")
	}
}

// Every new form needs the session's token; without it nothing changes
// (step-3 §6, auth spec §12.1).
func TestIdentityFormsNeedTheToken(t *testing.T) {
	g := newRig(t)
	g.user("bob")
	s, _ := g.signIn()
	before := len(g.records())
	for _, p := range []struct {
		path string
		form url.Values
	}{
		{pathUsers, url.Values{"do": {"create"}, "name": {"eve"}, "password": {"eves-one-time-password"}}},
		{pathUsers + "/bob", url.Values{"do": {"disable"}}},
		{pathServiceAccounts, url.Values{"do": {"create"}, "name": {"ci"}}},
		{pathGroups, url.Values{"do": {"create"}, "name": {"devs"}}},
		{pathGroups + "/anonymous", url.Values{"do": {"grants"}, "grant:*": {"none"}}},
		{pathTokens, url.Values{"do": {"revoke"}, "id": {"000000000000"}}},
		{pathAccount, url.Values{"do": {"token-create"}, "name": {"x"}}},
	} {
		for _, token := range []string{"", "forged"} {
			f := p.form
			f.Set("csrf", token)
			wantPage(t, g.post(p.path, s, f), http.StatusForbidden)
		}
	}
	if n := len(g.records()); n != before {
		t.Errorf("a form without its token was recorded (%d records, %d before)", n, before)
	}
	if u, _ := g.az.Snapshot().User("bob"); u.Disabled {
		t.Error("bob was disabled by a form without its token")
	}
}

// A record's page for a name that does not exist is a 404 with the top bar;
// an unknown action is a 400.
func TestUnknownRecords(t *testing.T) {
	g := newRig(t)
	s, token := g.signIn()
	for _, p := range []string{pathUsers + "/nobody", pathServiceAccounts + "/nobody", pathGroups + "/nobody", pathUsers + "/..", pathUsers + "/a/b"} {
		body := wantPage(t, g.get(p, s), http.StatusNotFound)
		if !strings.Contains(body, `action="/_admin/logout"`) {
			t.Errorf("GET %s: no top bar", p)
		}
	}
	g.user("bob")
	wantPage(t, g.post(pathUsers+"/bob", s, form(token, "do", "explode")), http.StatusBadRequest)
}

// Every POST form of the pages of §7.2 carries the session's token (the
// step-3 rule), the partials' forms included.
func TestEveryNewFormCarriesTheToken(t *testing.T) {
	g := newRig(t)
	g.user("bob")
	must(t, g.az.CreateServiceAccount(context.Background(), rootCaller, "ci", "", "", nil))
	for _, owner := range []string{"bob", "ci"} {
		_, _, err := g.az.CreateToken(context.Background(), rootCaller, owner, authz.TokenSpec{Name: "t"})
		must(t, err)
	}
	s, token := g.signIn()
	for _, p := range []string{pathAccount, pathUsers, pathUsers + "/bob", pathServiceAccounts, pathServiceAccounts + "/ci",
		pathGroups, pathGroups + "/admins", pathGroups + "/anonymous", pathTokens, pathAccess + "?target=bob", pathAudit} {
		body := wantPage(t, g.get(p, s), http.StatusOK)
		forms := strings.Count(body, `method="post"`)
		if n := strings.Count(body, `name="csrf" value="`+token+`"`); n != forms {
			t.Errorf("GET %s: %d POST forms, %d carry the token", p, forms, n)
		}
	}
	// A user's own account page, with its tokens.
	pw := g.user("carl")
	_, _, err := g.az.CreateToken(context.Background(), rootCaller, "carl", authz.TokenSpec{Name: "t"})
	must(t, err)
	cs, ctoken := g.signInAs("carl", pw)
	body := wantPage(t, g.get(pathAccount, cs), http.StatusOK)
	if forms, n := strings.Count(body, `method="post"`), strings.Count(body, `name="csrf" value="`+ctoken+`"`); n != forms || forms < 4 {
		t.Errorf("carl's account: %d POST forms, %d carry the token", forms, n)
	}
}
