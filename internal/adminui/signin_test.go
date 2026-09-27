package adminui

import (
	"context"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/audit"
	"github.com/jonhicks/kissmirror/internal/auth"
	"github.com/jonhicks/kissmirror/internal/authz"
	"github.com/jonhicks/kissmirror/internal/config"
)

// The sign-in form has a name and a password (auth spec §7.1). While no user
// exists, the name is filled in with root: the only account there is.
func TestLoginPageHasANameAndAPassword(t *testing.T) {
	g := newRig(t)
	body := wantPage(t, g.get("/_admin/login", nil), http.StatusOK)
	if n := strings.Count(body, "<input"); n != 2 || !strings.Contains(body, `type="password"`) {
		t.Errorf("the login form has %d inputs, want a name and a password:\n%s", n, body)
	}
	if !strings.Contains(body, `name="name" value="root"`) {
		t.Errorf("the name is not filled in with root while no user exists:\n%s", body)
	}
	g.user("alice")
	body = wantPage(t, g.get("/_admin/login", nil), http.StatusOK)
	if strings.Contains(body, `value="root"`) || !strings.Contains(body, `name="name" value=""`) {
		t.Errorf("the name is still filled in once a user exists:\n%s", body)
	}
}

// A user signs in with their own password, and the sign-in is audited with
// their name, the address and never the password (§8.2).
func TestUserSignsIn(t *testing.T) {
	g := newRig(t)
	pw := g.user("alice")
	s, _ := g.signInAs("alice", pw)
	if !g.ui.SignedIn(withCookie(s)) {
		t.Fatal("alice is not signed in")
	}
	c, ok := g.ui.Caller(withCookie(s))
	if !ok || !reflect.DeepEqual(c.Principal, auth.Principal{Name: "alice", Kind: auth.KindUser}) || c.Via != audit.ViaUI {
		t.Errorf("Caller = %+v, %v", c, ok)
	}
	r, ok := g.lastRecord(audit.ActionLogin)
	if !ok || r.Actor != "alice" || r.ActorKind != "user" || r.Via != "ui" || r.IP != "192.0.2.7" || r.Result != "ok" {
		t.Errorf("login record %+v", r)
	}
	if strings.Contains(g.logs.String(), pw) {
		t.Error("the password reached the log")
	}
	// The log line names who signed in.
	if !strings.Contains(g.logs.String(), "name=alice") {
		t.Errorf("the sign-in log line does not name alice:\n%s", g.logs.String())
	}
}

// A refusal says the same thing whatever was wrong: an unknown name, a wrong
// password, a disabled account (§7.1; the audit record says which).
func TestRefusedSignInsLookAlike(t *testing.T) {
	g := newRig(t)
	pw := g.user("alice")
	g.user("bob")
	must(t, g.az.DisableUser(context.Background(), rootCaller, "bob"))
	for _, form := range []url.Values{
		{"name": {"alice"}, "password": {"not-alices-password"}},
		{"name": {"nobody"}, "password": {pw}},
		{"name": {"bob"}, "password": {"bob-password-long"}},
		{"name": {"root"}, "password": {pw}},
		{"password": {testPassword}}, // no name is no account
	} {
		w := g.post("/_admin/login", nil, form)
		body := wantPage(t, w, http.StatusForbidden)
		if !strings.Contains(body, "The name or password was not accepted.") || sessionCookie(w) != nil {
			t.Errorf("%v: status %d, cookie %v:\n%s", form, w.Code, sessionCookie(w), body)
		}
		// The name tried is kept in the form; the password never is.
		if name := form.Get("name"); name != "" && !strings.Contains(body, `value="`+name+`"`) {
			t.Errorf("%v: the name tried is not kept in the form", form)
		}
		if strings.Contains(body, form.Get("password")) {
			t.Errorf("%v: the page repeats the password", form)
		}
	}
	r, _ := g.lastRecord(audit.ActionLogin)
	if r.Result != "failed" || r.Actor != "anonymous" {
		t.Errorf("the last refused sign-in's record: %+v", r)
	}
}

