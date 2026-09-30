package pypi

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/guides"
)

// hostedData is the guide data of a hosted pypi repo named libs.
func hostedData(host string, repo *config.Repo) guides.Data {
	if repo == nil {
		repo = &config.Repo{Name: "libs", Format: config.FormatPyPI, Type: config.TypeHosted, MaxUpload: 1 << 30}
	}
	return guides.Data{Host: host, Repo: repo, Insecure: strings.HasPrefix(host, "http://")}
}

// A proxy repo is offered the seven installer environments and a hosted repo
// the three publishing ones, each in an order whose first environment, the
// one the dashboard shows, fits the repo (Plan Q ruling Q14).
func TestGuidesAreScopedByRepoType(t *testing.T) {
	reg := guides.New()
	for _, tpl := range Guides() {
		reg.Add(config.FormatPyPI, tpl)
	}
	proxy := guideData("https://m.example", false).Repo
	hosted := hostedData("https://m.example", nil).Repo
	var proxyEnvs []string
	for env := range wantSnippets {
		if !slices.Contains(hostedEnvs, env) {
			proxyEnvs = append(proxyEnvs, env)
		}
	}
	got := reg.RepoEnvs(proxy)
	if len(got) != len(proxyEnvs) || got[0] != "pip" {
		t.Errorf("a proxy repo's environments: %v", got)
	}
	for _, env := range got {
		if !slices.Contains(proxyEnvs, env) {
			t.Errorf("a proxy repo is offered %s", env)
		}
	}
	if got := reg.RepoEnvs(hosted); !slices.Equal(got, hostedEnvs) {
		t.Errorf("a hosted repo's environments: %v, want %v", got, hostedEnvs)
	}
	if _, err := reg.Render(config.FormatPyPI, "pip", hostedData("https://m.example", nil)); !errors.Is(err, guides.ErrNotForRepo) {
		t.Errorf("the pip guide of a hosted repo: %v", err)
	}
	if _, err := reg.Render(config.FormatPyPI, "twine", guideData("https://m.example", false)); !errors.Is(err, guides.ErrNotForRepo) {
		t.Errorf("the twine guide of a proxy repo: %v", err)
	}
}

// The snippets of a hosted repo publish with __token__ to <host>/<repo>/ and
// install with the package pinned to the repo (Plan Q ruling Q14).
func TestHostedGuidesPublishAndPin(t *testing.T) {
	d := hostedData("http://mirror.example:8080", nil)
	all := renderAll(t, d)
	for _, c := range []struct{ env, id, want string }{
		{"twine", "pypirc.token", "repository = http://mirror.example:8080/libs/\nusername = __token__\npassword = $KISSMIRROR_TOKEN\n"},
		{"twine", "pypirc.token", "umask 077"},
		{"twine", "twine.upload", "twine upload -r libs dist/*"},
		{"twine", "twine.env.token", "TWINE_REPOSITORY_URL=http://mirror.example:8080/libs/\nexport TWINE_USERNAME=__token__"},
		{"twine", "pip.install.token", `pip install --index-url "http://__token__:${KISSMIRROR_TOKEN}@mirror.example:8080/libs/simple/" --trusted-host mirror.example "$PACKAGE"`},
		{"twine", "pypi.delete.token", `curl -fsS -o /dev/null -w '%{http_code}\n' -X DELETE -u "__token__:$KISSMIRROR_TOKEN" "http://mirror.example:8080/libs/files/_hosted/$PROJECT/$FILE"`},
		{"uv-publish", "uv.index", "name = \"libs\"\nurl = \"http://mirror.example:8080/libs/simple/\"\npublish-url = \"http://mirror.example:8080/libs/\"\nexplicit = true"},
		{"uv-publish", "uv.index", `your-package = { index = "libs" }`},
		{"uv-publish", "uv.credentials.token", "export UV_INDEX_LIBS_USERNAME=__token__\nexport UV_INDEX_LIBS_PASSWORD="},
		{"uv-publish", "uv.publish", "uv publish --index libs --trusted-publishing never"},
		{"uv-publish", "uv.add", `uv add --index "libs=http://mirror.example:8080/libs/simple/" "$PACKAGE"`},
		{"poetry-publish", "poetry.publish.token", "poetry config repositories.libs http://mirror.example:8080/libs/\npoetry config http-basic.libs __token__ "},
		{"poetry-publish", "poetry.publish.token", "poetry publish --build -r libs"},
		{"poetry-publish", "poetry.source", "poetry source add --priority=explicit libs http://mirror.example:8080/libs/simple/"},
		{"poetry-publish", "poetry.source", `poetry add --source libs "$PACKAGE"`},
	} {
		if body := all[c.env][c.id]; !strings.Contains(body, c.want) {
			t.Errorf("%s/%s lacks %q:\n%s", c.env, c.id, c.want, body)
		}
	}
	// twine 7 (the version tested) refuses --skip-existing for any repository but
	// PyPI's (Plan Q ruling Q24): no snippet may run it.
	for _, env := range hostedEnvs {
		for id, body := range all[env] {
			if strings.Contains(body, "twine upload") && strings.Contains(body, "--skip-existing") {
				t.Errorf("%s/%s runs twine --skip-existing:\n%s", env, id, body)
			}
		}
	}
}

