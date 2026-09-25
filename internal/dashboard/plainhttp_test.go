package dashboard

import (
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/metrics"
)

// The plain-HTTP warning of step-3 spec §4 is an operator's finding: the
// signed-in page lists it with the other events, and the signed-out page
// carries no hint of it, while the events around it stay public as in step 1.
// /_status, a document for monitoring rather than a page, keeps it.
func TestPlainHTTPWarningIsForOperatorsOnly(t *testing.T) {
	deps, _ := testDeps(t)
	deps.Events = metrics.NewEvents()
	deps.Events.Add(metrics.Event{Level: "warn", Message: AdminUIPlainHTTP})
	deps.Events.Add(metrics.Event{Level: "warn", Repo: "tools", Upstream: "up", Message: "a public finding"})

	deps.Operator = fakeOperator{}
	if body := render(t, deps).Body.String(); strings.Contains(body, "plain HTTP") || !strings.Contains(body, "a public finding") {
		t.Errorf("the signed-out page:\n%s", body)
	}
	deps.Operator = fakeOperator{signedIn: true, token: "tok-123"}
	if body := render(t, deps).Body.String(); !strings.Contains(body, AdminUIPlainHTTP) || !strings.Contains(body, "a public finding") {
		t.Errorf("the signed-in page:\n%s", body)
	}
	if doc := Build(deps); len(doc.Events) != 2 || doc.Events[1].Message != AdminUIPlainHTTP {
		t.Errorf("/_status's events: %+v", doc.Events)
	}
}
