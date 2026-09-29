package oci

import (
	"errors"
	"regexp"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/guides"
)

// The guides of a hosted oci repo (Plan S ruling S20): the seven
// environments that push, each snippet an identifier the client matrix
// runs (test/e2e/matrix.yaml, the hosted-oci rows).
var wantHostedSnippets = map[string][]string{
	"docker-push": {"daemon.json.push", "docker.login.push", "docker.push", "docker.pull.hosted"},
	"buildx-push": {"buildx.push", "buildx.cache"},
	"crane":       {"crane.login", "crane.copy", "crane.ls", "crane.tag", "crane.delete"},
	"oras":        {"oras.login", "oras.push", "oras.attach", "oras.discover", "oras.pull"},
	"helm":        {"helm.login", "helm.push", "helm.pull"},
	"cosign":      {"cosign.login", "cosign.sign", "cosign.verify", "cosign.sign.legacy"},
	"podman-push": {"podman.login.push", "podman.push", "skopeo.login.push", "skopeo.copy.push"},
}

// hostedLogins are the snippets that carry the token, once each.
var hostedLogins = []string{"docker.login.push", "crane.login", "oras.login", "helm.login", "cosign.login", "podman.login.push", "skopeo.login.push"}

// appsRepo is a release repo as the Hosted guide lays it out: immutable
// release tags and a port of its own.
func appsRepo() *config.Repo {
	return &config.Repo{Name: "apps", Type: config.TypeHosted, Format: config.FormatOCI, Listen: "0.0.0.0:8083", MaxUpload: 10 << 30,
		ImmutableTags: &config.Pattern{Source: `v\d+\.\d+\.\d+`, RE: regexp.MustCompile(`^(?:v\d+\.\d+\.\d+)$`)}}
}

// cacheRepo is a hosted repo on the main listener, mutable, as the
// Hosted guide's buildcache is.
func cacheRepo() *config.Repo {
	return &config.Repo{Name: "buildcache", Type: config.TypeHosted, Format: config.FormatOCI, MaxUpload: 10 << 30}
}

func hostedRegistry() *guides.Registry {
	reg := guides.New()
	for _, tpl := range Guides() {
		reg.Add(config.FormatOCI, tpl)
	}
	return reg
}

// A hosted repo has the seven push guides and none of the mirror ones, and
// a proxy repo the reverse: a mirror guide asked for a hosted repo is
// ErrNotForRepo, which /_guides/ answers 404 (Plan S ruling S20).
func TestHostedGuidesAreScoped(t *testing.T) {
	reg := hostedRegistry()
	if got := strings.Join(reg.RepoEnvs(appsRepo()), ","); got != "docker-push,buildx-push,crane,oras,helm,cosign,podman-push" {
		t.Errorf("a hosted repo's guides: %s", got)
	}
	if got := strings.Join(reg.RepoEnvs(dockerRepo()), ","); got != "dockerd,containerd,podman,buildkit,kaniko,dockerfile" {
		t.Errorf("a proxy repo's guides: %s", got)
	}
	d := data("https://mirror.example", appsRepo())
	for _, env := range []string{"dockerd", "containerd", "podman", "buildkit", "kaniko", "dockerfile"} {
		if _, err := reg.Render(config.FormatOCI, env, d); !errors.Is(err, guides.ErrNotForRepo) {
			t.Errorf("the mirror guide %s for a hosted repo: %v", env, err)
		}
	}
	for env := range wantHostedSnippets {
		if _, err := reg.Render(config.FormatOCI, env, data("https://mirror.example", dockerRepo())); !errors.Is(err, guides.ErrNotForRepo) {
			t.Errorf("the push guide %s for a proxy repo: %v", env, err)
		}
	}
}

