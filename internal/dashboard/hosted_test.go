package dashboard

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/config"
)

// The hosted repos' line (hosted spec §10): the document says each repo's
// type and hosted bytes, and the store's hosted bytes and repos, counted
// over the repos the viewer reads; the page says "not replicated" to a
// viewer that reads a hosted repo, and nothing to one that reads none.
func TestHostedReposAreNotReplicated(t *testing.T) {
	deps, secrets := authDeps(t)
	deps.Config.Repos[1].Type = config.TypeHosted // tools
	src := deps.Source.(*fakeSource)
	src.snap.HostedBytes = 5 << 30
	src.snap.Repos = append(src.snap.Repos, RepoFigures{Repo: "tools", Configured: true, Bytes: 5 << 30, HostedBytes: 5 << 30, Objects: 3})

	_, doc := statusOf(t, deps, secrets["ops"])
	if doc.Store.HostedBytes != 5<<30 || doc.Store.HostedRepos != 1 {
		t.Fatalf("admin's store %+v", doc.Store)
	}
	types := map[string]string{}
	for _, rd := range doc.Repos {
		types[rd.Name] = rd.Type
	}
	if types["tools"] != "hosted" || types["pypi"] != "proxy" {
		t.Errorf("types %v", types)
	}
	_, doc = statusOf(t, deps, secrets["ci"])
	if doc.Store.HostedBytes != 0 || doc.Store.HostedRepos != 0 {
		t.Errorf("a reader of pypi alone sees the hosted figures: %+v", doc.Store)
	}

	page := func(secret string) string {
		t.Helper()
		w := httptest.NewRecorder()
		Handler(deps).ServeHTTP(w, request(t, deps, "/", secret))
		if w.Code != http.StatusOK {
			t.Fatalf("page: %d", w.Code)
		}
		return w.Body.String()
	}
	if body := page(secrets["ops"]); !strings.Contains(body, "hosted repos on local disk: 5.0 GiB in 1 repo, not replicated") {
		t.Errorf("the admin's page has no hosted line:\n%s", body)
	}
	if body := page(secrets["ci"]); strings.Contains(body, "not replicated") {
		t.Error("a reader of pypi alone is told about the hosted repos")
	}
}
