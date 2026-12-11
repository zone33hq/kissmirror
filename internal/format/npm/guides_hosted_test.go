package npm

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/guides"
)

// hostedSnippets are the snippets of a hosted npm repo's three guides (Plan
// R ruling R17), in the order shown: the client matrix runs each.
var hostedSnippets = map[string][]string{
	"npm-publish": {"npmrc.scope", "npm.token", "npm.publish-config", "npm.publish", "npm.install",
		"npm.dist-tag", "npm.deprecate", "npm.undeprecate", "npm.unpublish", "npm.unpublish-package"},
	"pnpm-publish": {"pnpm.npmrc.scope", "pnpm.token", "pnpm.workspace", "pnpm.publish", "pnpm.add"},
	"yarn-publish": {"yarnrc.yml.scope", "yarn.publish", "yarn.add", "yarn.tag"},
}

// hostedEnvs are the environments of a hosted npm repo, in the order its
// guides are listed.
var hostedEnvs = []string{"npm-publish", "pnpm-publish", "yarn-publish"}

// hostedData is the guide data of a hosted npm repo named js.
func hostedData(host string, repo *config.Repo) guides.Data {
	if repo == nil {
		repo = &config.Repo{Name: "js", Format: config.FormatNPM, Type: config.TypeHosted, MaxUpload: 256 << 20}
	}
	return guides.DataForHost(host, repo, "")
}

// A proxy repo is offered the six installer environments and a hosted repo
// the three publishing ones, npm's first, which the dashboard shows (Plan R
// ruling R17).
func TestNPMGuidesAreScopedByRepoType(t *testing.T) {
	reg := guides.New()
	for _, tpl := range Guides() {
		reg.Add(config.FormatNPM, tpl)
	}
	proxy := guideData("https://m.example", false).Repo
	hosted := hostedData("https://m.example", nil).Repo
	if got := reg.RepoEnvs(proxy); strings.Join(got, ",") != "npm,yarn,yarn-berry,pnpm,bun,docker" {
		t.Errorf("a proxy repo's environments: %v", got)
	}
	if got := reg.RepoEnvs(hosted); !slices.Equal(got, hostedEnvs) {
		t.Errorf("a hosted repo's environments: %v, want %v", got, hostedEnvs)
	}
	if _, err := reg.Render(config.FormatNPM, "npm", hostedData("https://m.example", nil)); !errors.Is(err, guides.ErrNotForRepo) {
		t.Errorf("the npm guide of a hosted repo: %v", err)
	}
	if _, err := reg.Render(config.FormatNPM, "npm-publish", guideData("https://m.example", false)); !errors.Is(err, guides.ErrNotForRepo) {
		t.Errorf("the npm-publish guide of a proxy repo: %v", err)
	}
}

