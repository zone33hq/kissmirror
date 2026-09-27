package main

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/metrics"
)

// `init --formats maven` selects the three maven catalogue entries, with no
// code of their own (maven spec §5.1), and the file loads as serve would
// load it.
func TestInitFormatsMaven(t *testing.T) {
	code, out, errs := runCLI("init", "--formats", "maven")
	if code != 0 || errs != "" {
		t.Fatalf("code %d, stderr %q", code, errs)
	}
	for _, w := range []string{"\n  maven-central:", "\n  google:", "\n  gradle-plugins:"} {
		if !strings.Contains(out, w) {
			t.Errorf("init --formats maven does not select %q:\n%s", w, out)
		}
	}
	cfg, err := config.Load(config.Options{Path: writeConfig(t, out)})
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.ReposLine(); got != "google (builtin), gradle-plugins (builtin), maven-central (builtin)" {
		t.Errorf("repos: %s", got)
	}
}

// `presets --format maven` lists the three entries, with their egress
// hosts: the Plugin Portal redirects to plugins-artifacts.gradle.org and
// repo.maven.apache.org (maven spec §5.1).
func TestPresetsFormatMaven(t *testing.T) {
	code, out, _ := runCLI("presets", "--format", "maven")
	if code != 0 {
		t.Fatalf("code %d", code)
	}
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if len(lines) != 4 || !strings.HasPrefix(lines[1], "maven   maven-central") || !strings.HasPrefix(lines[2], "maven   google") ||
		!strings.HasPrefix(lines[3], "maven   gradle-plugins") ||
		!strings.Contains(lines[1], "repo1.maven.org") || !strings.Contains(lines[2], "dl.google.com") ||
		!strings.Contains(lines[3], "plugins.gradle.org plugins-artifacts.gradle.org repo.maven.apache.org") {
		t.Errorf("--format maven:\n%s", out)
	}
}

// `client-config` prints each maven guide for a repo, the format being
// registered with the binary.
func TestClientConfigMaven(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "kissmirror.yaml")
	if err := os.WriteFile(path, []byte("data: "+dir+"\nrepos:\n  maven-central:\n  google:\n  gradle-plugins:\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for env, ids := range map[string][]string{
		"maven":      {"settings.xml", "maven.check"},
		"gradle":     {"init.gradle.kts", "settings.gradle.kts", "gradle.check"},
		"sbt":        {"repositories"},
		"dockerfile": {"dockerfile.maven", "dockerfile.gradle"},
		"private":    {"settings.private.xml", "repos.private.yaml"},
		"nexus":      {"aliases.yaml"},
	} {
		code, out, errs := runCLI("client-config", "maven-central", "--env", env, "--config", path, "--host", "http://mirror.example:8080")
		if code != 0 {
			t.Fatalf("%s: code %d, stderr %q", env, code, errs)
		}
		for _, id := range ids {
			if !strings.Contains(out, "["+id+"]") {
				t.Errorf("%s: no snippet %s:\n%s", env, id, out)
			}
		}
	}
}

// A names entry in the groupId form on a maven upstream is a warning, not
// an error (maven spec §5.3): `config check` prints it on stderr and
// passes, and serve's start logs it and records it as an event.
func TestMavenGroupNamesWarn(t *testing.T) {
	const want = `the maven-central repo's upstream company lists "com.acme:*" in names: pins on a maven repo match paths, such as com/acme/*, so this entry matches no file`
	path := writeConfig(t, `
data: /d
repos:
  maven-central:
    upstreams:
      - { name: company, url: "https://repo.example.com/maven/", names: ["com.acme:*"] }
      - preset: repo1.maven.org
`)
	code, out, errs := runCLI("config", "check", path)
	if code != 0 || out != "ok: 1 repo enabled: maven-central\n" {
		t.Fatalf("code %d, stdout %q, stderr %q", code, out, errs)
	}
	if errs != "kissmirror: warning: "+want+"\n" {
		t.Errorf("stderr %q", errs)
	}
	// Path pins say nothing.
	code, _, errs = runCLI("config", "check", writeConfig(t, strings.Replace(mustRead(t, path), `"com.acme:*"`, `"com/acme/*"`, 1)))
	if code != 0 || errs != "" {
		t.Errorf("a path pin: code %d, stderr %q", code, errs)
	}

	cfg, err := config.Load(config.Options{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	var logged syncBuffer
	events := metrics.NewEvents()
	warnMavenGroupNames(cfg, slog.New(slog.NewJSONHandler(&logged, nil)), events)
	if l := logged.String(); strings.Count(l, "\n") != 1 || !strings.Contains(l, `"level":"WARN"`) ||
		!strings.Contains(l, `"repo":"maven-central"`) || !strings.Contains(l, `com/acme/*`) {
		t.Errorf("log %q", l)
	}
	if got := events.Recent(); len(got) != 1 || got[0].Level != "warn" || got[0].Repo != "maven-central" || got[0].Message != want {
		t.Errorf("events %+v", got)
	}
}

func mustRead(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
