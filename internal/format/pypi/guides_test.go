package pypi

import (
	"slices"
	"strings"
	"testing"

	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/guides"
)

// wantSnippets is the fixed vocabulary of spec §11.7: the client matrix runs
// each of these identifiers, so a guide that loses one breaks the matrix.
var wantSnippets = map[string][]string{
	"pip":            {"pip.conf", "pip.env", "pip.conf.token", "pip.netrc"},
	"uv":             {"uv.toml", "uv.env", "uv.token"},
	"poetry":         {"poetry.config", "poetry.token"},
	"docker":         {"dockerfile.python", "dockerfile.python.token"},
	"gitlab-ci":      {"gitlab-ci", "gitlab-ci.token"},
	"github-actions": {"github-actions", "github-actions.token"},
	"jenkins":        {"jenkins", "jenkins.token"},
	"twine":          {"pypirc.token", "twine.upload", "twine.env.token", "pip.install.token", "pypi.delete.token"},
	"uv-publish":     {"uv.index", "uv.credentials.token", "uv.publish", "uv.add"},
	"poetry-publish": {"poetry.publish.token", "poetry.source"},
}

// hostedEnvs are the environments of a hosted repo (Plan Q ruling Q14), in
// the order its guides are listed; every other one is a proxy repo's.
var hostedEnvs = []string{"twine", "uv-publish", "poetry-publish"}

// tokenSecrets is how many times each "with a token" snippet holds the
// secret (auth spec §11): once where a person pastes it, and never in a
// file that is committed (a CI configuration, a Dockerfile), which reads
// it from the CI's secret store or a BuildKit secret instead. A snippet
// not named here holds it nowhere.
var tokenSecrets = map[string]int{
	"pip.conf.token": 1, "pip.netrc": 1, "uv.token": 1, "poetry.token": 1,
	"pypirc.token": 1, "pip.install.token": 1, "uv.credentials.token": 1, "poetry.publish.token": 1,
	"pypi.delete.token": 1,
}

// tokenVariants are the snippets of the "with a token" variants: each
// names the token, as the secret, the placeholder or a variable.
var tokenVariants = []string{
	"pip.conf.token", "pip.netrc", "uv.token", "poetry.token", "dockerfile.python.token",
	"gitlab-ci.token", "github-actions.token", "jenkins.token",
	"pypirc.token", "twine.env.token", "pip.install.token", "uv.credentials.token", "poetry.publish.token",
	"pypi.delete.token",
}

func guideData(host string, pinned bool) guides.Data {
	repo := &config.Repo{Name: "pypi", Format: config.FormatPyPI, Upstreams: []*config.Upstream{
		{Name: "pypi.org", URL: "https://pypi.org/simple/"},
	}}
	if pinned {
		repo.Upstreams = append(repo.Upstreams, &config.Upstream{Name: "internal", URL: "https://nexus/", Names: []string{"acme-*"}})
	}
	return guides.Data{Host: host, Repo: repo, Insecure: strings.HasPrefix(host, "http://"), Pinned: pinned}
}

// The seven environments of spec §11.7 and the three of a hosted repo
// (Plan Q ruling Q14).
func TestGuidesCoverTheTenEnvironments(t *testing.T) {
	reg := guides.New()
	for _, tpl := range Guides() {
		reg.Add(config.FormatPyPI, tpl)
	}
	envs := reg.Envs(config.FormatPyPI)
	if len(envs) != len(wantSnippets) {
		t.Fatalf("environments: %v", envs)
	}
	for _, env := range envs {
		if _, ok := wantSnippets[env]; !ok {
			t.Errorf("unexpected environment %q", env)
		}
	}
}

