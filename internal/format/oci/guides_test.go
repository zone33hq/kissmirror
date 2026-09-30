package oci

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/guides"
)

// wantSnippets is the fixed vocabulary of OCI spec §10 and of the drafting
// brief: the client matrix runs each identifier, so a guide that loses one
// breaks the matrix. daemon.json.port is added for a repo with a listener.
var wantSnippets = map[string][]string{
	"dockerd":    {"daemon.json", "docker.pull", "docker.login"},
	"containerd": {"hosts.toml.hub", "hosts.toml.registry", "hosts.toml.token"},
	"podman":     {"registries.conf", "podman.login"},
	"buildkit":   {"buildkitd.toml", "buildx.create", "buildkit.login"},
	"kaniko":     {"kaniko.args", "kaniko.config"},
	"dockerfile": {"dockerfile.from"},
}

// tokenSecrets is how many times each "with a token" snippet holds the
// secret (auth spec §11): once in a command a person runs or a node's own
// file, never in kaniko's, which runs in a CI job and reads the CI's
// secret variable.
var tokenSecrets = map[string]int{"docker.login": 1, "docker.login.port": 1, "hosts.toml.token": 1, "podman.login": 1, "buildkit.login": 1}

// tokenIDs are the "with a token" snippets.
var tokenIDs = map[string]bool{"docker.login": true, "docker.login.port": true, "hosts.toml.token": true, "podman.login": true, "buildkit.login": true, "kaniko.config": true}

var wantLangs = map[string]string{
	"daemon.json": "json", "docker.pull": "bash", "daemon.json.port": "json",
	"hosts.toml.hub": "toml", "hosts.toml.registry": "toml", "registries.conf": "toml",
	"buildkitd.toml": "toml", "buildx.create": "bash", "kaniko.args": "bash", "dockerfile.from": "dockerfile",
	"docker.login": "bash", "docker.login.port": "bash", "hosts.toml.token": "toml", "podman.login": "bash", "buildkit.login": "bash", "kaniko.config": "bash",
}

// mirrorGuides are the guides of a proxy repo, the six of OCI spec §10:
// the hosted ones follow them in Guides (guides_hosted_test.go).
func mirrorGuides() []guides.Template {
	var out []guides.Template
	for _, tpl := range Guides() {
		if !tpl.(*guideTemplate).spec.hosted {
			out = append(out, tpl)
		}
	}
	return out
}

func dockerRepo() *config.Repo {
	return &config.Repo{Name: "docker", Format: config.FormatOCI, Upstreams: []*config.Upstream{
		{Preset: "docker.io", Name: "docker.io", URL: "https://registry-1.docker.io/", LibraryPrefix: true},
	}}
}

func ghcrRepo() *config.Repo {
	return &config.Repo{Name: "ghcr", Format: config.FormatOCI, Upstreams: []*config.Upstream{
		{Preset: "ghcr.io", Name: "ghcr.io", URL: "https://ghcr.io/"},
	}}
}

// privateRepo mirrors a registry of the user's own, behind a pinned one.
func privateRepo() *config.Repo {
	return &config.Repo{Name: "corp", Format: config.FormatOCI, Upstreams: []*config.Upstream{
		{Name: "secret", URL: "https://secret.corp/", Names: []string{"team/*"}},
		{Name: "nexus", URL: "https://nexus.corp:8083/"},
	}}
}

// data is the Data of a repo on an instance whose default oci repo is
// docker, the built-in default.
func data(host string, repo *config.Repo) guides.Data {
	return guides.DataForHost(host, repo, "docker")
}

// render renders every guide into env -> snippet id -> body.
func render(t *testing.T, d guides.Data) map[string]map[string]string {
	t.Helper()
	out := map[string]map[string]string{}
	for _, tpl := range mirrorGuides() {
		g, err := tpl.Render(d)
		if err != nil {
			t.Fatalf("%s: %v", tpl.Env(), err)
		}
		out[tpl.Env()] = map[string]string{}
		for _, s := range g.Snippets {
			out[tpl.Env()][s.ID] = s.Body
		}
	}
	return out
}

