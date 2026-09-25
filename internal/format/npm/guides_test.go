package npm

import (
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/format"
	"github.com/jonhicks/kissmirror/internal/guides"
)

// wantSnippets is the fixed vocabulary of npm spec §9.1: the client matrix
// runs each of these identifiers, so a guide that loses one breaks it.
var wantSnippets = map[string][]string{
	"npm":        {"npmrc", "npm.env", "npm.check"},
	"yarn":       {"yarn.config"},
	"yarn-berry": {"yarnrc.yml"},
	"pnpm":       {"pnpm.npmrc"},
	"bun":        {"bunfig.toml"},
	"docker":     {"dockerfile.node"},
}

func guideData(host string, pinned bool) guides.Data {
	repo := &config.Repo{Name: "npm", Format: config.FormatNPM, Upstreams: []*config.Upstream{
		{Name: "registry.npmjs.org", URL: "https://registry.npmjs.org/", Services: true},
	}}
	if pinned {
		repo.Upstreams = append([]*config.Upstream{{Name: "nexus", URL: "https://nexus/", Names: []string{"@myco/*"}}}, repo.Upstreams...)
	}
	return guides.DataForHost(host, repo, "")
}

func renderAll(t *testing.T, d guides.Data) map[string]guides.Guide {
	t.Helper()
	out := map[string]guides.Guide{}
	for _, tpl := range Guides() {
		g, err := tpl.Render(d)
		if err != nil {
			t.Fatalf("%s: %v", tpl.Env(), err)
		}
		out[tpl.Env()] = g
	}
	return out
}

func snippet(g guides.Guide, id string) string {
	for _, s := range g.Snippets {
		if s.ID == id {
			return s.Body
		}
	}
	return ""
}

func TestGuidesCoverTheSixEnvironments(t *testing.T) {
	reg := guides.New()
	for _, tpl := range New(format.Deps{}).Guides() {
		reg.Add(config.FormatNPM, tpl)
	}
	envs := reg.Envs(config.FormatNPM)
	if strings.Join(envs, ",") != "npm,yarn,yarn-berry,pnpm,bun,docker" {
		t.Errorf("environments %v", envs)
	}
}

func TestGuidesRenderEverySnippet(t *testing.T) {
	for _, host := range []string{"https://mirror.example:8443", "http://mirror.example:8080"} {
		for env, g := range renderAll(t, guideData(host, false)) {
			if g.Purpose == "" || g.Check == "" || len(g.Pitfalls) == 0 {
				t.Errorf("%s: purpose %q, check %q, %d pitfalls", env, g.Purpose, g.Check, len(g.Pitfalls))
			}
			var ids []string
			joined := g.Purpose + g.Check
			for _, s := range g.Snippets {
				if s.Body == "" || s.Title == "" || s.Lang == "" {
					t.Errorf("%s/%s: incomplete snippet %+v", env, s.ID, s)
				}
				if strings.Contains(s.Body, "&amp;") || strings.Contains(s.Body, "&#") {
					t.Errorf("%s/%s: the body is HTML-escaped:\n%s", env, s.ID, s.Body)
				}
				ids = append(ids, s.ID)
				joined += s.Body
			}
			if strings.Join(ids, ",") != strings.Join(wantSnippets[env], ",") {
				t.Errorf("%s: snippets %v, want %v", env, ids, wantSnippets[env])
			}
			// Every guide points at the registry URL of this repo, with its
			// trailing slash: npm and yarn resolve paths against it.
			if !strings.Contains(joined, host+"/npm/") {
				t.Errorf("%s: the guide never gives %s/npm/", env, host)
			}
		}
	}
}

// TestTheSnippetsSayWhatSpec91Says checks the settings themselves: the
// matrix runs them, and a user copies them.
func TestTheSnippetsSayWhatSpec91Says(t *testing.T) {
	gs := renderAll(t, guideData("https://m.example", false))
	for _, c := range []struct{ env, id, want string }{
		{"npm", "npmrc", "registry=https://m.example/npm/"},
		{"npm", "npm.env", "export NPM_CONFIG_REGISTRY=https://m.example/npm/"},
		{"npm", "npm.check", "npm ping --registry https://m.example/npm/"},
		{"yarn", "yarn.config", "yarn config set registry https://m.example/npm/"},
		{"yarn-berry", "yarnrc.yml", `npmRegistryServer: "https://m.example/npm/"`},
		{"pnpm", "pnpm.npmrc", "registry=https://m.example/npm/"},
		{"bun", "bunfig.toml", "[install]\nregistry = \"https://m.example/npm/\""},
		{"docker", "dockerfile.node", "ARG NPM_CONFIG_REGISTRY=https://m.example/npm/"},
	} {
		if body := snippet(gs[c.env], c.id); !strings.Contains(body, c.want) {
			t.Errorf("%s/%s does not say %q:\n%s", c.env, c.id, c.want, body)
		}
	}
	// The Dockerfile keeps the setting out of the image that ships: an ARG
	// in the build stage, never an ENV, and a final stage of its own.
	df := snippet(gs["docker"], "dockerfile.node")
	if strings.Contains(df, "ENV NPM_CONFIG_REGISTRY") || strings.Count(df, "FROM ") < 2 {
		t.Errorf("the Dockerfile leaks the registry into the image:\n%s", df)
	}
	if i, j := strings.Index(df, "ARG NPM_CONFIG_REGISTRY"), strings.Index(df, "RUN npm ci"); i < 0 || j < 0 || i > j {
		t.Errorf("the ARG must come before the install step:\n%s", df)
	}
}