// Every snippet renders, whole, for a repo with a port of its own, one on
// the main listener, and the default repo, over HTTPS and plain HTTP; the
// daemon.json of plain HTTP only there.
func TestHostedGuidesRenderEverySnippet(t *testing.T) {
	def := cacheRepo()
	def.Name = "docker"
	for _, repo := range []*config.Repo{appsRepo(), cacheRepo(), def} {
		for _, host := range []string{"https://mirror.example", "http://mirror.example:8080"} {
			d := data(host, repo)
			d.Token = "km_ci_0123456789abcdef0123456789abcdef0123456789abcdef0"
			for _, tpl := range Guides() {
				if !tpl.(guides.RepoScoped).ForRepo(repo) {
					continue
				}
				g, err := tpl.Render(d)
				if err != nil {
					t.Fatalf("%s/%s: %v", repo.Name, tpl.Env(), err)
				}
				if g.Purpose == "" || g.Check == "" || len(g.Pitfalls) < 8 {
					t.Errorf("%s/%s: purpose %q, check %q, %d pitfalls", repo.Name, tpl.Env(), g.Purpose, g.Check, len(g.Pitfalls))
				}
				want := wantHostedSnippets[tpl.Env()]
				if !d.Insecure && want[0] == "daemon.json.push" {
					want = want[1:]
				}
				var ids []string
				text := g.Purpose + g.Check + strings.Join(g.Pitfalls, "\n")
				for _, s := range g.Snippets {
					ids = append(ids, s.ID)
					text += s.Body
					if s.Lang == "" || s.Title == "" {
						t.Errorf("%s/%s: incomplete snippet %+v", repo.Name, s.ID, s)
					}
				}
				if strings.Join(ids, ",") != strings.Join(want, ",") {
					t.Errorf("%s/%s over %s: snippets %v, want %v", repo.Name, tpl.Env(), host, ids, want)
				}
				if strings.Contains(text, "<no value>") || strings.Contains(text, "{{") {
					t.Errorf("%s/%s: a hole:\n%s", repo.Name, tpl.Env(), text)
				}
			}
		}
	}
}

// The references: a repo with a port of its own is named by that port alone
// (Plan S ruling S48), a repo on the main listener by host/<repo>, and the
// default repo by the host alone.
func TestHostedGuidesNameWhereTheRepoIsPushedTo(t *testing.T) {
	def := cacheRepo()
	def.Name = "docker"
	for _, c := range []struct {
		repo       *config.Repo
		push, host string
		never      string
	}{
		{appsRepo(), "mirror.example:8083/$IMAGE", "mirror.example:8083", "mirror.example:8080"},
		{cacheRepo(), "mirror.example:8080/buildcache/$IMAGE", "mirror.example:8080", "8083"},
		{def, "mirror.example:8080/$IMAGE", "mirror.example:8080", "/docker/"},
	} {
		snips := hostedSnippets(t, data("http://mirror.example:8080", c.repo))
		for id, body := range snips {
			if strings.Contains(body, c.never) {
				t.Errorf("%s: %s names %q:\n%s", c.repo.Name, id, c.never, body)
			}
		}
		for _, id := range []string{"docker.push", "crane.copy", "podman.push", "cosign.sign"} {
			if !strings.Contains(snips[id], c.push) {
				t.Errorf("%s: %s does not push to %s:\n%s", c.repo.Name, id, c.push, snips[id])
			}
		}
		for _, id := range hostedLogins {
			if !strings.Contains(snips[id], " "+c.host) {
				t.Errorf("%s: %s does not log in to %s:\n%s", c.repo.Name, id, c.host, snips[id])
			}
		}
		if !strings.Contains(snips["daemon.json.push"], `["`+c.host+`"]`) {
			t.Errorf("%s: daemon.json.push:\n%s", c.repo.Name, snips["daemon.json.push"])
		}
	}
}

// hostedSnippets renders every hosted guide of a repo into snippet id ->
// body.
func hostedSnippets(t *testing.T, d guides.Data) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, tpl := range Guides() {
		if !tpl.(guides.RepoScoped).ForRepo(d.Repo) {
			continue
		}
		g, err := tpl.Render(d)
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range g.Snippets {
			out[s.ID] = s.Body
		}
	}
	return out
}

