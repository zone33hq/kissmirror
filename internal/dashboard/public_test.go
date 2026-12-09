package dashboard

import (
	"context"
	"net/http"
	"testing"

	"github.com/zone33hq/kissmirror/internal/auth"
	"github.com/zone33hq/kissmirror/internal/config"
)

// publicDeps is authDeps with `dashboard: public`.
func publicDeps(t *testing.T) (Deps, map[string]string) {
	t.Helper()
	deps, secrets := authDeps(t)
	deps.Config.Dashboard = config.DashboardPublic
	return deps, secrets
}

func principalOf(t *testing.T, deps Deps, secret string) auth.Principal {
	t.Helper()
	if secret == "" {
		return auth.Anonymous
	}
	p, err := deps.Authz.Authenticate(context.Background(), "Bearer "+secret, "10.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func filtered(t *testing.T, deps Deps, secret string, view View) (StatusDoc, bool) {
	t.Helper()
	return Filter(Build(deps), deps.Authz, principalOf(t, deps, secret), deps.now(), view)
}

func repoNamed(doc StatusDoc, name string) *RepoDoc {
	for i := range doc.Repos {
		if doc.Repos[i].Name == name {
			return &doc.Repos[i]
		}
	}
	return nil
}

func TestPublicFilterShowsEveryEligibleRepoToAnonymous(t *testing.T) {
	deps, _ := publicDeps(t)
	doc, ok := filtered(t, deps, "", ViewPublic)
	if !ok {
		t.Fatal("anonymous is refused the public view")
	}
	for _, name := range []string{"pypi", "tools"} {
		rd := repoNamed(doc, name)
		if rd == nil {
			t.Fatalf("%s missing from the public view: %+v", name, doc.Repos)
		}
		if !rd.Public || len(rd.TopPackages) != 0 {
			t.Errorf("%s: public %v, top %+v", name, rd.Public, rd.TopPackages)
		}
		for _, up := range rd.Upstreams {
			if up.LastError != "" || up.LastErrorAt != nil {
				t.Errorf("%s: upstream error shown: %+v", name, up)
			}
		}
	}
	if len(doc.Events) != 0 {
		t.Errorf("events shown to a public viewer: %+v", doc.Events)
	}
}

func TestPublicFilterGivesAReaderItsFullCard(t *testing.T) {
	deps, secrets := publicDeps(t)
	doc, ok := filtered(t, deps, secrets["ci"], ViewPublic)
	if !ok {
		t.Fatal("refused")
	}
	py, tools := repoNamed(doc, "pypi"), repoNamed(doc, "tools")
	if py == nil || py.Public || len(py.TopPackages) == 0 {
		t.Errorf("pypi should be ci's full card: %+v", py)
	}
	if tools == nil || !tools.Public {
		t.Errorf("tools should be a public card: %+v", tools)
	}
	for _, e := range doc.Events {
		if e.Repo == "tools" {
			t.Errorf("an event of a public card is shown: %+v", e)
		}
	}
}

func TestPublicFilterHidesTunnelHostedAndUnconfigured(t *testing.T) {
	deps, _ := publicDeps(t)
	doc := Build(deps)
	doc.Repos = append(doc.Repos,
		RepoDoc{Name: "gone", Format: config.FormatRaw},
		RepoDoc{Name: "pypi-was-hosted", Format: config.FormatPyPI, Configured: true, HostedBytes: 10})
	deps.Config.Repos = append(deps.Config.Repos,
		&config.Repo{Name: "pypi-was-hosted", Format: config.FormatPyPI},
		&config.Repo{Name: "uploads", Format: config.FormatRaw, Type: config.TypeHosted},
		&config.Repo{Name: "out", Format: config.FormatTunnel})
	doc.Repos = append(doc.Repos,
		RepoDoc{Name: "uploads", Format: config.FormatRaw, Configured: true},
		RepoDoc{Name: "out", Format: config.FormatTunnel, Configured: true})
	got, _ := Filter(doc, deps.Authz, auth.Anonymous, deps.now(), ViewPublic)
	for _, name := range []string{"gone", "pypi-was-hosted", "uploads", "out"} {
		if repoNamed(got, name) != nil {
			t.Errorf("%s is shown publicly", name)
		}
	}
}

func TestStandardViewUnchanged(t *testing.T) {
	deps, _ := publicDeps(t)
	if _, ok := filtered(t, deps, "", ViewStandard); ok {
		t.Error("the standard view lets anonymous see a closed instance")
	}
}

func TestPublicModeLeavesStatusAlone(t *testing.T) {
	deps, secrets := publicDeps(t)
	if w, _ := statusOf(t, deps, ""); w.Code == http.StatusOK {
		t.Errorf("/_status answers anonymous in public mode: %d", w.Code)
	}
	w, doc := statusOf(t, deps, secrets["ci"])
	if w.Code != http.StatusOK || len(doc.Repos) != 1 || doc.Repos[0].Name != "pypi" {
		t.Errorf("/_status for ci: %d %+v", w.Code, doc.Repos)
	}
}

func TestPublicFilterWithAnonymousOpen(t *testing.T) {
	deps, _ := publicDeps(t)
	if err := deps.Authz.Grant(context.Background(), rootCaller, auth.AnonymousGroup, auth.AllRepos, auth.Read); err != nil {
		t.Fatal(err)
	}
	doc, _ := filtered(t, deps, "", ViewPublic)
	if py := repoNamed(doc, "pypi"); py == nil || py.Public || len(py.TopPackages) == 0 {
		t.Errorf("an open instance should show anonymous full cards: %+v", py)
	}
}
