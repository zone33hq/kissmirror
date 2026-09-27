package config

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// mavenPresets are the three maven presets of the maven spec §5.1 and their
// URLs.
var mavenPresets = map[string]string{
	"repo1.maven.org":     "https://repo1.maven.org/maven2/",
	"dl.google.com-maven": "https://dl.google.com/dl/android/maven2/",
	"plugins.gradle.org":  "https://plugins.gradle.org/m2/",
}

// mavenFileHosts are where each maven preset's files are redirected to: the
// Gradle Plugin Portal answers some with a 303 (maven spec §4.3, §5.1).
var mavenFileHosts = map[string][]string{
	"plugins.gradle.org": {"plugins-artifacts.gradle.org", "repo.maven.apache.org"},
}

// mavenRepos are the three built-in maven repos of the maven spec §5.1, the
// preset each one proxies, and its note.
var mavenRepos = map[string]struct{ preset, note string }{
	"maven-central":  {"repo1.maven.org", "Maven Central; the name Nexus uses"},
	"google":         {"dl.google.com-maven", "Google's Maven repository (Android, androidx)"},
	"gradle-plugins": {"plugins.gradle.org", "the Gradle Plugin Portal; for pluginManagement"},
}

// The three maven presets of the maven spec §5.1, each one in a maven repo
// of the user's own.
func TestMavenPresets(t *testing.T) {
	cfg, err := loadString(t, `
data: /d
repos:
  c: { format: maven, upstreams: [ { preset: repo1.maven.org } ] }
  g: { format: maven, upstreams: [ { preset: dl.google.com-maven } ] }
  p: { format: maven, upstreams: [ { preset: plugins.gradle.org } ] }
`, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Repos) != len(mavenPresets) {
		t.Fatalf("%d repos", len(cfg.Repos))
	}
	for _, r := range cfg.Repos {
		up := r.Upstreams[0]
		if r.Format != FormatMaven || up.Name != up.Preset || up.URL != mavenPresets[up.Preset] {
			t.Errorf("%s: preset %q, name %q, url %q", r.Name, up.Preset, up.Name, up.URL)
		}
		// Only the Plugin Portal redirects (§5.1), and metadata is
		// revalidated every ten minutes (§5.2).
		if !slices.Equal(up.FileHosts, mavenFileHosts[up.Preset]) || len(up.Names) != 0 || up.TTL != (TTL{D: 10 * time.Minute}) ||
			up.NotFoundTTL != Duration(10*time.Minute) || up.MaxDownloads != 32 {
			t.Errorf("%s: %+v", up.Preset, up)
		}
	}
}

// The three built-in maven repos (maven spec §5.1) are catalogue entries:
// they exist only when listed under repos:, and each one listed bare is a
// maven repo on its preset.
func TestMavenBuiltinReposOnlyWhenListed(t *testing.T) {
	for name, text := range map[string]string{
		"no repos:":    "data: /d\n",
		"repos: {}":    "data: /d\nrepos: {}\n",
		"alpine alone": "data: /d\nrepos: { alpine: }\n",
	} {
		cfg, err := loadString(t, text, nil)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for repo := range mavenRepos {
			if cfg.Repo(repo) != nil {
				t.Errorf("%s: %s exists without being listed", name, repo)
			}
		}
	}
	notes := map[string]string{}
	for _, e := range Catalogue() {
		if e.Format == FormatMaven {
			notes[e.Name] = e.Note
			preset := mavenRepos[e.Name].preset
			want := append([]string{strings.Split(strings.TrimPrefix(mavenPresets[preset], "https://"), "/")[0]}, mavenFileHosts[preset]...)
			if hosts := e.EgressHosts(); !slices.Equal(hosts, want) {
				t.Errorf("%s: egress hosts %v", e.Name, hosts)
			}
		}
	}
	if len(notes) != len(mavenRepos) {
		t.Errorf("the catalogue has %d maven entries, want %d: %v", len(notes), len(mavenRepos), notes)
	}
	for repo, want := range mavenRepos {
		if notes[repo] != want.note {
			t.Errorf("%s: note %q, want %q", repo, notes[repo], want.note)
		}
		cfg, err := loadString(t, "data: /d\nrepos:\n  "+repo+":\n", nil)
		if err != nil {
			t.Fatalf("%s listed bare: %v", repo, err)
		}
		r := cfg.Repo(repo)
		if len(cfg.Repos) != 1 || r == nil || !r.Builtin || r.Format != FormatMaven ||
			len(r.Upstreams) != 1 || r.Upstreams[0].Preset != want.preset || r.Upstreams[0].URL != mavenPresets[want.preset] {
			t.Errorf("%s listed bare: %+v", repo, cfg.Repos)
		}
	}
	cfg, err := loadString(t, "data: /d\nrepos:\n  maven-central:\n  google:\n  gradle-plugins:\n", nil)
	if err != nil || len(cfg.Repos) != 3 {
		t.Fatalf("all three listed: %v, %v", cfg, err)
	}
}

