package config

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

// The built-in npm repo of the npm spec §5.1: a catalogue entry on the
// registry.npmjs.org preset, with services on so that audit and search reach
// the public registry. It is not in the demo set: it exists once listed
// (defaults first-run spec §2.1).
func TestBuiltinNPMRepo(t *testing.T) {
	cfg, err := Load(Options{Data: "/d"})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Repo("npm") != nil {
		t.Errorf("npm is on without being listed: %+v", cfg.Repos)
	}
	cfg, err = loadString(t, "data: /d\nrepos:\n  npm:\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	repo := cfg.Repo("npm")
	if repo == nil {
		t.Fatalf("npm: not enabled: %+v", cfg.Repos)
	}
	want := &Repo{Name: "npm", Builtin: true, Format: FormatNPM, UnusedDays: 90, Upstreams: []*Upstream{{
		Preset: "registry.npmjs.org", Name: "registry.npmjs.org", URL: "https://registry.npmjs.org/",
		TTL: TTL{D: 10 * time.Minute}, NotFoundTTL: Duration(10 * time.Minute), MaxDownloads: 32,
		Services: true,
	}}}
	if !reflect.DeepEqual(repo, want) {
		t.Errorf("npm repo:\n got %+v\nwant %+v", repo.Upstreams[0], want.Upstreams[0])
	}
	// It can be listed and disabled, like any built-in repo.
	cfg, err = loadString(t, "data: /d\nrepos: { pypi: ~, npm: { enabled: false } }\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Repo("npm") != nil || cfg.Repo("pypi") == nil || !reflect.DeepEqual(cfg.Disabled, []string{"npm"}) {
		t.Errorf("repos: %+v", cfg.Repos)
	}
}

// Every key of the npm spec §5.2 and the private registry of §5.3, on the
// built-in repo and on one of the user's own.
func TestNPMKeys(t *testing.T) {
	cfg, err := loadString(t, `
data: /d
repos:
  npm:
    aliases: ["/repository/npm-group"]
    upstreams:
      - name: nexus
        url: https://nexus.corp/repository/npm-hosted
        auth: { token_env: NPM_TOKEN }
        names: ["@myco/*"]
        file_hosts: [cdn.corp]
      - { preset: registry.npmjs.org }
  js:
    format: npm
    upstreams:
      - { name: mirror, url: "https://npm.example/", services: true, ttl: 1m, not_found_ttl: 2m }
      - { preset: registry.npmjs.org, services: false }
`, map[string]string{"NPM_TOKEN": "npm_t0ken"})
	if err != nil {
		t.Fatal(err)
	}
	npm := cfg.Repo("npm")
	if !reflect.DeepEqual(npm.Aliases, []string{"/repository/npm-group"}) {
		t.Errorf("aliases: %v", npm.Aliases)
	}
	nexus, public := npm.Upstreams[0], npm.Upstreams[1]
	if nexus.URL != "https://nexus.corp/repository/npm-hosted/" || nexus.Services ||
		!reflect.DeepEqual(nexus.Names, []string{"@myco/*"}) || !reflect.DeepEqual(nexus.FileHosts, []string{"cdn.corp"}) {
		t.Errorf("nexus: %+v", nexus)
	}
	if nexus.Auth == nil || nexus.Auth.Token() != "npm_t0ken" {
		t.Errorf("nexus auth: %v", nexus.Auth)
	}
	// A private upstream's documents get the npm default of §5.2, not the
	// 30 seconds of a pypi page.
	if nexus.TTL != (TTL{D: 10 * time.Minute}) || nexus.NotFoundTTL != Duration(10*time.Minute) {
		t.Errorf("the defaults of a custom npm upstream: ttl %v, not_found_ttl %v", nexus.TTL, nexus.NotFoundTTL)
	}
	if !public.Services || public.Name != "registry.npmjs.org" {
		t.Errorf("the preset upstream: %+v", public)
	}
	mirror, quiet := cfg.Repo("js").Upstreams[0], cfg.Repo("js").Upstreams[1]
	if !mirror.Services || mirror.TTL != (TTL{D: time.Minute}) || mirror.NotFoundTTL != Duration(2*time.Minute) {
		t.Errorf("mirror: %+v", mirror)
	}
	// An explicit false overrides the preset's true, as library_prefix does.
	if quiet.Services || quiet.Preset != "registry.npmjs.org" {
		t.Errorf("services: false on the preset: %+v", quiet)
	}
}

// services is an npm key: on an upstream of any other format the start
// fails and the message names the key (npm spec §5.2, §10 criterion 8). The
// other formats' keys are refused on an npm upstream the same way.
func TestNPMValidationFailures(t *testing.T) {
	npm := func(upstream string) string {
		return "data: /d\nrepos:\n  js:\n    format: npm\n    upstreams:\n      - " + upstream + "\n"
	}
	cases := []struct{ name, yaml, want string }{
		{"services on pypi", "data: /d\nrepos: { pypi: { upstreams: [ { preset: pypi.org, services: true } ] } }\n", "repos.pypi.upstreams[0]: services only applies to npm repos"},
		{"services on raw", "data: /d\nrepos: { tools: { format: raw, upstreams: [ { name: a, url: \"https://x/\", services: true } ] } }\n", "repos.tools.upstreams[0]: services only applies to npm repos"},
		{"services on oci", "data: /d\nrepos: { docker: { upstreams: [ { preset: docker.io, services: true } ] } }\n", "repos.docker.upstreams[0]: services only applies to npm repos"},
		{"services not a boolean", npm(`{ name: a, url: "https://x/", services: sometimes }`), "sometimes"},
		{"library_prefix on npm", npm(`{ name: a, url: "https://x/", library_prefix: true }`), "library_prefix only applies to oci repos"},
		{"blob_hosts on npm", npm(`{ name: a, url: "https://x/", blob_hosts: [cdn] }`), "blob_hosts only applies to oci repos"},
		{"forever on npm", npm(`{ name: a, url: "https://x/", ttl: forever }`), `"forever" is only allowed for raw`},
		{"listen on npm", "data: /d\nrepos: { npm: { listen: \":8082\" } }\n", "repos.npm.listen: only an oci repo"},
		{"npm preset on pypi", "data: /d\nrepos: { pypi: { upstreams: [ { preset: registry.npmjs.org } ] } }\n", "is for format"},
		{"pypi preset on npm", npm(`{ preset: pypi.org }`), "is for format"},
		{"alias equal to the npm repo", "data: /d\nrepos: { npm: ~, pypi: { aliases: [\"/npm\"] } }\n", `equals the repo name "npm"`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := loadString(t, c.yaml, nil)
			if err == nil {
				t.Fatal("want an error")
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error %q does not mention %q", err, c.want)
			}
		})
	}
}