func TestGuidesRenderEverySnippet(t *testing.T) {
	d := guideData("https://mirror.example:8443", false)
	for _, tpl := range Guides() {
		g, err := tpl.Render(d)
		if err != nil {
			t.Fatalf("%s: %v", tpl.Env(), err)
		}
		if g.Purpose == "" || g.Check == "" || len(g.Pitfalls) == 0 {
			t.Errorf("%s: purpose %q, check %q, %d pitfalls", tpl.Env(), g.Purpose, g.Check, len(g.Pitfalls))
		}
		var ids []string
		for _, s := range g.Snippets {
			if s.Body == "" || s.Title == "" || s.Lang == "" {
				t.Errorf("%s/%s: incomplete snippet %+v", tpl.Env(), s.ID, s)
			}
			if strings.Contains(s.Body, "&amp;") || strings.Contains(s.Body, "&#") {
				t.Errorf("%s/%s: the body is HTML-escaped, and users copy it as it stands:\n%s", tpl.Env(), s.ID, s.Body)
			}
			ids = append(ids, s.ID)
		}
		want := wantSnippets[tpl.Env()]
		if strings.Join(ids, ",") != strings.Join(want, ",") {
			t.Errorf("%s: snippets %v, want %v", tpl.Env(), ids, want)
		}
		// Every guide points at this instance's own index URL.
		joined := g.Purpose + strings.Join(ids, "") + g.Check
		for _, s := range g.Snippets {
			joined += s.Body
		}
		if !strings.Contains(joined, "https://mirror.example:8443/pypi/simple/") {
			t.Errorf("%s: the guide never gives the index URL", tpl.Env())
		}
	}
}

func TestGuidesAddTheInsecureVariant(t *testing.T) {
	secure := renderAll(t, guideData("https://mirror.example", false))
	insecure := renderAll(t, guideData("http://mirror.example:8080", false))
	// The host name alone, never host:port. pip 9.0.3 (RHEL 8) compares a
	// trusted host with the URL's host name and never splits a port off, so
	// `trusted-host = mirror.example:8080` disables the index outright; a host
	// without a port trusts every port in pip 9 and in every later pip.
	if !strings.Contains(insecure["pip"]["pip.conf"]+"\n", "trusted-host = mirror.example\n") {
		t.Errorf("pip.conf over plain http:\n%s", insecure["pip"]["pip.conf"])
	}
	if !strings.Contains(insecure["pip"]["pip.env"]+"\n", "PIP_TRUSTED_HOST=mirror.example\n") {
		t.Errorf("pip.env over plain http:\n%s", insecure["pip"]["pip.env"])
	}
	if !strings.Contains(insecure["uv"]["uv.toml"], `allow-insecure-host = ["mirror.example"]`) {
		t.Errorf("uv.toml over plain http:\n%s", insecure["uv"]["uv.toml"])
	}
	if !strings.Contains(insecure["uv"]["uv.env"], "UV_INSECURE_HOST=mirror.example") {
		t.Errorf("uv.env over plain http:\n%s", insecure["uv"]["uv.env"])
	}
	// Over TLS none of it appears, and the private-CA pitfall takes its place.
	for env, snippets := range secure {
		for id, body := range snippets {
			if strings.Contains(body, "trusted-host") || strings.Contains(body, "allow-insecure-host") || strings.Contains(body, "INSECURE") {
				t.Errorf("%s/%s carries the plain-http variant over TLS:\n%s", env, id, body)
			}
		}
	}
	// The TOML stays valid: a top-level key cannot follow a table header.
	toml := insecure["uv"]["uv.toml"]
	if strings.Index(toml, "allow-insecure-host") > strings.Index(toml, "[[index]]") {
		t.Errorf("allow-insecure-host is inside the index table:\n%s", toml)
	}
}

func TestGuidesLeadWithTheSingleIndexSetupWhenNamesArePinned(t *testing.T) {
	for _, tpl := range Guides() {
		plain, err := tpl.Render(guideData("https://m.example", false))
		if err != nil {
			t.Fatal(err)
		}
		pinned, err := tpl.Render(guideData("https://m.example", true))
		if err != nil {
			t.Fatal(err)
		}
		if slices.Contains(hostedEnvs, tpl.Env()) {
			continue // a hosted repo has no upstream to pin a name to
		}
		if pinned.Purpose == plain.Purpose {
			t.Errorf("%s: a repo with pinned names reads the same as one without", tpl.Env())
		}
		if !strings.Contains(strings.ToLower(pinned.Purpose), "pin") {
			t.Errorf("%s: the purpose does not say that names are pinned: %s", tpl.Env(), pinned.Purpose)
		}
	}
}