// The snippets of a hosted repo point the scope @corp alone at the repo,
// keep the token in the home's .npmrc, publish through publishConfig, and
// let the scope past pnpm's and Yarn's release age (Plan R rulings R17,
// R33).
func TestHostedNPMGuidesSnippets(t *testing.T) {
	gs := renderAll(t, hostedData("http://mirror.example:8080", nil))
	if len(gs) != len(hostedEnvs) {
		t.Fatalf("a hosted repo renders %d guides", len(gs))
	}
	for env, want := range hostedSnippets {
		var ids []string
		for _, s := range gs[env].Snippets {
			if s.Body == "" || s.Title == "" || s.Lang == "" {
				t.Errorf("%s/%s: incomplete snippet %+v", env, s.ID, s)
			}
			ids = append(ids, s.ID)
		}
		if !slices.Equal(ids, want) {
			t.Errorf("%s: snippets %v, want %v", env, ids, want)
		}
	}
	for _, c := range []struct{ env, id, want string }{
		{"npm-publish", "npmrc.scope", "\n@corp:registry=http://mirror.example:8080/js/"},
		{"npm-publish", "npm.token", `KISSMIRROR_TOKEN="${KISSMIRROR_TOKEN:-<TOKEN>}"` + "\n" +
			`npm config set --location=user "//mirror.example:8080/js/:_authToken" "$KISSMIRROR_TOKEN"` + "\nchmod 600 ~/.npmrc"},
		{"npm-publish", "npm.token", "# set creates ~/.npmrc readable by you alone; a file that was there keeps its\n# mode, which chmod 600 fixes."},
		{"npm-publish", "npm.publish-config", "npm pkg set publishConfig.registry=http://mirror.example:8080/js/"},
		{"npm-publish", "npm.publish", "\nnpm publish"},
		{"npm-publish", "npm.install", `npm install "$PACKAGE"`},
		{"npm-publish", "npm.dist-tag", "npm dist-tag add \"$PACKAGE@$VERSION\" stable\nnpm dist-tag ls \"$PACKAGE\"\nnpm dist-tag rm \"$PACKAGE\" stable"},
		{"npm-publish", "npm.deprecate", `npm deprecate "$PACKAGE@$VERSION" "${MESSAGE:-use 1.2.0 or later}"`},
		{"npm-publish", "npm.undeprecate", `npm undeprecate "$PACKAGE@$VERSION"`},
		{"npm-publish", "npm.unpublish", `npm unpublish "$PACKAGE@$VERSION"`},
		{"npm-publish", "npm.unpublish-package", `npm unpublish "$PACKAGE" --force`},
		{"pnpm-publish", "pnpm.npmrc.scope", "@corp:registry=http://mirror.example:8080/js/"},
		{"pnpm-publish", "pnpm.token", `npm config set --location=user "//mirror.example:8080/js/:_authToken"`},
		{"pnpm-publish", "pnpm.workspace", "minimumReleaseAgeExclude:\n  - \"@corp/*\""},
		{"pnpm-publish", "pnpm.publish", "pnpm publish --no-git-checks"},
		{"pnpm-publish", "pnpm.add", `pnpm add "$PACKAGE"`},
		{"yarn-publish", "yarnrc.yml.scope", "npmScopes:\n  corp:\n    npmRegistryServer: \"http://mirror.example:8080/js/\"\n" +
			"    npmPublishRegistry: \"http://mirror.example:8080/js/\"\n    npmAuthToken: \"${KISSMIRROR_TOKEN}\""},
		{"yarn-publish", "yarnrc.yml.scope", "npmPreapprovedPackages:\n  - \"@corp/*\"\nunsafeHttpWhitelist:\n  - \"mirror.example\""},
		{"yarn-publish", "yarn.publish", "\nyarn npm publish"},
		{"yarn-publish", "yarn.add", `yarn add "$PACKAGE"`},
		{"yarn-publish", "yarn.tag", "yarn npm tag add \"$PACKAGE@$VERSION\" stable\nyarn npm tag list \"$PACKAGE\"\nyarn npm tag remove \"$PACKAGE\" stable"},
	} {
		if body := snippet(gs[c.env], c.id); !strings.Contains(body, c.want) {
			t.Errorf("%s/%s lacks %q:\n%s", c.env, c.id, c.want, body)
		}
	}
	// The project's files are committed: neither names a token, and the
	// .npmrc sets no registry= that would send every other package to a
	// repo that holds only yours.
	for _, c := range [][2]string{{"npm-publish", "npmrc.scope"}, {"pnpm-publish", "pnpm.npmrc.scope"}} {
		body := snippet(gs[c[0]], c[1])
		if strings.Contains(body, "_authToken") || strings.Contains(body, "\nregistry=") {
			t.Errorf("%s/%s:\n%s", c[0], c[1], body)
		}
	}
	// Over TLS, Yarn needs no whitelist.
	secure := snippet(renderAll(t, hostedData("https://mirror.example", nil))["yarn-publish"], "yarnrc.yml.scope")
	if strings.Contains(secure, "unsafeHttpWhitelist") {
		t.Errorf("yarnrc.yml.scope over TLS whitelists plain HTTP:\n%s", secure)
	}
}

// The YAML files are YAML as Yarn and pnpm read them, over TLS and plain
// HTTP alike.
func TestHostedNPMGuidesYAMLParses(t *testing.T) {
	for _, host := range []string{"http://mirror.example:8080", "https://mirror.example"} {
		gs := renderAll(t, hostedData(host, nil))
		for _, c := range [][2]string{{"yarn-publish", "yarnrc.yml.scope"}, {"pnpm-publish", "pnpm.workspace"}} {
			var doc map[string]any
			if err := yaml.Unmarshal([]byte(snippet(gs[c[0]], c[1])), &doc); err != nil || len(doc) == 0 {
				t.Errorf("%s %s/%s: %v %v", host, c[0], c[1], err, doc)
			}
		}
	}
}