// A user created or reset by an admin must change their password: after
// signing in, the password page is the only page there is (§4.1, §7.1).
func TestMustChangeLeadsToThePasswordPageAndNothingElse(t *testing.T) {
	g := newRig(t)
	must(t, g.az.CreateUser(context.Background(), rootCaller, "carol", "one-time-password", nil))
	w := g.post("/_admin/login", nil, url.Values{"name": {"carol"}, "password": {"one-time-password"}})
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != pathAccount {
		t.Fatalf("sign-in with must_change: status %d, location %q", w.Code, w.Header().Get("Location"))
	}
	s := sessionCookie(w)
	for _, p := range []string{"/_admin/objects", "/_admin/events", "/_admin/guides", "/_admin/", "/_admin/login"} {
		if w := g.get(p, s); w.Code != http.StatusSeeOther || w.Header().Get("Location") != pathAccount {
			t.Errorf("GET %s with must_change: status %d, location %q", p, w.Code, w.Header().Get("Location"))
		}
	}
	// The dashboard does not see a session that may do nothing yet.
	if g.ui.SignedIn(withCookie(s)) || g.ui.FormToken(withCookie(s)) != "" || g.ui.NavLinks(withCookie(s)) != nil {
		t.Error("the dashboard sees a session that must change its password")
	}
	body := wantPage(t, g.get(pathAccount, s), http.StatusOK)
	token := tokenOf(body)
	if !strings.Contains(body, "must change") || strings.Contains(body, "token-create") {
		t.Errorf("the account page with must_change:\n%s", body)
	}
	// Only the top bar's own page is linked.
	if strings.Contains(body, `href="/_admin/objects"`) {
		t.Error("the top bar links the objects page before the password is changed")
	}
	// A POST elsewhere is sent back too, and does nothing.
	if w := g.post("/_admin/cleanup", s, url.Values{"csrf": {token}}); w.Code != http.StatusSeeOther || len(g.svc.cleanups) != 0 {
		t.Errorf("POST elsewhere with must_change: status %d, cleanups %v", w.Code, g.svc.cleanups)
	}
	w = g.post(pathAccount, s, url.Values{"csrf": {token}, "do": {"password"},
		"old": {"one-time-password"}, "new": {"carols-own-password"}, "repeat": {"carols-own-password"}})
	if w.Code != http.StatusSeeOther {
		t.Fatalf("the password change: status %d:\n%s", w.Code, w.Body.String())
	}
	// The change moves PasswordChangedAt, which ends every session begun
	// before it: this browser is given a new one.
	s2 := sessionCookie(w)
	if s2 == nil || s2.Value == s.Value {
		t.Fatal("the password change did not give this browser a new session")
	}
	wantPage(t, g.get("/_admin/objects", s2), http.StatusOK)
	if w := g.get("/_admin/objects", s); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/_admin/login" {
		t.Errorf("the session from before the change: status %d, location %q", w.Code, w.Header().Get("Location"))
	}
	if !g.ui.SignedIn(withCookie(s2)) {
		t.Error("the new session is not signed in for the dashboard")
	}
	if r, _ := g.lastRecord(audit.ActionPasswordChange); r.Actor != "carol" || r.Result != "ok" || r.Via != "ui" {
		t.Errorf("password.change record %+v", r)
	}
}

// Disabling a user or changing their password ends their other sessions, on
// the next click (§4.1, §7.1); so does deleting them.
func TestSessionsEndWhenTheUserChanges(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(g *rig)
	}{
		{"disabled", func(g *rig) { must(t, g.az.DisableUser(context.Background(), rootCaller, "alice")) }},
		{"deleted", func(g *rig) { must(t, g.az.DeleteUser(context.Background(), rootCaller, "alice")) }},
		{"password reset by an admin", func(g *rig) {
			must(t, g.az.SetUserPassword(context.Background(), rootCaller, "alice", "", "a-new-one-time-password"))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newRig(t)
			pw := g.user("alice")
			g.clock.advance(time.Second)
			s, _ := g.signInAs("alice", pw)
			wantPage(t, g.get("/_admin/events", s), http.StatusOK)
			g.clock.advance(time.Second)
			tc.change(g)
			if w := g.get("/_admin/events", s); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/_admin/login" {
				t.Errorf("after the change: status %d, location %q", w.Code, w.Header().Get("Location"))
			}
			if g.ui.SignedIn(withCookie(s)) {
				t.Error("the dashboard still sees the session")
			}
		})
	}
}