func TestGuidePitfallsCoverTheFourOfSpec117(t *testing.T) {
	insecure := allText(t, guideData("http://m.example:8080", true))
	secure := allText(t, guideData("https://m.example", true))
	// One index, never extra-index-url.
	if !strings.Contains(insecure, "extra-index-url") {
		t.Error("no guide warns against extra-index-url")
	}
	// uv's default = true and poetry's --priority=primary.
	if !strings.Contains(insecure, "default = true") || !strings.Contains(insecure, "--priority=primary") {
		t.Error("the uv and poetry priority pitfalls are missing")
	}
	// ARG or a BuildKit secret, never ENV, in a multi-stage build.
	for _, want := range []string{"ARG", "BuildKit secret", "multi-stage"} {
		if !strings.Contains(insecure, want) {
			t.Errorf("the image pitfall does not mention %q", want)
		}
	}
	// Plain HTTP needs trusted-host; TLS with a private CA needs the CA.
	if !strings.Contains(insecure, "trusted-host") {
		t.Error("the plain-http pitfall is missing")
	}
	if !strings.Contains(secure, "certificate authority") {
		t.Error("the private-CA pitfall is missing")
	}
}

func TestGuideNeedsARepo(t *testing.T) {
	for _, tpl := range Guides() {
		if _, err := tpl.Render(guides.Data{Host: "https://m.example"}); err == nil {
			t.Errorf("%s: rendered without a repo", tpl.Env())
		}
	}
}

func TestGuideHostWithoutASchemeStillRenders(t *testing.T) {
	g, err := Guides()[0].Render(guideData("mirror.example", false))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(g.Snippets[0].Body, "mirror.example/pypi/simple/") {
		t.Errorf("index URL: %s", g.Snippets[0].Body)
	}
}

// renderAll renders every guide into env -> snippet id -> body.
func renderAll(t *testing.T, d guides.Data) map[string]map[string]string {
	t.Helper()
	out := map[string]map[string]string{}
	for _, tpl := range Guides() {
		g, err := tpl.Render(d)
		if err != nil {
			t.Fatal(err)
		}
		out[tpl.Env()] = map[string]string{}
		for _, s := range g.Snippets {
			out[tpl.Env()][s.ID] = s.Body
		}
	}
	return out
}

// allText is everything the guides say, for the checks that only care that
// something somewhere says it.
func allText(t *testing.T, d guides.Data) string {
	t.Helper()
	var b strings.Builder
	for _, tpl := range Guides() {
		g, err := tpl.Render(d)
		if err != nil {
			t.Fatal(err)
		}
		b.WriteString(g.Purpose + "\n" + g.Check + "\n" + strings.Join(g.Pitfalls, "\n") + "\n")
		for _, s := range g.Snippets {
			b.WriteString(s.Body + "\n")
		}
	}
	return b.String()
}

// Every place a guide names a trusted or insecure host must name the host
// alone. pip 9.0.3 (the RHEL 8 client of the support policy) turns each
// trusted-host into ("*", host, "*") without splitting a port off and compares
// it with the URL's host name, so a value with a port silently disables the
// index; a host without a port trusts every port, in pip 9 and in every later
// pip alike. uv accepts both forms, and renders the same one here so that
// there is a single rule to explain.
func TestTrustedHostNeverCarriesAPort(t *testing.T) {
	// Every spelling of the setting, across the seven environments: an ini
	// key, a shell export, a YAML value, a Groovy string, a TOML list and the
	// --build-arg of the Dockerfile comment.
	markers := []string{
		"trusted-host = ", "PIP_TRUSTED_HOST=", `PIP_TRUSTED_HOST: "`, "PIP_TRUSTED_HOST = '",
		"allow-insecure-host = [\"", "UV_INSECURE_HOST=",
	}
	seen := 0
	for _, tpl := range Guides() {
		g, err := tpl.Render(guideData("http://mirror.example:8080", false))
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range g.Snippets {
			for _, m := range markers {
				rest := s.Body
				for {
					i := strings.Index(rest, m)
					if i < 0 {
						break
					}
					rest = rest[i+len(m):]
					value := rest
					if j := strings.IndexAny(value, " \t\n\"']"); j >= 0 {
						value = value[:j]
					}
					seen++
					if value != "mirror.example" {
						t.Errorf("%s/%s: %s%s — want the host name alone, without the port", tpl.Env(), s.ID, m, value)
					}
				}
			}
		}
	}
	if seen == 0 {
		t.Fatal("no guide renders a trusted host over plain HTTP")
	}
}