// Every key a maven repo takes (§5.2, §5.3): the company repository as a
// pinned first upstream of maven-central with auth, the Nexus alias, and
// file_hosts on an upstream of the user's own.
func TestMavenKeys(t *testing.T) {
	cfg, err := loadString(t, `
data: /d
repos:
  maven-central:
    aliases: [/repository/maven-central]
    deny: ["org.example:bad-lib"]
    upstreams:
      - name: company
        url: https://nexus.corp/repository/releases
        auth: { username: ci, password_env: MAVEN_PASSWORD }
        names: ["com/acme/*"]
        file_hosts: [cdn.corp]
      - { preset: repo1.maven.org, ttl: 1m, not_found_ttl: 2m }
`, map[string]string{"MAVEN_PASSWORD": "s3cret"})
	if err != nil {
		t.Fatal(err)
	}
	r := cfg.Repo("maven-central")
	if r == nil || r.Format != FormatMaven || len(r.Aliases) != 1 || len(r.Upstreams) != 2 || !slices.Equal(r.Deny, []string{"org.example:bad-lib"}) {
		t.Fatalf("maven-central: %+v", r)
	}
	a, b := r.Upstreams[0], r.Upstreams[1]
	if a.URL != "https://nexus.corp/repository/releases/" || a.TTL != (TTL{D: 10 * time.Minute}) || a.Auth.Password() != "s3cret" ||
		!slices.Equal(a.Names, []string{"com/acme/*"}) || !slices.Equal(a.FileHosts, []string{"cdn.corp"}) {
		t.Errorf("first upstream: %+v", a)
	}
	if b.TTL != (TTL{D: time.Minute}) || b.NotFoundTTL != Duration(2*time.Minute) {
		t.Errorf("second upstream: %+v", b)
	}
}

// The keys a maven repo does not take, and the built-in names kept to their
// format.
func TestMavenValidation(t *testing.T) {
	maven := func(upstream string) string {
		return "data: /d\nrepos:\n  corp:\n    format: maven\n    upstreams:\n      - " + upstream + "\n"
	}
	cases := []struct{ name, yaml, want string }{
		{"forever on maven", maven(`{ name: a, url: "https://x/", ttl: forever }`), `"forever" is only allowed for raw`},
		{"maven preset on raw", "data: /d\nrepos: { tools: { format: raw, upstreams: [ { preset: repo1.maven.org } ] } }\n", "is for format"},
		{"library_prefix on maven", maven(`{ name: a, url: "https://x/", library_prefix: true }`), "library_prefix only applies to oci repos"},
		{"google as another format", "data: /d\nrepos: { google: { format: raw } }\n", "differs from the built-in repo google (maven)"},
		{"a maven block", "data: /d\nmaven: { x: 1 }\n", "maven"},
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

// config show lists a maven repo like the others, and its output loads
// again.
func TestShowWritesMaven(t *testing.T) {
	cfg, err := loadString(t, "data: /d\nrepos: { gradle-plugins: }\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	out := show(t, cfg)
	for _, w := range []string{"  gradle-plugins:\n    format: maven\n", "preset: plugins.gradle.org", "url: https://plugins.gradle.org/m2/",
		"ttl: 10m0s", "file_hosts:\n          - plugins-artifacts.gradle.org\n          - repo.maven.apache.org\n"} {
		if !strings.Contains(out, w) {
			t.Errorf("Show does not write %q:\n%s", w, out)
		}
	}
	again, err := loadString(t, out, nil)
	if err != nil {
		t.Fatal(err)
	}
	if r := again.Repo("gradle-plugins"); r == nil || r.Format != FormatMaven || !slices.Equal(r.Upstreams[0].FileHosts, mavenFileHosts["plugins.gradle.org"]) {
		t.Errorf("reloaded: %+v", r)
	}
}