// Each client's flag for plain HTTP is there over http and never over
// https; the token is read from KISSMIRROR_TOKEN and printed once, on
// standard input, never as an argument.
func TestHostedGuidesPlainHTTPAndTokens(t *testing.T) {
	flags := map[string]string{
		"crane.copy": " --insecure", "crane.ls": " --insecure", "crane.tag": " --insecure", "crane.delete": " --insecure",
		"oras.login": " --plain-http", "oras.push": " --plain-http", "oras.attach": " --plain-http", "oras.discover": " --plain-http", "oras.pull": " --plain-http",
		"helm.login": " --plain-http", "helm.push": " --plain-http", "helm.pull": " --plain-http",
		"cosign.sign": " --allow-http-registry --allow-insecure-registry", "cosign.verify": " --allow-http-registry --allow-insecure-registry",
		"cosign.sign.legacy": " --allow-http-registry --allow-insecure-registry",
		"podman.login.push":  " --tls-verify=false", "podman.push": " --tls-verify=false", "skopeo.copy.push": " --dest-tls-verify=false",
		"skopeo.login.push": " --tls-verify=false",
	}
	const secret = "km_ci_0123456789abcdef0123456789abcdef0123456789abcdef0"
	for _, host := range []string{"http://mirror.example:8080", "https://mirror.example"} {
		d := data(host, appsRepo())
		d.Token = secret
		snips := hostedSnippets(t, d)
		for id, flag := range flags {
			if got := strings.Contains(snips[id], flag); got != d.Insecure {
				t.Errorf("%s over %s: %q present %v", id, host, flag, got)
			}
		}
		for _, id := range hostedLogins {
			body := snips[id]
			if strings.Count(body, secret) != 1 || !strings.Contains(body, `printf '%s\n' "$KISSMIRROR_TOKEN" |`) || !strings.Contains(body, "--password-stdin") {
				t.Errorf("%s:\n%s", id, body)
			}
		}
		for id, body := range snips {
			if !slicesContains(hostedLogins, id) && strings.Contains(body, secret) {
				t.Errorf("%s holds the token:\n%s", id, body)
			}
		}
	}
}

func slicesContains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// The pitfalls of a hosted repo (Plan S rulings S6, S27, S33, S48, S61):
// what an immutable tag answers and how an admin removes one, no
// tombstones, the collection's day, sha256 alone, the four manifest types,
// and the port of its own.
func TestHostedGuidesPitfalls(t *testing.T) {
	text := func(repo *config.Repo) string {
		var b strings.Builder
		for _, tpl := range Guides() {
			if !tpl.(guides.RepoScoped).ForRepo(repo) {
				continue
			}
			g, err := tpl.Render(data("http://mirror.example:8080", repo))
			if err != nil {
				t.Fatal(err)
			}
			b.WriteString(strings.Join(g.Pitfalls, "\n") + "\n" + g.Check + "\n")
		}
		return b.String()
	}
	apps, cache := text(appsRepo()), text(cacheRepo())
	for _, want := range []string{
		"409 `denied: tag <tag> is immutable (immutable_tags)`", "error from registry: tag <tag> is immutable (immutable_tags)",
		"kissmirror oci delete apps <image>:<tag>", "no tombstone", "a day after its upload at the earliest",
		"stalls for more than a day", "sha512 included, is refused with DIGEST_INVALID", "Docker v2 schema 2",
		"apps's own port, mirror.example:8083", "--repos apps", "untagged_days", "OCI-Subject", "10GiB (max_upload)",
		"http://mirror.example:8083/v2/<image>/tags/list", "exits 125", "response status code 409",
	} {
		if !strings.Contains(apps, want) {
			t.Errorf("the guides of apps never say %q", want)
		}
	}
	for _, want := range []string{"Tags move", "`listen: \"0.0.0.0:8083\"`", "the dashboard warns", "http://mirror.example:8080/v2/buildcache/<image>/tags/list"} {
		if !strings.Contains(cache, want) {
			t.Errorf("the guides of buildcache never say %q", want)
		}
	}
	all := appsRepo()
	all.ImmutableTags = &config.Pattern{Source: ".*", RE: regexp.MustCompile(`^(?:.*)$`)}
	if !strings.Contains(text(all), "Every tag of apps is immutable") {
		t.Error("immutable_tags: true is not said as every tag")
	}
	ro := cacheRepo()
	ro.ReadOnly = true
	if !strings.Contains(text(ro), "This repo is read-only") {
		t.Error("read_only is not said")
	}
}

// The buildx cache snippet is the form of hosted spec §10.
func TestBuildxCacheIsTheSpecsForm(t *testing.T) {
	snips := hostedSnippets(t, data("https://mirror.example", cacheRepo()))
	for _, want := range []string{
		`--cache-to "type=registry,ref=mirror.example/buildcache/$IMAGE:$BRANCH,mode=max,image-manifest=true,oci-mediatypes=true,ignore-error=true"`,
		`--cache-from "type=registry,ref=mirror.example/buildcache/$IMAGE:$BRANCH"`,
	} {
		if !strings.Contains(snips["buildx.cache"], want) {
			t.Errorf("buildx.cache lacks %s:\n%s", want, snips["buildx.cache"])
		}
	}
	if !strings.Contains(snips["buildx.push"], "--platform linux/amd64,linux/arm64 --push") {
		t.Errorf("buildx.push:\n%s", snips["buildx.push"])
	}
}