// Every hosted guide warns of pip's --extra-index-url, the dependency
// confusion hole (hosted spec §10), says how a yank is made and seen, and
// what a retried upload meets (Plan Q ruling Q24).
func TestHostedGuidePitfalls(t *testing.T) {
	for _, env := range hostedEnvs {
		g := renderEnv(t, env, hostedData("http://mirror.example:8080", nil))
		text := strings.Join(g.Pitfalls, "\n")
		for _, want := range []string{
			"--extra-index-url", "dependency confusion", "kissmirror pypi yank libs", "pinned with `==`",
			"400 File already exists", "400 This filename has already been used", "twine upload --skip-existing",
			"--check-url", "poetry publish --skip-existing", "__token__", "--repos libs", "plain HTTP",
			"is the same file, and is refused as it", "`1.0.0` for `1.0`", "legacy `.zip` sdist is refused",
			"a file uploaded into a yanked release is yanked with it", "held with it",
			"`curl -X DELETE -u \"__token__:$KISSMIRROR_TOKEN\" http://mirror.example:8080/libs/files/_hosted/<project>/<file>`",
			"`kissmirror pypi delete libs <project> <version>`",
			"uploads and pages answer 503 with `Retry-After`",
			"after a write of the index failed (a full disk, say), until the resync that runs about every minute repairs it", "twine 7 (the version tested) refuses it",
			"If the log says the resync cannot read a file, naming it, uploads, pages, yanks and deletes keep answering 503 until an admin makes that file readable (its owner or permissions) or restores it",
		} {
			if !strings.Contains(text, want) {
				t.Errorf("%s: the pitfalls do not say %q", env, want)
			}
		}
		if strings.Contains(text, "read-only") || !strings.Contains(text, "larger than 1GiB (max_upload)") {
			t.Errorf("%s: the read_only and max_upload pitfalls of a writable repo of 1GiB:\n%s", env, text)
		}
		if g.Purpose == "" || g.Check == "" || strings.Contains(g.Purpose+text+g.Check, "<no value>") {
			t.Errorf("%s: purpose %q, check %q", env, g.Purpose, g.Check)
		}
	}
	frozen := &config.Repo{Name: "libs-ro", Format: config.FormatPyPI, Type: config.TypeHosted, ReadOnly: true, MaxUpload: 1 << 10}
	g := renderEnv(t, "uv-publish", hostedData("https://mirror.example", frozen))
	text := strings.Join(g.Pitfalls, "\n")
	for _, want := range []string{"read-only: uploads answer 405", "larger than 1KiB (max_upload) is refused with 413", "UV_INDEX_LIBS_RO_PASSWORD"} {
		if !strings.Contains(text, want) {
			t.Errorf("libs-ro: the pitfalls do not say %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "plain HTTP") {
		t.Error("the plain-HTTP pitfall over https")
	}
}

func TestEnvName(t *testing.T) {
	for in, want := range map[string]string{"libs": "LIBS", "libs-ro": "LIBS_RO", "Team.Libs_2": "TEAM_LIBS_2"} {
		if got := envName(in); got != want {
			t.Errorf("envName(%q) = %q, want %q", in, got, want)
		}
	}
}

func renderEnv(t *testing.T, env string, d guides.Data) guides.Guide {
	t.Helper()
	for _, tpl := range Guides() {
		if tpl.Env() == env {
			g, err := tpl.Render(d)
			if err != nil {
				t.Fatal(err)
			}
			return g
		}
	}
	t.Fatalf("no guide %s", env)
	return guides.Guide{}
}