// The token stands where it is pasted, once, in the snippets named .token,
// and nowhere else: the committed files read it from KISSMIRROR_TOKEN.
func TestHostedNPMTokenVariants(t *testing.T) {
	d := hostedData("http://mirror.example:8080", nil)
	anon := renderAll(t, d)
	d.Token = secret
	for env, g := range renderAll(t, d) {
		for _, s := range g.Snippets {
			want := 0
			if strings.HasSuffix(s.ID, ".token") {
				want = 1
			}
			if got := strings.Count(s.Body, secret); got != want {
				t.Errorf("%s/%s holds the secret %d times, want %d:\n%s", env, s.ID, got, want, s.Body)
			}
			if strings.ReplaceAll(s.Body, secret, guides.Placeholder) != snippet(anon[env], s.ID) {
				t.Errorf("%s/%s differs by more than the secret", env, s.ID)
			}
		}
	}
}

// Every hosted guide says what a publish meets: the scope and dependency
// confusion, versions never reused, prereleases' tags, the levels, latest,
// deprecation, unpublish and its tarball DELETE, npm login (Plan R rulings
// R4, R9 to R14, R17, R33).
func TestHostedNPMGuidePitfalls(t *testing.T) {
	for _, env := range hostedEnvs {
		g := renderAll(t, hostedData("http://mirror.example:8080", nil))[env]
		text := strings.Join(g.Pitfalls, "\n")
		for _, want := range []string{
			"point that scope alone at js", "dependency confusion", "Register the scope on npmjs.com",
			"403 You cannot publish over the previously published versions", "(it was deleted; npm versions are never reused)",
			"must accept that 403", "`npm view <package>@<version> version`",
			"build metadata (`1.0.0+build.5`) is refused with 400", "`1.0.0-RC.1` and `1.0.0-rc.1`", "lower case",
			"`npm publish --tag next`", "pnpm and Yarn publish it under `latest`",
			"never removed (400)", "moves it to the highest version left",
			"need write on js", "unpublishing needs delete", "--repos js",
			"a version published later is not deprecated", "`npm undeprecate`",
			"needs `--force`", "kissmirror tombstone rm", "409 with the hold's reason", "without `publishConfig.registry` it misses js",
			"`npm login` answers 501", "provenance is not supported", "npm install` takes quietly",
			"larger than 256MiB (max_upload) is refused with 413", "507", "503 with `Retry-After`", "resync", "plain HTTP",
			"A dist-tag that differs from another of the package only by case (`Next` beside `next`, or `LATEST`, since every package has `latest`) is refused with 400",
			"If the log says the resync cannot read a file, naming it, publishes, package documents, dist-tag adds, deprecations and unpublishes keep answering 503 until an admin makes that file readable (its owner or permissions) or restores it",
			"Back up the data directory",
		} {
			if !strings.Contains(text, want) {
				t.Errorf("%s: the pitfalls do not say %q", env, want)
			}
		}
		if strings.Contains(text, "read-only") {
			t.Errorf("%s: the read_only pitfall of a writable repo", env)
		}
		all := g.Purpose + text + g.Check
		if g.Purpose == "" || g.Check == "" || strings.Contains(all, "<no value>") || !strings.Contains(g.Purpose, "@corp stands for your scope") {
			t.Errorf("%s: purpose %q, check %q", env, g.Purpose, g.Check)
		}
	}
	if text := strings.Join(renderAll(t, hostedData("http://m.example", nil))["yarn-publish"].Pitfalls, "\n"); !strings.Contains(text, "Yarn has no deprecate nor unpublish command") ||
		!strings.Contains(text, "`Environment variable not found (KISSMIRROR_TOKEN)`") || !strings.Contains(text, "Yarn reads the last and ignores the first") {
		t.Errorf("the yarn pitfalls:\n%s", text)
	}
	frozen := &config.Repo{Name: "js-ro", Format: config.FormatNPM, Type: config.TypeHosted, ReadOnly: true, MaxUpload: 1 << 10}
	text := strings.Join(renderAll(t, hostedData("https://mirror.example", frozen))["npm-publish"].Pitfalls, "\n")
	for _, want := range []string{"read-only: publishes, dist-tags, deprecations and unpublishes answer 405", "larger than 1KiB (max_upload) is refused with 413"} {
		if !strings.Contains(text, want) {
			t.Errorf("js-ro: the pitfalls do not say %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "plain HTTP") {
		t.Error("the plain-HTTP pitfall over https")
	}
}
