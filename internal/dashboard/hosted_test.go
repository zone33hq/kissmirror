package dashboard

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/zone33hq/kissmirror/internal/auth"
	"github.com/zone33hq/kissmirror/internal/config"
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

// The warning of Plan S ruling S48: while anonymous reads an oci repo of
// the main listener, a hosted oci repo pushed to through it is named, with
// the fix, to a viewer that reads it; one that does not read it is not
// told; the page follows the anonymous group's grants as they change, and
// a repo with a port of its own is never named.
func TestTheOpenProbeWarning(t *testing.T) {
	deps, secrets := authDeps(t)
	deps.Config.Repos = append(deps.Config.Repos,
		&config.Repo{Name: "docker", Format: config.FormatOCI, Upstreams: []*config.Upstream{{Name: "docker.io", URL: "https://registry-1.docker.io/"}}},
		&config.Repo{Name: "apps", Format: config.FormatOCI, Type: config.TypeHosted},
		&config.Repo{Name: "releases", Format: config.FormatOCI, Type: config.TypeHosted, Listen: "0.0.0.0:8083"},
	)
	src := deps.Source.(*fakeSource)
	for _, name := range []string{"docker", "apps", "releases"} {
		src.snap.Repos = append(src.snap.Repos, RepoFigures{Repo: name, Configured: true})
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
	// authDeps closed the instance: the probe asks, nothing to say.
	if body := page(secrets["ops"]); strings.Contains(body, "oci pushes") {
		t.Error("a warning on a closed instance")
	}
	if err := deps.Authz.Grant(context.Background(), rootCaller, auth.AnonymousGroup, "docker", auth.Read); err != nil {
		t.Fatal(err)
	}
	body := page(secrets["ops"])
	for _, want := range []string{"oci pushes", "anonymous may read the oci repo docker", "their pushes to apps fail (authentication required)", "give it a port of its own (listen:)"} {
		if !strings.Contains(body, want) {
			t.Errorf("the admin's page lacks %q", want)
		}
	}
	if strings.Contains(body, "releases fail") {
		t.Error("a repo with a port of its own is named")
	}
	if body := page(secrets["ci"]); strings.Contains(body, "oci pushes") {
		t.Error("a reader of pypi alone is told about apps")
	}
}