// allText is everything the guides say for one repo.
func allText(t *testing.T, d guides.Data) string {
	t.Helper()
	var b strings.Builder
	for _, tpl := range mirrorGuides() {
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

func TestGuidesCoverTheSixEnvironments(t *testing.T) {
	reg := guides.New()
	for _, tpl := range mirrorGuides() {
		reg.Add(config.FormatOCI, tpl)
	}
	envs := reg.Envs(config.FormatOCI)
	if strings.Join(envs, ",") != "dockerd,containerd,podman,buildkit,kaniko,dockerfile" {
		t.Fatalf("environments: %v", envs)
	}
}

func TestGuidesRenderEverySnippet(t *testing.T) {
	for _, repo := range []*config.Repo{dockerRepo(), ghcrRepo(), privateRepo()} {
		for _, host := range []string{"https://mirror.example", "http://mirror.example:8080"} {
			for _, tpl := range mirrorGuides() {
				g, err := tpl.Render(data(host, repo))
				if err != nil {
					t.Fatalf("%s/%s: %v", repo.Name, tpl.Env(), err)
				}
				if g.Purpose == "" || g.Check == "" || len(g.Pitfalls) == 0 {
					t.Errorf("%s/%s: purpose %q, check %q, %d pitfalls", repo.Name, tpl.Env(), g.Purpose, g.Check, len(g.Pitfalls))
				}
				var ids []string
				for _, s := range g.Snippets {
					if s.Body == "" || s.Title == "" || s.Lang != wantLangs[s.ID] {
						t.Errorf("%s/%s/%s: incomplete snippet %+v", repo.Name, tpl.Env(), s.ID, s)
					}
					if strings.Contains(s.Body, "&amp;") || strings.Contains(s.Body, "&#") || strings.Contains(s.Body, "<no value>") {
						t.Errorf("%s/%s/%s: the body is escaped or incomplete:\n%s", repo.Name, tpl.Env(), s.ID, s.Body)
					}
					ids = append(ids, s.ID)
				}
				if want := wantSnippets[tpl.Env()]; strings.Join(ids, ",") != strings.Join(want, ",") {
					t.Errorf("%s/%s: snippets %v, want %v", repo.Name, tpl.Env(), ids, want)
				}
			}
		}
	}
}

// The connector-port form of dockerd is shown for a repo with its own
// listener, and only then (OCI spec §4.4, §10).
func TestConnectorPortSnippet(t *testing.T) {
	repo := dockerRepo()
	repo.Listen = ":8082"
	for host, want := range map[string]string{
		"https://mirror.example":      `"registry-mirrors": ["https://mirror.example:8082"]`,
		"http://mirror.example:8080":  `"registry-mirrors": ["http://mirror.example:8082"]`,
		"http://[fd00::1]:8080":       `"registry-mirrors": ["http://[fd00::1]:8082"]`,
		"https://mirror.example:8443": `"registry-mirrors": ["https://mirror.example:8082"]`,
	} {
		g, err := mirrorGuides()[0].Render(data(host, repo))
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, s := range g.Snippets {
			ids = append(ids, s.ID)
		}
		if strings.Join(ids, ",") != "daemon.json,docker.pull,daemon.json.port,docker.login,docker.login.port" {
			t.Fatalf("%s: snippets %v", host, ids)
		}
		port := g.Snippets[2].Body
		if !strings.Contains(port, want) {
			t.Errorf("%s: daemon.json.port:\n%s", host, port)
		}
		if strings.HasPrefix(host, "http://") != strings.Contains(port, "insecure-registries") {
			t.Errorf("%s: the insecure variant of daemon.json.port:\n%s", host, port)
		}
		if !strings.Contains(strings.Join(g.Pitfalls, "\n"), "DNS") {
			t.Errorf("%s: the Nexus drop-in pitfall is missing", host)
		}
	}
}

// daemon.json is JSON: dockerd refuses to start on a file that is not.
func TestDaemonJSONIsJSON(t *testing.T) {
	repo := dockerRepo()
	repo.Listen = ":8082"
	for _, host := range []string{"https://mirror.example", "http://mirror.example:8080"} {
		for _, id := range []string{"daemon.json", "daemon.json.port"} {
			body := render(t, data(host, repo))["dockerd"][id]
			var doc map[string][]string
			if err := json.Unmarshal([]byte(body), &doc); err != nil {
				t.Fatalf("%s %s is not JSON: %v\n%s", host, id, err, body)
			}
			if len(doc["registry-mirrors"]) != 1 {
				t.Errorf("%s %s: %v", host, id, doc)
			}
		}
	}
	doc := map[string][]string{}
	json.Unmarshal([]byte(render(t, data("http://mirror.example:8080", repo))["dockerd"]["daemon.json"]), &doc)
	if doc["registry-mirrors"][0] != "http://mirror.example:8080" || doc["insecure-registries"][0] != "mirror.example:8080" {
		t.Errorf("plain-http daemon.json: %v", doc)
	}
}

// Data.Insecure decides every client's plain-HTTP setting (OCI spec §10).
func TestInsecureVariants(t *testing.T) {
	insecure := render(t, data("http://mirror.example:8080", ghcrRepo()))
	secure := render(t, data("https://mirror.example", ghcrRepo()))
	for _, c := range []struct{ env, id, want string }{
		{"dockerd", "daemon.json", `"insecure-registries": ["mirror.example:8080"]`},
		{"containerd", "hosts.toml.registry", `[host."http://mirror.example:8080/v2/ghcr"]`},
		{"containerd", "hosts.toml.hub", `[host."http://mirror.example:8080"]`},
		{"podman", "registries.conf", "insecure = true"},
		{"buildkit", "buildkitd.toml", "[registry.\"mirror.example:8080\"]\n  http = true"},
		{"kaniko", "kaniko.args", "--insecure-pull"},
	} {
		if !strings.Contains(insecure[c.env][c.id], c.want) {
			t.Errorf("%s/%s over plain http lacks %q:\n%s", c.env, c.id, c.want, insecure[c.env][c.id])
		}
	}
	for env, snippets := range secure {
		for id, body := range snippets {
			for _, marker := range []string{"insecure", "http = true", "http://"} {
				if strings.Contains(body, marker) {
					t.Errorf("%s/%s carries %q over TLS:\n%s", env, id, marker, body)
				}
			}
		}
	}
	if !strings.Contains(allText(t, data("https://mirror.example", ghcrRepo())), "certificate authority") {
		t.Error("the private-CA pitfall is missing over TLS")
	}
}

// Each client names the registry the way it names it: containerd's
// directory and podman's prefix are the registry of image references,
// BuildKit's key too, kaniko's map key is index.docker.io for Docker Hub.
func TestRegistryNames(t *testing.T) {
	hub := render(t, data("https://mirror.example", dockerRepo()))
	for _, c := range []struct{ env, id, want string }{
		{"containerd", "hosts.toml.hub", "/etc/containerd/certs.d/docker.io/hosts.toml"},
		{"containerd", "hosts.toml.hub", `server = "https://registry-1.docker.io"`},
		{"containerd", "hosts.toml.hub", `[host."https://mirror.example"]`},
		{"containerd", "hosts.toml.registry", "/etc/containerd/certs.d/docker.io/hosts.toml"},
		{"podman", "registries.conf", `prefix = "docker.io"`},
		{"buildkit", "buildkitd.toml", `[registry."docker.io"]`},
		{"kaniko", "kaniko.args", "--registry-map index.docker.io="},
		{"dockerd", "docker.pull", `IMAGE="${IMAGE:-alpine:3.20}"`},
		{"dockerfile", "dockerfile.from", "ARG REGISTRY=docker.io"},
		{"dockerfile", "dockerfile.from", "FROM ${REGISTRY}/${IMAGE}"},
	} {
		if !strings.Contains(hub[c.env][c.id], c.want) {
			t.Errorf("docker %s/%s lacks %q:\n%s", c.env, c.id, c.want, hub[c.env][c.id])
		}
	}
	private := render(t, data("https://mirror.example", privateRepo()))
	for _, c := range []struct{ env, id, want string }{
		{"containerd", "hosts.toml.registry", "/etc/containerd/certs.d/nexus.corp:8083/hosts.toml"},
		{"containerd", "hosts.toml.registry", `server = "https://nexus.corp:8083"`},
		{"podman", "registries.conf", `prefix = "nexus.corp:8083"`},
		{"kaniko", "kaniko.args", "--registry-map nexus.corp:8083=mirror.example/corp"},
		// No example image can be guessed for a registry of the user's own.
		{"dockerd", "docker.pull", `IMAGE="${IMAGE:?`},
	} {
		if !strings.Contains(private[c.env][c.id], c.want) {
			t.Errorf("corp %s/%s lacks %q:\n%s", c.env, c.id, c.want, private[c.env][c.id])
		}
	}
	// The Docker Hub snippet of containerd reaches the default repo: no path.
	if strings.Contains(private["containerd"]["hosts.toml.hub"], "/v2/") {
		t.Errorf("hosts.toml.hub names a repo:\n%s", private["containerd"]["hosts.toml.hub"])
	}
}

// The default repo owns bare /v2/<name> and is exempt from rule 1 (OCI spec
// §4.1): a reference that named it, mirror.example/docker/alpine, would be
// Docker Hub's image docker/alpine. So every guide of the default repo
// names the host alone, and every other repo, a Docker Hub one included,
// keeps its name in the reference.
func TestDefaultRepoTakesTheBareForm(t *testing.T) {
	bare := []struct{ env, id, want string }{
		{"containerd", "hosts.toml.registry", "[host.\"https://mirror.example\"]\n  capabilities = [\"pull\", \"resolve\"]\n"},
		{"podman", "registries.conf", `location = "mirror.example"` + "\n"},
		{"buildkit", "buildkitd.toml", `mirrors = ["mirror.example"]`},
		{"kaniko", "kaniko.args", "--registry-map index.docker.io=mirror.example\n"},
		{"dockerd", "docker.pull", "docker pull mirror.example/$IMAGE"},
		{"dockerfile", "dockerfile.from", "--build-arg REGISTRY=mirror.example ."},
	}
	named := []struct{ env, id, want string }{
		{"containerd", "hosts.toml.registry", `[host."https://mirror.example/v2/docker"]`},
		{"podman", "registries.conf", `location = "mirror.example/docker"`},
		{"buildkit", "buildkitd.toml", `mirrors = ["mirror.example/docker"]`},
		{"kaniko", "kaniko.args", "--registry-map index.docker.io=mirror.example/docker"},
		{"dockerd", "docker.pull", "docker pull mirror.example/docker/$IMAGE"},
		{"dockerfile", "dockerfile.from", "--build-arg REGISTRY=mirror.example/docker ."},
	}
	def := render(t, data("https://mirror.example", dockerRepo()))
	for _, c := range bare {
		// A snippet ends without its last newline; the wants that end with
		// one mean the end of a line.
		if !strings.Contains(def[c.env][c.id]+"\n", c.want) {
			t.Errorf("default repo %s/%s lacks %q:\n%s", c.env, c.id, c.want, def[c.env][c.id])
		}
	}
	for env, snippets := range def {
		for id, body := range snippets {
			if strings.Contains(body, "mirror.example/docker") || strings.Contains(body, "override_path") {
				t.Errorf("default repo %s/%s names the repo:\n%s", env, id, body)
			}
		}
	}
	// The same Docker Hub repo, when another repo is the default, is named.
	other := render(t, guides.DataForHost("https://mirror.example", dockerRepo(), "hub"))
	for _, c := range named {
		if !strings.Contains(other[c.env][c.id], c.want) {
			t.Errorf("non-default repo %s/%s lacks %q:\n%s", c.env, c.id, c.want, other[c.env][c.id])
		}
	}
	if !strings.Contains(other["containerd"]["hosts.toml.registry"], "override_path = true") {
		t.Errorf("a named repo needs override_path:\n%s", other["containerd"]["hosts.toml.registry"])
	}
	// The text around the snippets follows them: the checks and BuildKit's
	// pitfall about its mirror path.
	text := allText(t, data("https://mirror.example", dockerRepo()))
	for _, wrong := range []string{"mirror.example/docker/<image>", "REGISTRY=mirror.example/docker", "oci.default_repo"} {
		if strings.Contains(text, wrong) {
			t.Errorf("the default repo's guides say %q", wrong)
		}
	}
	for _, want := range []string{"docker pull mirror.example/<image>", "REGISTRY=mirror.example .", "write the host alone, `mirror.example`"} {
		if !strings.Contains(text, want) {
			t.Errorf("the default repo's guides never say %q", want)
		}
	}
	text = allText(t, guides.DataForHost("https://mirror.example", dockerRepo(), "hub"))
	for _, want := range []string{"docker pull mirror.example/docker/<image>", "REGISTRY=mirror.example/docker .",
		"write `mirror.example/docker`, never `mirror.example/v2/docker`"} {
		if !strings.Contains(text, want) {
			t.Errorf("a named repo's guides never say %q", want)
		}
	}
	// The collision the exemption answers is spelled out where Docker Hub
	// is concerned: docker/dockerfile, and the bare form for Docker Hub.
	for _, tpl := range mirrorGuides() {
		g, err := tpl.Render(data("https://mirror.example", dockerRepo()))
		if err != nil {
			t.Fatal(err)
		}
		p := strings.Join(g.Pitfalls, "\n")
		if !strings.Contains(p, "docker/dockerfile") || !strings.Contains(p, "bare form, `mirror.example/<image>`") {
			t.Errorf("%s: the namespace pitfall is missing or incomplete:\n%s", tpl.Env(), p)
		}
	}
}

// Without a default repo, which the configuration allows only while no oci
// repo is enabled, the guides still render and say what registry-mirrors
// then reaches: nothing.
func TestGuidesWithoutADefaultRepo(t *testing.T) {
	d := guides.DataForHost("https://mirror.example", ghcrRepo(), "")
	for _, tpl := range mirrorGuides() {
		if _, err := tpl.Render(d); err != nil {
			t.Fatalf("%s: %v", tpl.Env(), err)
		}
	}
	if text := allText(t, d); !strings.Contains(text, "no default oci repo") {
		t.Errorf("the guides do not say that nothing is the default:\n%s", text)
	}
}

// BuildKit puts /v2 in front of a mirror's path itself: a mirror written
// with /v2/ would be asked for /v2/v2/<repo>/... and find nothing.
func TestBuildKitMirrorHasNoV2(t *testing.T) {
	body := render(t, data("http://mirror.example:8080", ghcrRepo()))["buildkit"]["buildkitd.toml"]
	if strings.Contains(body, "/v2") || !strings.Contains(body, `mirrors = ["mirror.example:8080/ghcr"]`) {
		t.Errorf("buildkitd.toml:\n%s", body)
	}
}

// Image pulls carry no X-KissMirror-Cache header a user sees, so the check
// is two pulls and the dashboard's counters (drafting brief).
func TestCheckIsTwoPullsAndTheDashboard(t *testing.T) {
	for _, tpl := range mirrorGuides() {
		g, err := tpl.Render(data("https://mirror.example", ghcrRepo()))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(g.Check, "twice") || !strings.Contains(g.Check, "https://mirror.example/") ||
			!strings.Contains(g.Check, "hits") || !strings.Contains(g.Check, "misses") {
			t.Errorf("%s: check %q", tpl.Env(), g.Check)
		}
	}
	g, _ := mirrorGuides()[0].Render(data("https://mirror.example", ghcrRepo()))
	if strings.Count(g.Check, "docker pull") < 2 {
		t.Errorf("dockerd: the check names docker pull %d times:\n%s", strings.Count(g.Check, "docker pull"), g.Check)
	}
}

// The pitfalls of OCI spec §10, and the notes §4.1 and §7.3 give the guides.
func TestPitfallsCoverSpec10(t *testing.T) {
	hub := allText(t, data("http://mirror.example:8080", dockerRepo()))
	for _, want := range []string{
		"Docker Hub only",           // registry-mirrors
		"insecure",                  // plain HTTP
		"organisation's CA",         // HTTPS recommended
		"library/",                  // official images
		"every platform",            // multi-platform builds
		"only what was pulled",      // never complete
		"`quay/…`",                  // a Hub namespace named like another repo
		"docker/dockerfile",         // a Hub namespace named like the default repo
		"account",                   // Docker Hub's pull limit
		"osscontainertools/kaniko",  // kaniko's maintained fork
		"config_path",               // containerd 1.x
		"/etc/rancher/k3s",          // Kubernetes distributions
		"default oci repo, docker",  // registry-mirrors reaches the default repo
		"--config",                  // buildx before 0.13
		"ARG",                       // why ARG beats hard-coding
		"Docker Engine 20.10",       // the minimum client versions
		"$HOME/.config/containers/", // rootless podman
	} {
		if !strings.Contains(hub, want) {
			t.Errorf("the pitfalls never say %q", want)
		}
	}
	// Docker Hub's notes belong to the Docker Hub repo.
	ghcr := allText(t, data("https://mirror.example", ghcrRepo()))
	for _, hubOnly := range []string{"quay/…", "docker/dockerfile", "100 pulls", "library/`"} {
		if strings.Contains(ghcr, hubOnly) {
			t.Errorf("the ghcr guides say %q, which is about Docker Hub alone", hubOnly)
		}
	}
}

func TestGuideNeedsARepo(t *testing.T) {
	for _, tpl := range mirrorGuides() {
		if _, err := tpl.Render(guides.Data{Host: "https://m.example"}); err == nil {
			t.Errorf("%s: rendered without a repo", tpl.Env())
		}
		if _, err := tpl.Render(guides.Data{Host: "https://m.example", Repo: &config.Repo{Name: "x", Format: config.FormatOCI}}); err == nil {
			t.Errorf("%s: rendered without an upstream", tpl.Env())
		}
	}
}

func TestRegistryOf(t *testing.T) {
	for _, c := range []struct {
		up               config.Upstream
		registry, server string
	}{
		{config.Upstream{Preset: "docker.io", URL: "https://registry-1.docker.io/"}, "docker.io", "https://registry-1.docker.io"},
		{config.Upstream{Preset: "ghcr.io", URL: "https://ghcr.io/"}, "ghcr.io", "https://ghcr.io"},
		{config.Upstream{Name: "nexus", URL: "https://nexus.corp:8083/"}, "nexus.corp:8083", "https://nexus.corp:8083"},
		{config.Upstream{Name: "harbor", URL: "https://harbor.corp/proxy/"}, "harbor.corp", "https://harbor.corp/proxy"},
	} {
		if registry, server := registryOf(&c.up); registry != c.registry || server != c.server {
			t.Errorf("registryOf(%s) = %q, %q", c.up.URL, registry, server)
		}
	}
}

// containerd's CRI plugin reads certs.d only where config_path names it,
// on 1.x and on 2.x alike (OCI spec §10): the guide must not say that a
// version reads it by default.
func TestContainerdConfigPathOnEveryVersion(t *testing.T) {
	g, err := mirrorGuides()[1].Render(data("https://mirror.example", ghcrRepo()))
	if err != nil || g.Env != "containerd" {
		t.Fatalf("%s: %v", g.Env, err)
	}
	p := strings.Join(g.Pitfalls, "\n")
	for _, want := range []string{"on every containerd version", `[plugins."io.containerd.grpc.v1.cri".registry]`, `[plugins."io.containerd.cri.v1.images".registry]`} {
		if !strings.Contains(p, want) {
			t.Errorf("the containerd pitfalls lack %q:\n%s", want, p)
		}
	}
	if strings.Contains(p, "by default") {
		t.Errorf("the containerd pitfalls say a version reads certs.d by default:\n%s", p)
	}
}

const secret = "km_ci-build_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"

// Every snippet renders with and without a token, the secret or the
// placeholder exactly where tokenSecrets says; the anonymous snippets carry
// no credential.
func TestTokenVariants(t *testing.T) {
	for _, repo := range []*config.Repo{dockerRepo(), ghcrRepo(), privateRepo()} {
		for _, host := range []string{"https://mirror.example", "http://mirror.example:8080"} {
			anon := render(t, data(host, repo))
			d := data(host, repo)
			d.Token = secret
			for env, snippets := range render(t, d) {
				for id, body := range snippets {
					if got, want := strings.Count(body, secret), tokenSecrets[id]; got != want {
						t.Errorf("%s/%s holds the secret %d times, want %d:\n%s", repo.Name, id, got, want, body)
					}
					if strings.ReplaceAll(body, secret, guides.Placeholder) != anon[env][id] {
						t.Errorf("%s/%s differs by more than the secret", repo.Name, id)
					}
					if named := strings.Contains(body, "KISSMIRROR_TOKEN") || strings.Contains(body, secret); named != tokenIDs[id] {
						t.Errorf("%s/%s carries a token: %v, is a token variant: %v", repo.Name, id, named, tokenIDs[id])
					}
				}
			}
		}
	}
}

// The logins read the token on standard input, as token, at the host the
// references name; kaniko's file is its config.json with the base64 auth;
// containerd's host table sends it as a header to this instance alone.
func TestTokenSnippetsSayWhatTheClientsRead(t *testing.T) {
	repo := dockerRepo()
	repo.Listen = ":8082"
	d := data("http://mirror.example:8080", repo)
	d.Token = secret
	all := render(t, d)
	login := `| docker login mirror.example:8080 --username token --password-stdin`
	for _, c := range []struct{ env, id, want string }{
		{"dockerd", "docker.login", login},
		// Each login goes with the daemon.json that lists its host in
		// insecure-registries: a login to the repo's own port beside the
		// main listener's daemon.json fails over plain HTTP (the client
		// matrix's dockerd-token row).
		{"dockerd", "docker.login.port", `| docker login mirror.example:8082 --username token --password-stdin`},
		{"buildkit", "buildkit.login", login},
		{"podman", "podman.login", `| podman login mirror.example:8080 --username token --password-stdin --tls-verify=false`},
		{"kaniko", "kaniko.config", `/kaniko/.docker/config.json`},
		{"kaniko", "kaniko.config", `'{"auths":{"%s":{"auth":"%s"}}}\n' 'mirror.example:8080'`},
		{"kaniko", "kaniko.config", `printf 'token:%s' "${KISSMIRROR_TOKEN:?`},
		{"containerd", "hosts.toml.token", `[host."http://mirror.example:8080".header]`},
		{"containerd", "hosts.toml.token", `Authorization = ["Bearer ` + secret + `"]`},
	} {
		if body := all[c.env][c.id]; !strings.Contains(body, c.want) {
			t.Errorf("%s/%s lacks %q:\n%s", c.env, c.id, c.want, body)
		}
	}
	for env, snippets := range all {
		for id, body := range snippets {
			if strings.Contains(body, "--password "+secret) || strings.Contains(body, "-p "+secret) {
				t.Errorf("%s/%s passes the token as an argument", env, id)
			}
		}
	}
	// The pitfalls say what a closed repo changes for each client.
	var pitfalls []string
	for _, line := range strings.Split(allText(t, d), "\n") {
		if strings.HasPrefix(line, "With a token") {
			pitfalls = append(pitfalls, line)
		}
	}
	if strings.Contains(all["dockerd"]["docker.login"], "8082") {
		t.Errorf("docker.login logs in to the repo's own port, which daemon.json does not list:\n%s", all["dockerd"]["docker.login"])
	}
	for _, want := range []string{"registry-mirrors", "ctr image pull", "ARG", "auth.json", "--destination", "insecure-registries"} {
		if !strings.Contains(strings.Join(pitfalls, "\n"), want) {
			t.Errorf("no token pitfall mentions %q", want)
		}
	}
}

// The client matrix's probe rows (auth spec §6.3): with the probe open to
// anonymous, because another oci repo of the listener is readable, dockerd
// and podman never send their login and a closed repo refuses them;
// containerd, BuildKit and kaniko get through. The two guides whose client
// fails say so, and how to avoid it.
func TestOpenProbePitfalls(t *testing.T) {
	d := data("http://mirror.example:8080", dockerRepo())
	for i, tpl := range mirrorGuides() {
		g, err := tpl.Render(d)
		if err != nil {
			t.Fatal(err)
		}
		text := strings.Join(g.Pitfalls, "\n")
		fails := specs[i].env == "dockerd" || specs[i].env == "podman"
		if got := strings.Contains(text, "/v2/"); got != fails {
			t.Errorf("%s: a pitfall about the open /v2/ probe: %v, want %v", specs[i].env, got, fails)
		}
		if fails && !strings.Contains(text, "`listen`") {
			t.Errorf("%s: the probe pitfall does not give the repo a port of its own", specs[i].env)
		}
	}
}

// ollama pull does not work through an oci repo, even one whose upstream is
// registry.ollama.ai: the Docker Engine guide says so and names the hf
// guide that works instead (AI spec §14.5).
func TestOllamaPullPitfall(t *testing.T) {
	for _, repo := range []*config.Repo{dockerRepo(), privateRepo()} {
		g, err := mirrorGuides()[0].Render(data("https://mirror.example", repo))
		if err != nil {
			t.Fatal(err)
		}
		text := strings.Join(g.Pitfalls, "\n")
		for _, want := range []string{"registry.ollama.ai", "`ollama pull`", "no Location header in response", "Use a model with Ollama"} {
			if !strings.Contains(text, want) {
				t.Errorf("%s: dockerd pitfalls lack %q:\n%s", repo.Name, want, text)
			}
		}
	}
}
