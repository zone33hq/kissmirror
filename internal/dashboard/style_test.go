package dashboard

import (
	"strings"
	"testing"
)

// The two policies differ in form-action alone: the signed-in pages and the
// login page post their forms to this instance, and the public page posts
// nothing anywhere (step-3 spec §5).
func TestTheTwoPoliciesDifferInFormActionAlone(t *testing.T) {
	if !strings.Contains(CSP, "form-action 'none'") || !strings.Contains(CSPForms, "form-action 'self'") {
		t.Fatalf("CSP %q, CSPForms %q", CSP, CSPForms)
	}
	if strings.Replace(CSPForms, "form-action 'self'", "form-action 'none'", 1) != CSP {
		t.Errorf("the policies differ beyond form-action:\n%s\n%s", CSP, CSPForms)
	}
	for _, want := range []string{"default-src 'none'", "frame-ancestors 'none'", "base-uri 'none'"} {
		if !strings.Contains(CSPForms, want) {
			t.Errorf("CSPForms lacks %q", want)
		}
	}
}

// The stylesheet is shared with the admin UI, so it carries the same
// promise as the page: nothing fetched from anywhere, and both themes.
func TestTheStylesheetFetchesNothing(t *testing.T) {
	for _, bad := range []string{"@import", "url(", "</style"} {
		if strings.Contains(strings.ToLower(CSS), bad) {
			t.Errorf("the stylesheet contains %q", bad)
		}
	}
	for _, want := range []string{"prefers-color-scheme: dark", "nav.topbar"} {
		if !strings.Contains(CSS, want) {
			t.Errorf("the stylesheet lacks %q", want)
		}
	}
}

// The list of built-in repos keeps the leading spaces of "  npm:", which
// takes white-space: pre; the rule is scoped to that list, since the admin
// UI draws from this sheet and its inline <code> in a paragraph must still
// wrap on a phone.
func TestPreformattedCodeIsScopedToTheList(t *testing.T) {
	for _, line := range strings.Split(CSS, "\n") {
		if strings.Contains(line, "white-space: pre;") && !strings.HasPrefix(line, "details.available code ") {
			t.Errorf("white-space: pre outside the list of built-in repos: %s", line)
		}
		if strings.HasPrefix(line, "code ") || strings.HasPrefix(line, "code,") {
			t.Errorf("a rule for every <code>: %s", line)
		}
	}
	if !strings.Contains(CSS, "details.available code {") {
		t.Error("the list's code has no rule")
	}
}

func TestOperatorNav(t *testing.T) {
	var names []string
	for _, l := range OperatorNav() {
		if !strings.HasPrefix(l.URL, "/_admin/") {
			t.Errorf("%s links outside the admin UI: %s", l.Name, l.URL)
		}
		names = append(names, l.Name)
	}
	// The order of the step-3 spec §5's top bar; sign out is a form, not a link.
	if got := strings.Join(names, ","); got != "objects,search,blobs,events,cleanup,configuration,guides" {
		t.Errorf("top bar %s", got)
	}
	// A caller may not change the list for everyone else.
	OperatorNav()[0].URL = "/elsewhere"
	if OperatorNav()[0].URL == "/elsewhere" {
		t.Error("OperatorNav returns a shared slice")
	}
}

func TestExportedFormatters(t *testing.T) {
	if HumanBytes(3<<30) != "3.0 GiB" || Count(1234567) != "1 234 567" {
		t.Errorf("HumanBytes %q, Count %q", HumanBytes(3<<30), Count(1234567))
	}
}