// TestYarnBerryNeedsTheHostOverPlainHTTP is npm spec §9.1: yarn berry
// refuses a plain-HTTP registry unless its host is whitelisted, by name.
func TestYarnBerryNeedsTheHostOverPlainHTTP(t *testing.T) {
	insecure := snippet(renderAll(t, guideData("http://mirror.example:8080", false))["yarn-berry"], "yarnrc.yml")
	if !strings.Contains(insecure, "unsafeHttpWhitelist:\n  - \"mirror.example\"") {
		t.Errorf("yarnrc.yml over plain http:\n%s", insecure)
	}
	secure := snippet(renderAll(t, guideData("https://mirror.example", false))["yarn-berry"], "yarnrc.yml")
	if strings.Contains(secure, "unsafeHttpWhitelist") {
		t.Errorf("yarnrc.yml over TLS whitelists plain HTTP:\n%s", secure)
	}
}

func TestPinnedScopesNeedNoScopeLine(t *testing.T) {
	plain := renderAll(t, guideData("https://m.example", false))
	pinned := renderAll(t, guideData("https://m.example", true))
	for env := range wantSnippets {
		if pinned[env].Purpose == plain[env].Purpose {
			t.Errorf("%s: a repo with pinned names reads the same as one without", env)
		}
		if !strings.Contains(strings.ToLower(pinned[env].Purpose), "pin") {
			t.Errorf("%s: the purpose does not say that names are pinned: %s", env, pinned[env].Purpose)
		}
	}
}

// TestEachLockfileIsDescribedAsTheClientWritesIt: which lockfiles record
// the mirror's host is a property of each client, checked against them
// (npm and Yarn 1 and bun record tarball URLs; Yarn 2 and later and pnpm
// record none for the configured registry).
func TestEachLockfileIsDescribedAsTheClientWritesIt(t *testing.T) {
	gs := renderAll(t, guideData("http://m.example:8080", false))
	for env, want := range map[string]string{
		"yarn":       "yarn.lock` records, and rewrites none of them",
		"yarn-berry": "record no registry URL in `yarn.lock`",
		"pnpm":       "records no registry URL in `pnpm-lock.yaml`",
		"bun":        "records every tarball's URL in `bun.lock`",
	} {
		if text := strings.Join(gs[env].Pitfalls, "\n"); !strings.Contains(text, want) {
			t.Errorf("%s: the pitfalls do not say %q:\n%s", env, want, text)
		}
	}
}

// TestThePitfallsOfSpec91 are in every guide: lockfiles and their hosts,
// the scope line that is not needed, audit and services.
func TestThePitfallsOfSpec91(t *testing.T) {
	for env, g := range renderAll(t, guideData("http://m.example:8080", false)) {
		text := strings.Join(g.Pitfalls, "\n")
		for _, want := range []string{
			"replace-registry-host", "registry.npmjs.org", "m.example:8080", "@myco:registry=", "services", "audit",
			// Review 1 I1: what an install sends by default, and how to keep it in.
			"`npm install` and `npm ci` run `npm audit` by default", "pinned to other upstreams", "`audit=false`", "`--no-audit`",
		} {
			if !strings.Contains(text, want) {
				t.Errorf("%s: the pitfalls never mention %q:\n%s", env, want, text)
			}
		}
	}
}

// TestTheNPMGuideSaysPublishingStopsAtTheClient is review 1 I2: npm publish
// and npm login fail before they reach the mirror, with npm's own message.
func TestTheNPMGuideSaysPublishingStopsAtTheClient(t *testing.T) {
	text := strings.Join(renderAll(t, guideData("https://m.example", false))["npm"].Pitfalls, "\n")
	if !strings.Contains(text, "`npm publish` and `npm login` stop on the client side") || !strings.Contains(text, "nothing to log in to") {
		t.Errorf("the npm pitfalls do not say that publishing stops at the client:\n%s", text)
	}
}

// TestTheDockerfileLooksLikeARealOne is review 1 M10: the final stage runs
// an application, with a comment that says to put the project's own there.
func TestTheDockerfileLooksLikeARealOne(t *testing.T) {
	df := snippet(renderAll(t, guideData("https://m.example", false))["docker"], "dockerfile.node")
	if !strings.Contains(df, `CMD ["node", "server.js"]`) || strings.Contains(df, "console.log") {
		t.Errorf("the final stage:\n%s", df)
	}
}

// TestTheDockerGuideNamedRepoShowsItsRegistry checks that the check block
// names the repo's own registry URL, not a hardcoded /npm/ path.
func TestTheDockerGuideNamedRepoShowsItsRegistry(t *testing.T) {
	// Create a repo with a name other than "npm" (e.g., "js")
	repo := &config.Repo{Name: "js", Format: config.FormatNPM, Upstreams: []*config.Upstream{
		{Name: "registry.npmjs.org", URL: "https://registry.npmjs.org/", Services: true},
	}}
	d := guides.DataForHost("https://m.example", repo, "")

	// Render the docker guide
	dockerGuide := &guideTemplate{spec: specs[5], tmpl: nil}
	for _, spec := range specs {
		if spec.env == "docker" {
			dockerGuide = newGuideTemplate(spec)
			break
		}
	}
	guide, err := dockerGuide.Render(d)
	if err != nil {
		t.Fatalf("render docker guide: %v", err)
	}

	// The check text should contain the repo's own registry URL
	check := guide.Check
	if !strings.Contains(check, "m.example/js/") {
		t.Errorf("check does not mention the repo's registry m.example/js/:\n%s", check)
	}
	if strings.Contains(check, "/npm/") {
		t.Errorf("check should not mention /npm/ for a js repo:\n%s", check)
	}
}