// A user changing their own password ends their other sessions, and keeps
// the one they changed it from.
func TestOwnPasswordChangeEndsTheOtherSessions(t *testing.T) {
	g := newRig(t)
	pw := g.user("alice")
	g.clock.advance(time.Second)
	here, token := g.signInAs("alice", pw)
	there, _ := g.signInAs("alice", pw)
	g.clock.advance(time.Second)
	w := g.post(pathAccount, here, url.Values{"csrf": {token}, "do": {"password"},
		"old": {pw}, "new": {"alices-next-password"}, "repeat": {"alices-next-password"}})
	if w.Code != http.StatusSeeOther {
		t.Fatalf("status %d:\n%s", w.Code, w.Body.String())
	}
	wantPage(t, g.get("/_admin/events", sessionCookie(w)), http.StatusOK)
	if w := g.get("/_admin/events", there); w.Code != http.StatusSeeOther {
		t.Errorf("the other session: status %d", w.Code)
	}
}

// The password form says what is wrong without losing the page: a wrong
// current password, a short one, two that differ (§7.2, errors → the form).
func TestPasswordChangeRefusals(t *testing.T) {
	g := newRig(t)
	pw := g.user("alice")
	s, token := g.signInAs("alice", pw)
	for _, tc := range []struct {
		form url.Values
		want string
	}{
		{url.Values{"old": {"wrong-password-here"}, "new": {"alices-next-password"}, "repeat": {"alices-next-password"}}, "current password is not right"},
		{url.Values{"old": {pw}, "new": {"short"}, "repeat": {"short"}}, "12 to 256 characters"},
		{url.Values{"old": {pw}, "new": {"alices-next-password"}, "repeat": {"alices-other-password"}}, "The two new passwords differ."},
	} {
		tc.form.Set("csrf", token)
		tc.form.Set("do", "password")
		body := wantPage(t, g.post(pathAccount, s, tc.form), http.StatusBadRequest)
		if !strings.Contains(body, tc.want) || !strings.Contains(body, `name="old"`) {
			t.Errorf("%v: the page does not say %q with the form:\n%s", tc.form, tc.want, body)
		}
	}
	// None of them changed anything: the password still works.
	g.signInAs("alice", pw)
}

// Root has no password to change here and no tokens: its account page says
// so (§4.1).
func TestRootAccountPage(t *testing.T) {
	g := newRig(t)
	s, _ := g.signIn()
	body := wantPage(t, g.get(pathAccount, s), http.StatusOK)
	if !strings.Contains(body, "password_file") || strings.Contains(body, `name="old"`) || strings.Contains(body, "token-create") {
		t.Errorf("root's account page:\n%s", body)
	}
}

// "No root and no user, no sign-in" (§10): the page says how to create the
// first user, and has no form to fill.
func TestNoRootAndNoUserNoSignIn(t *testing.T) {
	g := newRig(t, func(d *Deps) { d.Config.AdminUI = config.AdminUI{} })
	body := wantPage(t, g.get("/_admin/login", nil), http.StatusOK)
	if !strings.Contains(body, "kissmirror user create") || strings.Contains(body, "<input") {
		t.Errorf("the login page without root and without a user:\n%s", body)
	}
	if w := g.post("/_admin/login", nil, url.Values{"name": {"root"}, "password": {""}}); w.Code != http.StatusForbidden || sessionCookie(w) != nil {
		t.Errorf("a sign-in without root and without a user: status %d", w.Code)
	}
	if _, ok := g.lastRecord(audit.ActionLogin); ok {
		t.Error("a sign-in that could not succeed was checked and audited")
	}
	// A user created on the host can sign in; root still cannot.
	pw := g.user("alice")
	g.signInAs("alice", pw)
	if w := g.post("/_admin/login", nil, url.Values{"name": {"root"}, "password": {""}}); w.Code != http.StatusForbidden {
		t.Errorf("root without a password file: status %d", w.Code)
	}
}

