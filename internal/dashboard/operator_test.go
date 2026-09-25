package dashboard

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// fakeOperator is the admin UI as the dashboard sees it: one answer for
// every request, and the token its forms carry.
type fakeOperator struct {
	signedIn bool
	token    string
}

func (f fakeOperator) SignedIn(r *http.Request) bool    { return f.signedIn }
func (f fakeOperator) FormToken(r *http.Request) string { return f.token }

// operatorOnly implements Operator without FormTokens.
type operatorOnly struct{ signedIn bool }

func (o operatorOnly) SignedIn(r *http.Request) bool { return o.signedIn }

// Without an admin UI the page is step 1's: no sign-in link, no form, and
// the policy that allows no form (step-3 spec §4, acceptance 1).
func TestPageWithoutAnAdminUI(t *testing.T) {
	deps, _ := testDeps(t)
	w := render(t, deps)
	body := w.Body.String()
	for _, bad := range []string{"Sign in", "/_admin/", "<form", "topbar\""} {
		if strings.Contains(body, bad) {
			t.Errorf("the page without an admin UI contains %q", bad)
		}
	}
	if csp := w.Header().Get("Content-Security-Policy"); csp != CSP {
		t.Errorf("content security policy %q, want %q", csp, CSP)
	}
}

// Signed out, the page is step 1's plus a "Sign in" link (step-3 spec §5).
func TestPageSignedOut(t *testing.T) {
	deps, _ := testDeps(t)
	deps.Operator = fakeOperator{}
	w := render(t, deps)
	body := w.Body.String()
	if !strings.Contains(body, `href="`+LoginPath+`">Sign in</a>`) {
		t.Errorf("the signed-out page has no sign-in link:\n%s", body)
	}
	for _, bad := range []string{"<form", "/_admin/objects", LogoutPath, `class="topbar"`} {
		if strings.Contains(body, bad) {
			t.Errorf("the signed-out page contains %q", bad)
		}
	}
	if csp := w.Header().Get("Content-Security-Policy"); csp != CSP {
		t.Errorf("content security policy %q, want %q", csp, CSP)
	}
}

// Signed in, the same page grows the top bar and, per repo, links to its
// objects and its guides; its forms post to this instance, which the
// policy now allows (step-3 spec §5).
func TestPageSignedIn(t *testing.T) {
	deps, _ := testDeps(t)
	deps.Operator = fakeOperator{signedIn: true, token: "tok-123"}
	w := render(t, deps)
	body := w.Body.String()
	if csp := w.Header().Get("Content-Security-Policy"); csp != CSPForms {
		t.Errorf("content security policy %q, want %q", csp, CSPForms)
	}
	for _, l := range OperatorNav() {
		if !strings.Contains(body, `href="`+l.URL+`"`) {
			t.Errorf("the top bar has no link to %s", l.URL)
		}
	}
	for _, want := range []string{
		`<form method="post" action="` + LogoutPath + `">`,
		`<input type="hidden" name="` + TokenField + `" value="tok-123">`,
		`href="/_admin/objects?repo=pypi"`, `href="/_admin/objects?repo=tools"`,
		`href="/_admin/guides#repo-pypi"`, `href="/_admin/guides#repo-tools"`,
		"4 211", // the figures stay, linked to the objects page
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the signed-in page does not contain %q", want)
		}
	}
	if strings.Contains(body, "Sign in") {
		t.Error("the signed-in page offers to sign in")
	}
	// Still no script and nothing external, signed in or not.
	for _, bad := range []string{"<script", "javascript:", "url("} {
		if strings.Contains(strings.ToLower(body), bad) {
			t.Errorf("the signed-in page contains %q", bad)
		}
	}
	// The same figures as the public page: the signed-in page adds actions,
	// not numbers (step-3 spec §5).
	if !strings.Contains(body, "numpy") || !strings.Contains(body, "the breaker opened") {
		t.Error("the signed-in page lost the figures")
	}
}