func TestHostnameDropsThePort(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"mirror.corp:8080", "mirror.corp"},
		{"mirror.corp", "mirror.corp"},
		{"127.0.0.1:8080", "127.0.0.1"},
		{"[::1]:8080", "::1"},
		{"host.docker.internal:8080", "host.docker.internal"},
		{"", ""},
	} {
		if got := hostname(c.in); got != c.want {
			t.Errorf("hostname(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// A GitHub-hosted runner cannot reach an instance inside the network the
// guide's own pitfall describes: the snippet must not say ubuntu-latest.
func TestGitHubActionsRunsOnASelfHostedRunner(t *testing.T) {
	body := renderAll(t, guideData("https://mirror.example", false))["github-actions"]["github-actions"]
	if strings.Contains(body, "ubuntu-latest") || !strings.Contains(body, "self-hosted") {
		t.Errorf("the workflow contradicts its own pitfall:\n%s", body)
	}
}

// Every uv in the support policy is 0.4.23 or later, which reads
// UV_DEFAULT_INDEX; the deprecated spelling belongs in a pitfall, not in the
// snippet, where it can add a second index entry.
func TestUVEnvSetsOnlyTheCurrentVariables(t *testing.T) {
	body := renderAll(t, guideData("http://mirror.example:8080", false))["uv"]["uv.env"]
	if strings.Contains(body, "UV_INDEX_URL") {
		t.Errorf("uv.env still sets the deprecated variable:\n%s", body)
	}
	if !strings.Contains(body, "UV_DEFAULT_INDEX") || !strings.Contains(body, "UV_INSECURE_HOST") {
		t.Errorf("uv.env:\n%s", body)
	}
	if !strings.Contains(allText(t, guideData("https://mirror.example", false)), "UV_INDEX_URL") {
		t.Error("no pitfall names UV_INDEX_URL for uv before 0.4.23")
	}
}

// A `# syntax=` line makes docker build fetch a frontend image from Docker
// Hub, which an air-gapped build cannot do; nothing in these snippets needs
// one (BuildKit's built-in frontend understands --mount=type=secret).
func TestDockerfileSnippetNeedsNoExternalFrontend(t *testing.T) {
	body := renderAll(t, guideData("https://mirror.example", false))["docker"]["dockerfile.python"]
	if strings.Contains(body, "# syntax=") {
		t.Errorf("the Dockerfile asks for an external frontend:\n%s", body)
	}
}

const secret = "km_ci-build_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"

// Every snippet renders with and without a token; the secret, or the
// placeholder, stands exactly where tokenSecrets says, and the anonymous
// snippets are the same either way.
func TestTokenVariants(t *testing.T) {
	for _, host := range []string{"https://mirror.example:8443", "http://mirror.example:8080"} {
		anon := renderAll(t, guideData(host, false))
		d := guideData(host, false)
		d.Token = secret
		with := renderAll(t, d)
		for env, snippets := range with {
			for id, body := range snippets {
				want := tokenSecrets[id]
				if got := strings.Count(body, secret); got != want {
					t.Errorf("%s/%s holds the secret %d times, want %d:\n%s", env, id, got, want, body)
				}
				if got := strings.Count(anon[env][id], guides.Placeholder); got != want {
					t.Errorf("%s/%s holds the placeholder %d times, want %d", env, id, got, want)
				}
				if strings.ReplaceAll(body, secret, guides.Placeholder) != anon[env][id] {
					t.Errorf("%s/%s differs by more than the secret", env, id)
				}
				token := slices.Contains(tokenVariants, id)
				if names := namesToken(body); names != token {
					t.Errorf("%s/%s names a token: %v, is a token variant: %v:\n%s", env, id, names, token, body)
				}
			}
		}
	}
}

// namesToken says whether a snippet carries a credential: the secret, the
// variable that holds it, or a BuildKit secret mount.
func namesToken(body string) bool {
	return strings.Contains(body, secret) || strings.Contains(body, "KISSMIRROR_TOKEN") || strings.Contains(body, "type=secret")
}

// A committed file reads the token from the CI's secret store: GitLab's
// masked variable, a GitHub secret, a Jenkins credential, a BuildKit
// secret. None is ever a build argument.
func TestCommittedFilesReadTheTokenFromASecretStore(t *testing.T) {
	all := renderAll(t, guideData("https://mirror.example", false))
	for _, c := range []struct{ env, id, want string }{
		{"gitlab-ci", "gitlab-ci.token", "https://token:${KISSMIRROR_TOKEN}@mirror.example/pypi/simple/"},
		{"github-actions", "github-actions.token", "https://token:${{ secrets.KISSMIRROR_TOKEN }}@mirror.example/pypi/simple/"},
		{"jenkins", "jenkins.token", "KISSMIRROR_TOKEN = credentials('kissmirror-token')"},
		{"jenkins", "jenkins.token", "https://token:${KISSMIRROR_TOKEN}@mirror.example/pypi/simple/"},
		{"docker", "dockerfile.python.token", "RUN --mount=type=secret,id=netrc,target=/root/.netrc"},
		{"docker", "dockerfile.python.token", "--secret id=netrc,src=$HOME/.netrc"},
	} {
		if body := all[c.env][c.id]; !strings.Contains(body, c.want) {
			t.Errorf("%s/%s lacks %q:\n%s", c.env, c.id, c.want, body)
		}
	}
	docker := all["docker"]["dockerfile.python.token"]
	if strings.Contains(docker, "ARG KISSMIRROR_TOKEN") || strings.Contains(docker, "\nENV ") {
		t.Errorf("the token reaches a build argument or the environment:\n%s", docker)
	}
	// Groovy interpolates double-quoted strings, which would put the token
	// in the pipeline's own log: the sh line is single-quoted.
	for _, line := range strings.Split(all["jenkins"]["jenkins.token"], "\n") {
		if strings.Contains(line, "KISSMIRROR_TOKEN}") && strings.Contains(line, `sh "`) {
			t.Errorf("a double-quoted sh line: %s", line)
		}
	}
}

// The files a person keeps the token in say so, and how to protect them;
// pip's index-url is the one URL that carries a token, and the guide says
// why (auth spec §11).
func TestTokenFilesAndTheURLException(t *testing.T) {
	d := guideData("http://mirror.example:8080", false)
	d.Token = secret
	all := renderAll(t, d)
	if !strings.Contains(all["pip"]["pip.conf.token"], "index-url = http://token:"+secret+"@mirror.example:8080/pypi/simple/") {
		t.Errorf("pip.conf.token:\n%s", all["pip"]["pip.conf.token"])
	}
	netrc := all["pip"]["pip.netrc"]
	if !strings.Contains(netrc, "chmod 600 ~/.netrc") || !strings.Contains(netrc, "'mirror.example'") {
		t.Errorf("pip.netrc:\n%s", netrc)
	}
	if uv := all["uv"]["uv.token"]; !strings.Contains(uv, "UV_INDEX_KISSMIRROR_USERNAME=token") || !strings.Contains(uv, "UV_INDEX_KISSMIRROR_PASSWORD=") {
		t.Errorf("uv.token:\n%s", uv)
	}
	if p := all["poetry"]["poetry.token"]; !strings.Contains(p, "poetry config http-basic.kissmirror token") || strings.Index(p, "http-basic") > strings.Index(p, "poetry lock") {
		t.Errorf("poetry.token must set the credentials before it locks:\n%s", p)
	}
	// The only URLs with a password in them are pip's.
	for env, snippets := range all {
		for id, body := range snippets {
			if strings.Contains(body, "token:"+secret+"@") && id != "pip.conf.token" {
				t.Errorf("%s/%s puts the token in a URL", env, id)
			}
		}
	}
	if text := allText(t, guideData("https://m.example", false)); !strings.Contains(text, "index-url is the one") {
		t.Error("no pitfall says why pip's index-url carries the token")
	}
}

// The pip.conf.token snippet must name the user's home file and warn against
// system and virtualenv files, per auth spec §11 and §16.
func TestPipConfTokenNamesTheHomeFileAndWarnsAgainstSystemAndVirtualenv(t *testing.T) {
	d := guideData("https://mirror.example:8443", false)
	d.Token = secret
	all := renderAll(t, d)
	confToken := all["pip"]["pip.conf.token"]
	anonConf := renderAll(t, guideData("https://mirror.example:8443", false))["pip"]["pip.conf"]

	// pip.conf.token must name the user's home file
	if !strings.Contains(confToken, "~/.config/pip/pip.conf") {
		t.Errorf("pip.conf.token does not name the home file:\n%s", confToken)
	}

	// pip.conf.token must warn against system and virtualenv files
	if !strings.Contains(confToken, "never") || !strings.Contains(confToken, "/etc/pip.conf") {
		t.Errorf("pip.conf.token does not warn against /etc/pip.conf:\n%s", confToken)
	}

	// pip.conf (anonymous) must be unchanged
	if anonConf != renderAll(t, guideData("https://mirror.example:8443", false))["pip"]["pip.conf"] {
		t.Errorf("pip.conf (anonymous) should not change")
	}
}