// A false says nothing a pypi, raw or oci upstream could misread, so only
// true is refused, as for library_prefix (OCI spec §5.2).
func TestServicesFalseOutsideNPM(t *testing.T) {
	cfg, err := loadString(t, "data: /d\nrepos: { pypi: { upstreams: [ { preset: pypi.org, services: false } ] } }\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Repo("pypi").Upstreams[0].Services {
		t.Error("services is true on a pypi upstream")
	}
}

// Show writes services on every npm upstream, false included, and on no
// other: an explicit false overrides the preset's true, and a reload of
// Show's output would otherwise give the preset's value back.
func TestShowWritesServices(t *testing.T) {
	cfg, err := loadString(t, `
data: /d
repos:
  js:
    format: npm
    upstreams:
      - { name: mirror, url: "https://npm.example/" }
      - { preset: registry.npmjs.org, services: false }
  npm:
  pypi:
`, nil)
	if err != nil {
		t.Fatal(err)
	}
	out := show(t, cfg)
	js := showSection(t, out, "js", "npm")
	if n := strings.Count(js, "services: false"); n != 2 {
		t.Errorf("the js repo shows services: false %d times, want 2:\n%s", n, js)
	}
	builtin := showSection(t, out, "npm", "pypi")
	if !strings.Contains(builtin, "services: true") {
		t.Errorf("the built-in npm repo lacks services: true:\n%s", builtin)
	}
	rest := strings.Replace(strings.Replace(out, js, "", 1), builtin, "", 1)
	if strings.Contains(rest, "services:") {
		t.Errorf("an upstream of another format shows services:\n%s", rest)
	}
	again, err := loadString(t, out, nil)
	if err != nil {
		t.Fatalf("the output of Show does not load: %v\n%s", err, out)
	}
	if second := show(t, again); second != out {
		t.Fatalf("Show is not stable:\n%s\n---\n%s", out, second)
	}
	ups := again.Repo("js").Upstreams
	if ups[0].Services || ups[1].Services || !again.Repo("npm").Upstreams[0].Services {
		t.Errorf("after a reload: js %v %v, npm %v", ups[0].Services, ups[1].Services, again.Repo("npm").Upstreams[0].Services)
	}
}

// showSection returns the part of Show's output from the repo named first to
// the one named next, which follows it in name order.
func showSection(t *testing.T, out, repo, next string) string {
	t.Helper()
	start, end := strings.Index(out, "\n  "+repo+":\n"), strings.Index(out, "\n  "+next+":\n")
	if start < 0 || end < start {
		t.Fatalf("Show output lacks the repos %s and %s, in that order:\n%s", repo, next, out)
	}
	return out[start:end]
}