// A repo name reaches a URL: it is escaped there as anywhere else.
func TestPageSignedInEscapesTheRepoInLinks(t *testing.T) {
	deps, _ := testDeps(t)
	deps.Config.Repos[1].Name = "a&b"
	deps.Operator = fakeOperator{signedIn: true, token: "t"}
	body := render(t, deps).Body.String()
	if !strings.Contains(body, `href="/_admin/objects?repo=a%26b"`) {
		t.Errorf("the repo is not escaped in its objects link")
	}
}

// When the operator hands out form tokens, the token decides: one lookup,
// so that "signed in" and "the token" cannot disagree about a session that
// expired in between.
func TestPageSignedInTakesTheTokenAsTheAnswer(t *testing.T) {
	deps, _ := testDeps(t)
	deps.Operator = fakeOperator{signedIn: true, token: ""}
	if body := render(t, deps).Body.String(); strings.Contains(body, LogoutPath) || !strings.Contains(body, "Sign in") {
		t.Error("a session without a token rendered the signed-in page")
	}
	// An operator without tokens is asked the plain question.
	deps.Operator = operatorOnly{signedIn: true}
	if body := render(t, deps).Body.String(); !strings.Contains(body, LogoutPath) {
		t.Error("an operator without tokens is never signed in")
	}
}

func TestPageSignedInHead(t *testing.T) {
	deps, _ := testDeps(t)
	deps.Operator = fakeOperator{signedIn: true, token: "t"}
	w := httptest.NewRecorder()
	Handler(deps).ServeHTTP(w, httptest.NewRequest(http.MethodHead, "/", nil))
	if w.Code != http.StatusOK || w.Body.Len() != 0 || w.Header().Get("Content-Security-Policy") != CSPForms {
		t.Errorf("HEAD signed in: status %d, %d bytes, CSP %q", w.Code, w.Body.Len(), w.Header().Get("Content-Security-Policy"))
	}
}

// Without an admin UI the page keeps step 2's lines, not only its markup
// (step-3 spec §10, acceptance 1): the blocks this step added leave no line
// behind where they show nothing. The places the step touched are counted:
// one blank line between <main> and the header; the header's heading and
// its two badge slots; each repo head's name and its four badge slots.
// Signed out, the sign-in link joins a line rather than adding one.
func TestPageWithoutAnAdminUIKeepsStepTwosLines(t *testing.T) {
	for _, tc := range []struct {
		name     string
		operator Operator
	}{
		{"no admin UI", nil},
		{"signed out", fakeOperator{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			deps, _ := testDeps(t)
			deps.Operator = tc.operator
			lines := strings.Split(render(t, deps).Body.String(), "\n")
			if got := between(lines, "<main>", "<header>"); len(got) != 1 || strings.TrimSpace(got[0]) != "" {
				t.Errorf("between <main> and <header>: %q, want one blank line", got)
			}
			if got := between(lines, "  <h1>", "</header>"); len(got) != 2 {
				t.Errorf("the header's lines after its heading: %q, want the two badge slots", got)
			}
			heads := 0
			for i, l := range lines {
				if !strings.HasPrefix(l, "    <h2>") {
					continue
				}
				heads++
				if got := between(lines[i:], "    <h2>", "  </div>"); len(got) != 4 {
					t.Errorf("repo head %s: lines %q, want the four badge slots", l, got)
				}
			}
			if heads == 0 {
				t.Fatal("no repo head on the page")
			}
		})
	}
}

// between is the lines after the first line that starts with from, up to the
// first line after it that starts with to, both excluded; nil when either
// is missing.
func between(lines []string, from, to string) []string {
	for i, l := range lines {
		if !strings.HasPrefix(l, from) {
			continue
		}
		for j := i + 1; j < len(lines); j++ {
			if strings.HasPrefix(lines[j], to) {
				return lines[i+1 : j]
			}
		}
		return nil
	}
	return nil
}