// Without the authz service there is no UI: every path is 404, and no
// request is signed in.
func TestWithoutAuthzThereIsNoUI(t *testing.T) {
	g := newRig(t, func(d *Deps) { d.Authz = noAuthz })
	for _, p := range []string{"/_admin/login", "/_admin/", "/_admin/objects", "/_admin/account"} {
		if w := g.get(p, nil); w.Code != http.StatusNotFound {
			t.Errorf("GET %s without authz: status %d", p, w.Code)
		}
	}
	if g.ui.SignedIn(withCookie(&http.Cookie{Name: cookieName, Value: "x"})) {
		t.Error("signed in without a UI")
	}
}

// A sign-in that cannot be audited is refused (§8.4), with a page that names
// the audit log; it is not counted as a wrong password.
func TestSignInRefusedWhenTheAuditLogIsDown(t *testing.T) {
	g := newRig(t)
	must(t, g.audit.Close())
	w := g.post("/_admin/login", nil, url.Values{"name": {"root"}, "password": {testPassword}})
	body := wantPage(t, w, http.StatusServiceUnavailable)
	if !strings.Contains(body, "audit log") || sessionCookie(w) != nil {
		t.Errorf("a sign-in with the audit log down:\n%s", body)
	}
}

// Signing out is audited (§8.2).
func TestSignOutIsAudited(t *testing.T) {
	g := newRig(t)
	pw := g.user("alice")
	s, token := g.signInAs("alice", pw)
	if w := g.post("/_admin/logout", s, url.Values{"csrf": {token}}); w.Code != http.StatusSeeOther {
		t.Fatalf("status %d", w.Code)
	}
	if r, ok := g.lastRecord(audit.ActionLogout); !ok || r.Actor != "alice" || r.Via != "ui" {
		t.Errorf("logout record %+v", r)
	}
}

// fakeAuthenticator is the seam's other implementation: a directory, one day.
type fakeAuthenticator struct{ p auth.Principal }

func (f fakeAuthenticator) Login(_ context.Context, name, password, _ string) (auth.Principal, bool, error) {
	if name == f.p.Name && password == "from-the-directory" {
		return f.p, false, nil
	}
	return auth.Principal{}, false, authz.ErrInvalidCredentials
}

// Deps.Auth replaces the check of a sign-in: the seam of step 3, now for
// LDAP or OIDC (auth spec §3). The session's rights still come from authz.
func TestAnotherAuthenticator(t *testing.T) {
	g := newRig(t, func(d *Deps) { d.Auth = fakeAuthenticator{p: auth.Root} })
	if w := g.post("/_admin/login", nil, url.Values{"name": {"root"}, "password": {testPassword}}); w.Code != http.StatusForbidden {
		t.Errorf("the configured password still works with another authenticator: status %d", w.Code)
	}
	s, _ := g.signInAs("root", "from-the-directory")
	wantPage(t, g.get("/_admin/config", s), http.StatusOK)
}

// Caller and NavLinks are what the dashboard asks of a session (lane B's
// readable-repos filter and top bar).
func TestDashboardSeams(t *testing.T) {
	g := newRig(t)
	if _, ok := g.ui.Caller(withCookie(nil)); ok {
		t.Error("a request without a session has a caller")
	}
	if g.ui.NavLinks(withCookie(nil)) != nil {
		t.Error("a request without a session has a top bar")
	}
	g.closeAnonymous()
	g.group("readers", false, map[string]auth.Level{"pypi": auth.Read})
	pw := g.user("alice", "readers")
	s, _ := g.signInAs("alice", pw)
	var names []string
	for _, l := range g.ui.NavLinks(withCookie(s)) {
		names = append(names, l.Name)
	}
	if got := strings.Join(names, ","); got != "objects,search,events,guides,account" {
		t.Errorf("alice's top bar: %s", got)
	}
}
